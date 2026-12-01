package browser

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/gofrs/flock"
	"helico/internal/privatejson"
)

const (
	HostProtocolVersion = 3
	hostMessageLimit    = 32 << 20
)

type HostEndpoint struct {
	Port            int    `json:"port"`
	Token           string `json:"token"`
	PID             int    `json:"pid"`
	ProtocolVersion int    `json:"protocolVersion"`
}

func HostFile(home string) string { return filepath.Join(home, "browser", "host.json") }

func ReadHostEndpoint(name string) (HostEndpoint, error) {
	var endpoint HostEndpoint
	data, err := os.ReadFile(name)
	if err != nil {
		return endpoint, err
	}
	if json.Unmarshal(data, &endpoint) != nil || !endpoint.valid() {
		return HostEndpoint{}, errors.New("invalid browser host endpoint")
	}
	return endpoint, nil
}

func (endpoint HostEndpoint) valid() bool {
	return endpoint.ProtocolVersion == HostProtocolVersion && endpoint.Port > 0 && endpoint.Port < 65536 && endpoint.Token != "" && endpoint.PID > 0
}

type HostError struct {
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

func (err *HostError) Error() string { return err.Message }

type hostRequest struct {
	ID     uint64          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type hostReply struct {
	ID     uint64          `json:"id"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *HostError      `json:"error,omitempty"`
}

type hostPeer struct {
	out  chan []byte
	stop context.CancelFunc
}

func (peer *hostPeer) send(frame []byte) {
	select {
	case peer.out <- frame:
	default:
		peer.stop()
	}
}

type WireHost struct {
	ctx      context.Context
	cancel   context.CancelFunc
	endpoint HostEndpoint
	file     string
	lock     *flock.Flock
	server   *http.Server
	call     func(context.Context, string, json.RawMessage) (any, error)
	peers    sync.Map
	close    sync.Once
}

func ListenHost(parent context.Context, file string, call func(context.Context, string, json.RawMessage) (any, error)) (*WireHost, error) {
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		return nil, err
	}
	lock := flock.New(file + ".lock")
	locked, err := lock.TryLock()
	if err != nil {
		return nil, err
	}
	if !locked {
		_ = lock.Close()
		return nil, errors.New("a browser host already owns this profile")
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		_ = lock.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	secret := make([]byte, 24)
	rand.Read(secret)
	endpoint := HostEndpoint{Port: listener.Addr().(*net.TCPAddr).Port, Token: hex.EncodeToString(secret), PID: os.Getpid(), ProtocolVersion: HostProtocolVersion}
	server := &WireHost{ctx: ctx, cancel: cancel, file: file, lock: lock, call: call, endpoint: endpoint}
	server.server = &http.Server{Handler: http.HandlerFunc(server.accept), ReadHeaderTimeout: 5 * time.Second}
	if err := privatejson.Write(file, endpoint); err != nil {
		_ = listener.Close()
		server.Close()
		return nil, err
	}
	go func() { _ = server.server.Serve(listener) }()
	go func() {
		<-ctx.Done()
		server.Close()
	}()
	return server, nil
}

func (server *WireHost) Close() {
	server.close.Do(func() {
		server.cancel()
		_ = server.server.Close()
		if endpoint, err := ReadHostEndpoint(server.file); err == nil && endpoint == server.endpoint {
			_ = os.Remove(server.file)
		}
		_ = server.lock.Close()
	})
}

func (server *WireHost) Emit(event any) {
	data, err := json.Marshal(event)
	if err != nil {
		return
	}
	server.peers.Range(func(key, _ any) bool {
		key.(*hostPeer).send(data)
		return true
	})
}

func (server *WireHost) accept(response http.ResponseWriter, request *http.Request) {
	token := request.URL.Query().Get("token")
	if request.URL.Path != "/" || subtle.ConstantTimeCompare([]byte(token), []byte(server.endpoint.Token)) != 1 {
		http.Error(response, "Unauthorized", http.StatusUnauthorized)
		return
	}
	conn, err := websocket.Accept(response, request, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(hostMessageLimit)
	ctx, cancel := context.WithCancel(server.ctx)
	defer cancel()
	peer := &hostPeer{out: make(chan []byte, 32), stop: cancel}
	server.peers.Store(peer, struct{}{})
	defer server.peers.Delete(peer)
	go server.writePeer(ctx, conn, peer)
	commands := make(chan struct{}, 24)
	decisions := make(chan struct{}, 8)
	for {
		kind, frame, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var call hostRequest
		if kind != websocket.MessageText || json.Unmarshal(frame, &call) != nil || call.ID == 0 || call.Method == "" {
			continue
		}
		queue := commands
		if call.Method == "host.resolve" || call.Method == "capture.cancel" {
			queue = decisions
		}
		select {
		case queue <- struct{}{}:
			go func() {
				defer func() { <-queue }()
				server.serveCall(ctx, peer, call)
			}()
		default:
			writeHostReply(peer, hostReply{ID: call.ID, Error: &HostError{Reason: "browser-busy", Message: "too many browser requests"}})
		}
	}
}

func (server *WireHost) writePeer(ctx context.Context, conn *websocket.Conn, peer *hostPeer) {
	defer peer.stop()
	for {
		select {
		case <-ctx.Done():
			return
		case frame := <-peer.out:
			deadline, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := conn.Write(deadline, websocket.MessageText, frame)
			cancel()
			if err != nil {
				return
			}
		}
	}
}

func (server *WireHost) serveCall(ctx context.Context, peer *hostPeer, request hostRequest) {
	ctx, cancel := context.WithTimeout(ctx, hostCallTimeout(request.Method))
	defer cancel()
	value, err := server.call(ctx, request.Method, request.Params)
	reply := hostReply{ID: request.ID}
	if err == nil {
		reply.Result, err = json.Marshal(value)
	}
	if err != nil && !errors.As(err, &reply.Error) {
		reply.Error = &HostError{Reason: "browser-failed", Message: err.Error()}
	}
	writeHostReply(peer, reply)
}

func writeHostReply(peer *hostPeer, reply hostReply) {
	if data, err := json.Marshal(reply); err == nil {
		peer.send(data)
	}
}

type HostLink struct {
	conn   *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc
	id     atomic.Uint64
	reply  sync.Map
}

func ConnectHost(parent context.Context, endpoint HostEndpoint, onEvent func(json.RawMessage)) (*HostLink, error) {
	if !endpoint.valid() {
		return nil, errors.New("invalid browser host endpoint")
	}
	address := url.URL{Scheme: "ws", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(endpoint.Port)), Path: "/", RawQuery: url.Values{"token": {endpoint.Token}}.Encode()}
	dial, stop := context.WithTimeout(parent, 5*time.Second)
	defer stop()
	conn, _, err := websocket.Dial(dial, address.String(), nil)
	if err != nil {
		return nil, &HostError{Reason: "browser-unavailable", Message: "could not connect to the browser host"}
	}
	conn.SetReadLimit(hostMessageLimit)
	ctx, cancel := context.WithCancel(parent)
	link := &HostLink{conn: conn, ctx: ctx, cancel: cancel}
	var events chan json.RawMessage
	if onEvent != nil {
		events = make(chan json.RawMessage, 64)
		go func() {
			for event := range events {
				onEvent(event)
			}
		}()
	}
	go link.read(events)
	return link, nil
}

func (link *HostLink) Done() <-chan struct{} { return link.ctx.Done() }

func (link *HostLink) Close() { link.cancel(); _ = link.conn.CloseNow() }

func (link *HostLink) read(events chan<- json.RawMessage) {
	if events != nil {
		defer close(events)
	}
	defer link.Close()
	for {
		kind, data, err := link.conn.Read(link.ctx)
		if err != nil {
			return
		}
		if kind != websocket.MessageText {
			continue
		}
		var reply hostReply
		if json.Unmarshal(data, &reply) != nil {
			continue
		}
		if reply.ID == 0 {
			if events == nil {
				continue
			}
			select {
			case events <- data:
			default:
				return
			}
		} else if waiter, ok := link.reply.LoadAndDelete(reply.ID); ok {
			waiter.(chan hostReply) <- reply
		}
	}
}

func (link *HostLink) Call(ctx context.Context, method string, params any, result any) error {
	ctx, cancel := context.WithTimeout(ctx, hostCallTimeout(method))
	defer cancel()
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	id := link.id.Add(1)
	data, err := json.Marshal(hostRequest{ID: id, Method: method, Params: body})
	if err != nil {
		return err
	}
	replies := make(chan hostReply, 1)
	link.reply.Store(id, replies)
	defer link.reply.Delete(id)
	if err := link.conn.Write(ctx, websocket.MessageText, data); err != nil {
		return err
	}
	select {
	case <-link.Done():
		return &HostError{Reason: "browser-unavailable", Message: "the browser host disconnected"}
	case <-ctx.Done():
		return ctx.Err()
	case reply := <-replies:
		if reply.Error != nil {
			return reply.Error
		}
		if result != nil {
			return json.Unmarshal(reply.Result, result)
		}
		return nil
	}
}

func hostCallTimeout(method string) time.Duration {
	if method == "capture" {
		return 70 * time.Second
	}
	return 45 * time.Second
}
