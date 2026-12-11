package gateway

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"helico/internal/privatejson"
)

type bridgeRecord struct {
	Hash      string `json:"hash"`
	SeenAt    int64  `json:"seenAt"`
	PublicKey string `json:"publicKey,omitempty"`
}

type bridgeWait struct {
	id      string
	peer    chan *websocket.Conn
	done    chan struct{}
	joined  atomic.Bool
	control *websocket.Conn
}

type bridgeMessage struct {
	kind websocket.MessageType
	data []byte
}

// Bridge connects encrypted phone sockets to their computers. It retains only the hash
// used to authenticate the computer's relay sockets and never holds a Noise key.
type Bridge struct {
	ctx             context.Context
	file            string
	mu              sync.Mutex
	records         map[string]bridgeRecord
	controls        map[string]*websocket.Conn
	waiting         map[string]*bridgeWait
	streams         map[string]int
	hits            map[string][]time.Time
	secure          BridgeSecurity
	controlStops    map[string]context.CancelFunc
	controlContexts map[string]context.Context
	controlReady    map[string]chan struct{}
	bindingChanges  map[string]chan struct{}
}

type BridgeSecurity struct {
	EnrollmentToken string
	PhoneOrigin     string
	Ready           func(string) []FeishuBinding
	Command         func(context.Context, string, BridgeCommand) BridgeResult
}

func NewBridge(ctx context.Context, dir string, security BridgeSecurity) (*Bridge, error) {
	if len(security.EnrollmentToken) < 32 {
		return nil, errors.New("an enrollment token of at least 32 characters is required")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	bridge := &Bridge{ctx: ctx, secure: security, file: filepath.Join(dir, "computers.json"), records: make(map[string]bridgeRecord),
		controls: make(map[string]*websocket.Conn), waiting: make(map[string]*bridgeWait), streams: make(map[string]int), hits: make(map[string][]time.Time),
		controlStops: make(map[string]context.CancelFunc), controlContexts: make(map[string]context.Context),
		controlReady: make(map[string]chan struct{}), bindingChanges: make(map[string]chan struct{})}
	data, err := os.ReadFile(bridge.file)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err == nil {
		var saved map[string]json.RawMessage
		if err := json.Unmarshal(data, &saved); err != nil || saved == nil {
			return nil, errors.New("invalid computer registry")
		}
		cutoff := time.Now().Add(-180 * 24 * time.Hour).UnixMilli()
		for id, raw := range saved {
			var record bridgeRecord
			if bridgeIDPattern.MatchString(id) && json.Unmarshal(raw, &record) == nil && (record.PublicKey != "" || record.SeenAt > cutoff) && record.Hash != "" {
				bridge.records[id] = record
			}
		}
	}
	return bridge, privatejson.Write(bridge.file, bridge.records)
}

func (bridge *Bridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == BridgeHealthPath {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(bridgeHealth{Service: bridgeServiceName})
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) < 3 || parts[0] != "v1" || !bridgeIDPattern.MatchString(parts[2]) {
		http.NotFound(w, r)
		return
	}
	origins := r.Header.Values("Origin")
	allowedOrigin := len(origins) == 0 || len(origins) == 1 && bridge.secure.PhoneOrigin != "" &&
		parts[1] == "phone" && origins[0] == bridge.secure.PhoneOrigin
	if !allowedOrigin || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	from, _, _ := net.SplitHostPort(r.RemoteAddr)
	id := parts[2]
	bridge.mu.Lock()
	code := bridge.admissionLocked(parts, from)
	bridge.mu.Unlock()
	if code != http.StatusOK {
		http.Error(w, http.StatusText(code), code)
		return
	}
	socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer socket.CloseNow()
	socket.SetReadLimit(70 * 1024)
	switch parts[1] {
	case "computer":
		bridge.computer(socket, id)
	case "phone":
		bridge.phone(socket, id, from)
	case "accept":
		bridge.answer(socket, id, parts[3])
	}
}

func (bridge *Bridge) admissionLocked(parts []string, from string) int {
	now := time.Now()
	if len(bridge.hits) >= 10_000 {
		for host, attempts := range bridge.hits {
			if now.Sub(attempts[len(attempts)-1]) >= time.Minute {
				delete(bridge.hits, host)
			}
		}
	}
	if len(bridge.hits) >= 10_000 && bridge.hits[from] == nil {
		return http.StatusTooManyRequests
	}
	attempts := bridge.hits[from]
	for len(attempts) > 0 && now.Sub(attempts[0]) >= time.Minute {
		attempts = attempts[1:]
	}
	if len(attempts) >= 60 {
		return http.StatusTooManyRequests
	}
	bridge.hits[from] = append(attempts, now)
	id := parts[2]
	switch parts[1] {
	case "computer":
		if len(parts) == 3 {
			return http.StatusOK
		}
	case "phone":
		if len(parts) == 3 && bridge.controls[id] != nil {
			if bridge.streams[id] >= 8 {
				return http.StatusTooManyRequests
			}
			return http.StatusOK
		}
	case "accept":
		if len(parts) == 4 && bridgeStreamPattern.MatchString(parts[3]) {
			if waiting := bridge.waiting[parts[3]]; waiting != nil && waiting.id == id {
				return http.StatusOK
			}
		}
	}
	return http.StatusNotFound
}

func (bridge *Bridge) authenticate(socket *websocket.Conn, id string, enroll bool) bool {
	ctx, cancel := context.WithTimeout(bridge.ctx, 5*time.Second)
	kind, data, err := socket.Read(ctx)
	cancel()
	if err != nil {
		return false
	}
	var hello struct {
		Secret          string
		EnrollmentToken string
		PublicKey       string
	}
	if kind != websocket.MessageText || json.Unmarshal(data, &hello) != nil || len(hello.Secret) < 32 || len(hello.Secret) > 100 {
		_ = socket.Close(4400, "bad hello")
		return false
	}
	hash := sha256.Sum256([]byte(hello.Secret))
	encoded := base64.StdEncoding.EncodeToString(hash[:])
	status, reason := bridge.remember(id, encoded, hello.EnrollmentToken, hello.PublicKey, enroll)
	if status != 0 {
		_ = socket.Close(status, reason)
		return false
	}
	return true
}

func (bridge *Bridge) remember(id, hash, enrollment, publicKey string, enroll bool) (websocket.StatusCode, string) {
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	record, found := bridge.records[id]
	now := time.Now()
	if found {
		if subtle.ConstantTimeCompare([]byte(record.Hash), []byte(hash)) != 1 {
			return 4401, "wrong secret"
		}
	} else if len(bridge.records) >= 10_000 {
		return 4429, "full"
	}
	switch {
	case record.PublicKey == "":
		if !enroll || !ValidPublicKey(publicKey) ||
			subtle.ConstantTimeCompare([]byte(bridge.secure.EnrollmentToken), []byte(enrollment)) != 1 {
			return 4401, "enrollment required"
		}
	case (enroll || publicKey != "") && publicKey != record.PublicKey:
		return 4401, "computer key mismatch"
	default:
		return 0, ""
	}
	bridge.records[id] = bridgeRecord{Hash: hash, SeenAt: now.UnixMilli(), PublicKey: publicKey}
	if err := privatejson.Write(bridge.file, bridge.records); err != nil {
		if found {
			bridge.records[id] = record
		} else {
			delete(bridge.records, id)
		}
		return websocket.StatusInternalError, "could not store bridge identity"
	}
	return 0, ""
}

func (bridge *Bridge) computer(socket *websocket.Conn, id string) {
	if !bridge.authenticate(socket, id, true) {
		return
	}
	ctx, stop := context.WithCancel(bridge.ctx)
	defer stop()
	readySignal, changes := make(chan struct{}), make(chan struct{}, 1)
	bridge.mu.Lock()
	previous := bridge.controls[id]
	if previousStop := bridge.controlStops[id]; previousStop != nil {
		previousStop()
	}
	bridge.controlStops[id] = stop
	bridge.controlContexts[id] = ctx
	bridge.controlReady[id] = readySignal
	bridge.bindingChanges[id] = changes
	bridge.controls[id] = socket
	bridge.mu.Unlock()
	if previous != nil {
		go previous.Close(4000, "replaced")
	}
	defer func() {
		bridge.mu.Lock()
		defer bridge.mu.Unlock()
		if bridge.controls[id] == socket {
			delete(bridge.controls, id)
			delete(bridge.controlStops, id)
			delete(bridge.controlContexts, id)
			delete(bridge.controlReady, id)
			delete(bridge.bindingChanges, id)
		}
	}()
	ready := bridgeControl{Type: "ready"}
	if bridge.secure.Ready != nil {
		ready.Bindings = bridge.secure.Ready(id)
	}
	if writeBridgeControl(ctx, socket, ready) != nil {
		return
	}
	close(readySignal)
	if bridge.secure.Ready != nil {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-changes:
					if writeBridgeControl(ctx, socket, bridgeControl{Type: "bindings", Bindings: bridge.secure.Ready(id)}) != nil {
						stop()
						return
					}
				}
			}
		}()
	}
	go pingBridge(ctx, socket, 30*time.Second)
	for {
		kind, data, err := socket.Read(ctx)
		if err != nil {
			return
		}
		var command BridgeCommand
		if kind != websocket.MessageText || json.Unmarshal(data, &command) != nil || command.Request == "" {
			continue
		}
		if bridge.secure.Command == nil {
			continue
		}
		result := bridge.secure.Command(ctx, id, command)
		if writeBridgeControl(ctx, socket, bridgeControl{Type: "result", Request: command.Request, Result: &result}) != nil {
			return
		}
	}
}

func (bridge *Bridge) PublishFeishuBindings(id string) {
	bridge.mu.Lock()
	changes := bridge.bindingChanges[id]
	bridge.mu.Unlock()
	select {
	case changes <- struct{}{}:
	default:
	}
}

func (bridge *Bridge) phone(socket *websocket.Conn, id, from string) {
	bridge.mu.Lock()
	control := bridge.controls[id]
	controlCtx := bridge.controlContexts[id]
	readySignal := bridge.controlReady[id]
	if control == nil || bridge.streams[id] >= 8 {
		bridge.mu.Unlock()
		_ = socket.Close(4404, "computer unavailable")
		return
	}
	ctx, stop := context.WithCancel(bridge.ctx)
	defer stop()
	defer context.AfterFunc(controlCtx, stop)()
	var random [12]byte
	_, _ = rand.Read(random[:])
	stream := base64.RawURLEncoding.EncodeToString(random[:])
	waiting := &bridgeWait{id: id, peer: make(chan *websocket.Conn, 1), done: make(chan struct{}), control: control}
	bridge.waiting[stream] = waiting
	bridge.streams[id]++
	bridge.mu.Unlock()
	defer func() {
		close(waiting.done)
		bridge.mu.Lock()
		delete(bridge.waiting, stream)
		bridge.streams[id]--
		if bridge.streams[id] == 0 {
			delete(bridge.streams, id)
		}
		bridge.mu.Unlock()
		if controlCtx.Err() == nil {
			_ = writeBridgeControl(controlCtx, control, bridgeControl{Type: "departed", Stream: stream})
		}
	}()
	select {
	case <-ctx.Done():
		return
	case <-readySignal:
	}
	if ctx.Err() != nil {
		return
	}
	if writeBridgeControl(controlCtx, control, bridgeControl{Type: "incoming", Stream: stream, From: from}) != nil {
		return
	}
	frames := make(chan bridgeMessage, 8)
	go readBridgePhone(ctx, socket, waiting, frames, stop)
	var peer *websocket.Conn
	select {
	case <-ctx.Done():
		return
	case <-time.After(10 * time.Second):
		_ = socket.Close(4408, "computer did not answer")
		return
	case peer = <-waiting.peer:
	}
	go pingBridge(ctx, socket, 30*time.Second)
	go pingBridge(ctx, peer, 30*time.Second)
	go func() {
		defer stop()
		for {
			kind, data, err := peer.Read(ctx)
			if err != nil || writeBridgeMessage(ctx, socket, kind, data) != nil {
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case frame, open := <-frames:
			if !open || writeBridgeMessage(ctx, peer, frame.kind, frame.data) != nil {
				return
			}
		}
	}
}

func readBridgePhone(ctx context.Context, socket *websocket.Conn, waiting *bridgeWait, frames chan<- bridgeMessage, stop context.CancelFunc) {
	defer close(frames)
	defer stop()
	for {
		kind, data, err := socket.Read(ctx)
		if err != nil {
			return
		}
		if len(frames) == cap(frames) && !waiting.joined.Load() {
			_ = socket.Close(4413, "too much before the computer answered")
			return
		}
		select {
		case <-ctx.Done():
			return
		case frames <- bridgeMessage{kind, data}:
		}
	}
}

func (bridge *Bridge) answer(socket *websocket.Conn, id, stream string) {
	if !bridge.authenticate(socket, id, false) {
		return
	}
	bridge.mu.Lock()
	waiting := bridge.waiting[stream]
	if waiting == nil || waiting.id != id || bridge.controls[id] != waiting.control || !waiting.joined.CompareAndSwap(false, true) {
		bridge.mu.Unlock()
		_ = socket.Close(4404, "phone gone")
		return
	}
	bridge.mu.Unlock()
	waiting.peer <- socket
	<-waiting.done
}

func writeBridgeControl(ctx context.Context, socket *websocket.Conn, value bridgeControl) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return writeBridgeMessage(ctx, socket, websocket.MessageText, data)
}

func writeBridgeMessage(ctx context.Context, socket *websocket.Conn, kind websocket.MessageType, data []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	return socket.Write(ctx, kind, data)
}
