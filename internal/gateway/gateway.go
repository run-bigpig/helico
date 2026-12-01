package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/coder/websocket"
	"github.com/flynn/noise"

	"helico/internal/protocol"
)

const (
	maxOnlineDevices   = 8
	maxConnections     = 2
	maxPendingRequests = 16
	failuresPerMinute  = 10
)

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

func IsPrivateAddress(address netip.Addr) bool {
	address = address.Unmap()
	return address.IsLoopback() || address.IsPrivate() || address.IsLinkLocalUnicast() || cgnat.Contains(address)
}

type pairingAttempt struct {
	Pairing
	answer chan PairingAnswer
	used   bool
}

type mobileSession struct {
	deviceID string
	stop     context.CancelCauseFunc
}

type closingReason string

func (reason closingReason) Error() string { return string(reason) }

type Gateway struct {
	ctx    context.Context
	config Config
	key    noise.DHKey
	emit   func(Event) error

	mu         sync.Mutex
	work       sync.WaitGroup
	devices    map[string]Device
	hosts      []string
	pairing    *pairingAttempt
	sessions   []*mobileSession
	failures   map[string][]time.Time
	bridge     *BridgeConfig
	stopBridge context.CancelFunc
	stopRelay  context.CancelFunc
	relayDone  chan struct{}
}

func New(ctx context.Context, config Config, emit func(Event) error) (*Gateway, error) {
	key, err := PrivateKey(config.PrivateKey)
	if err != nil {
		return nil, err
	}
	return &Gateway{ctx: ctx, config: config, key: key, emit: emit, failures: make(map[string][]time.Time)}, nil
}

func (gateway *Gateway) Apply(command Command) {
	gateway.mu.Lock()
	defer gateway.mu.Unlock()
	switch command.Type {
	case "devices":
		gateway.devices = make(map[string]Device, len(command.Devices))
		ids := make(map[string]bool, len(command.Devices))
		for _, device := range command.Devices {
			gateway.devices[device.PublicKey] = device
			ids[device.ID] = true
		}
		for _, session := range gateway.sessions {
			if session.deviceID != "" && !ids[session.deviceID] {
				session.stop(closingReason("revoked"))
			}
		}
	case "pairing":
		gateway.pairing = nil
		if command.Pairing != nil {
			gateway.pairing = &pairingAttempt{Pairing: *command.Pairing, answer: make(chan PairingAnswer, 1)}
		}
	case "answer":
		if pairing := gateway.pairing; pairing != nil && pairing.ID == command.PairingID && pairing.used && command.Answer != nil {
			select {
			case pairing.answer <- *command.Answer:
			default:
			}
		}
	case "revoke":
		for _, session := range gateway.sessions {
			if session.deviceID == command.DeviceID {
				session.stop(closingReason("revoked"))
			}
		}
	case "hosts":
		gateway.hosts = slices.Clone(command.Hosts[:min(len(command.Hosts), 16)])
	case "bridge":
		gateway.setBridgeLocked(command.Bridge)
	case "relay":
		gateway.setRelayLocked(command.Relay, command.RelayID)
	}
}

func (gateway *Gateway) setRelayLocked(config *RelayConfig, id string) {
	if gateway.stopRelay != nil {
		gateway.stopRelay()
		<-gateway.relayDone
		gateway.stopRelay = nil
	}
	if gateway.ctx.Err() != nil || gateway.config.DataDir == "" {
		return
	}
	if config == nil {
		_ = os.Remove(filepath.Join(gateway.config.DataDir, "relay-wireproxy.conf"))
		return
	}
	if !config.Keys.Valid() {
		return
	}
	ctx, cancel := context.WithCancel(gateway.ctx)
	done := make(chan struct{})
	gateway.stopRelay, gateway.relayDone = cancel, done
	gateway.work.Add(1)
	go func() {
		defer gateway.work.Done()
		defer close(done)
		runRelay(ctx, gateway.config.DataDir, *config, gateway.config.Port, func(state, message string, handshake *int64) {
			if ctx.Err() == nil {
				_ = gateway.emit(Event{Type: "relay", State: state, Message: message, RelayID: id, HandshakeAt: handshake})
			}
		})
	}()
}

func (gateway *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	address, parseErr := netip.ParseAddr(host)
	if err != nil || parseErr != nil || !IsPrivateAddress(address) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	if gateway.blocked(address.Unmap().WithZone("").String()) {
		http.Error(w, "Too many attempts", http.StatusTooManyRequests)
		return
	}
	socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	gateway.admit(socket, address.Unmap().WithZone("").String())
}

func (gateway *Gateway) blocked(address string) bool {
	gateway.mu.Lock()
	defer gateway.mu.Unlock()
	now := time.Now()
	for host, attempts := range gateway.failures {
		if now.Sub(attempts[len(attempts)-1]) >= time.Minute {
			delete(gateway.failures, host)
		}
	}
	count := 0
	for _, attempt := range gateway.failures[address] {
		if now.Sub(attempt) < time.Minute {
			count++
		}
	}
	return count >= failuresPerMinute
}

func (gateway *Gateway) failed(address string) {
	gateway.mu.Lock()
	defer gateway.mu.Unlock()
	attempts := gateway.failures[address]
	if len(attempts) >= failuresPerMinute {
		attempts = attempts[1:]
	}
	gateway.failures[address] = append(attempts, time.Now())
}

func (gateway *Gateway) admit(socket *websocket.Conn, address string) {
	defer socket.CloseNow()
	socket.SetReadLimit(66 * 1024)
	ctx, stop := context.WithCancelCause(gateway.ctx)
	defer stop(nil)
	session := &mobileSession{stop: stop}
	gateway.mu.Lock()
	if gateway.ctx.Err() != nil || len(gateway.sessions) >= 128 {
		gateway.mu.Unlock()
		return
	}
	gateway.work.Add(1)
	defer gateway.work.Done()
	gateway.sessions = append(gateway.sessions, session)
	gateway.mu.Unlock()
	defer func() {
		gateway.mu.Lock()
		gateway.sessions = slices.DeleteFunc(gateway.sessions, func(each *mobileSession) bool { return each == session })
		gateway.mu.Unlock()
	}()
	link, handshake, pairing, hello, err := gateway.negotiate(ctx, socket)
	if err != nil {
		gateway.failed(address)
		return
	}
	publicKey := base64.RawURLEncoding.EncodeToString(handshake.PeerStatic())
	device, err := gateway.identify(ctx, link, publicKey, handshake, pairing, hello)
	if err != nil {
		var reason closingReason
		if errors.As(err, &reason) {
			gateway.failed(address)
			link.closeWithReason(reason)
		}
		return
	}
	if device.ID == "" {
		return
	}
	if !gateway.assign(session, device.ID) {
		link.closeWithReason("error")
		return
	}
	reason := gateway.relay(ctx, link, device)
	link.closeWithReason(reason)
}

func (link *mobileLink) closeWithReason(reason closingReason) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = link.control(ctx, mobileControl{Type: "closing", Reason: string(reason)})
}

func (link *mobileLink) control(ctx context.Context, control mobileControl) error {
	return link.writeJSON(ctx, map[string]mobileControl{"mobile": control})
}

func (gateway *Gateway) negotiate(ctx context.Context, socket *websocket.Conn) (*mobileLink, *noise.HandshakeState, *pairingAttempt, Hello, error) {
	ctx, stop := context.WithTimeout(ctx, handshakeTimeout)
	defer stop()
	var hello Hello
	kind, data, err := socket.Read(ctx)
	var o opening
	if err != nil || kind != websocket.MessageText || json.Unmarshal(data, &o) != nil || !o.valid() {
		return nil, nil, nil, hello, errors.New("invalid mobile opening")
	}
	var pairing *pairingAttempt
	var psk []byte
	if o.Mode == "pair" {
		gateway.mu.Lock()
		if current := gateway.pairing; current != nil && !current.used && current.ID == o.Pairing && current.ExpiresAt > time.Now().UnixMilli() {
			pairing = current
			psk, _ = base64.RawURLEncoding.DecodeString(current.PSK)
		}
		gateway.mu.Unlock()
		if pairing == nil {
			return nil, nil, nil, hello, errors.New("unknown mobile pairing")
		}
	}
	hs, err := mobileHandshake(o, gateway.key, psk, false)
	if err != nil {
		return nil, nil, nil, hello, err
	}
	data, err = readBinary(ctx, socket)
	if err != nil {
		return nil, nil, nil, hello, err
	}
	if _, _, _, err := hs.ReadMessage(nil, data); err != nil {
		return nil, nil, nil, hello, err
	}
	response, _, _, err := hs.WriteMessage(nil, nil)
	if err != nil {
		return nil, nil, nil, hello, err
	}
	if err := socket.Write(ctx, websocket.MessageBinary, response); err != nil {
		return nil, nil, nil, hello, err
	}
	data, err = readBinary(ctx, socket)
	if err != nil {
		return nil, nil, nil, hello, err
	}
	data, receive, send, err := hs.ReadMessage(nil, data)
	if err != nil {
		return nil, nil, nil, hello, err
	}
	fields, err := protocolObject(data)
	if err != nil {
		return nil, nil, nil, hello, err
	}
	_ = json.Unmarshal(fields["name"], &hello.Name)
	_ = json.Unmarshal(fields["platform"], &hello.Platform)
	_ = json.Unmarshal(fields["app"], &hello.App)
	hello.Name = strings.TrimSpace(hello.Name)
	if hello.Name == "" || len(utf16.Encode([]rune(hello.Name))) > 100 {
		hello.Name = "Phone"
	}
	switch hello.Platform {
	case "android", "ios", "web", "other":
	default:
		hello.Platform = "other"
	}
	if len(utf16.Encode([]rune(hello.App))) > 50 {
		hello.App = ""
	}
	return &mobileLink{socket: socket, send: send, receive: receive}, hs, pairing, hello, nil
}

func protocolObject(data []byte) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return nil, errors.New("expected a mobile JSON object")
	}
	return fields, nil
}

func (gateway *Gateway) identify(ctx context.Context, link *mobileLink, publicKey string, hs *noise.HandshakeState, pairing *pairingAttempt, hello Hello) (Device, error) {
	gateway.mu.Lock()
	if pairing == nil {
		device := gateway.devices[publicKey]
		gateway.mu.Unlock()
		if device.ID == "" {
			return Device{}, closingReason("revoked")
		}
		return device, nil
	}
	if gateway.pairing != pairing || pairing.used || pairing.ExpiresAt <= time.Now().UnixMilli() {
		gateway.mu.Unlock()
		return Device{}, closingReason("error")
	}
	pairing.used = true
	gateway.mu.Unlock()
	code := confirmationCode(hs.ChannelBinding())
	if err := link.control(ctx, mobileControl{Type: "pairing", State: "confirming", Code: code}); err != nil {
		return Device{}, err
	}
	if err := gateway.emit(Event{Type: "paired", PairingID: pairing.ID, PublicKey: publicKey, Hello: &hello, Code: code}); err != nil {
		return Device{}, err
	}
	timer := time.NewTimer(2 * time.Minute)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return Device{}, ctx.Err()
	case <-timer.C:
		return Device{}, link.control(ctx, mobileControl{Type: "pairing", State: "rejected", Reason: "expired"})
	case answer := <-pairing.answer:
		if answer.Rejected != "" {
			return Device{}, link.control(ctx, mobileControl{Type: "pairing", State: "rejected", Reason: answer.Rejected})
		}
		if answer.DeviceID != DeviceID(hs.PeerStatic()) || (answer.Access != "view" && answer.Access != "operate") {
			return Device{}, closingReason("error")
		}
		return Device{ID: answer.DeviceID, PublicKey: publicKey, Access: answer.Access}, nil
	}
}

func (gateway *Gateway) assign(session *mobileSession, deviceID string) bool {
	gateway.mu.Lock()
	defer gateway.mu.Unlock()
	online := map[string]bool{}
	var same []*mobileSession
	for _, other := range gateway.sessions {
		if other.deviceID != "" {
			online[other.deviceID] = true
			if other.deviceID == deviceID {
				same = append(same, other)
			}
		}
	}
	if len(online) >= maxOnlineDevices && !online[deviceID] {
		return false
	}
	if len(same) >= maxConnections {
		same[0].deviceID = ""
		same[0].stop(closingReason("replaced"))
	}
	session.deviceID = deviceID
	return true
}

func (gateway *Gateway) relay(ctx context.Context, link *mobileLink, device Device) closingReason {
	dial, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	core, _, err := websocket.Dial(dial, gateway.config.CoreURL, nil)
	if err != nil {
		return relayReason(ctx, "shutdown")
	}
	defer core.CloseNow()
	core.SetReadLimit(protocol.MaxCoreFrame)
	handshake, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 0, "method": "system.hello", "params": map[string]any{
		"protocolVersion": protocol.Version, "client": map[string]string{"kind": "mobile", "deviceId": device.ID},
	}})
	if err := core.Write(dial, websocket.MessageText, handshake); err != nil {
		return relayReason(ctx, "shutdown")
	}
	var hello coreHello
	for {
		_, data, err := core.Read(dial)
		if err != nil {
			return relayReason(ctx, "shutdown")
		}
		var reply rpcFrame
		if json.Unmarshal(data, &reply) != nil || string(reply.ID) != "0" {
			continue
		}
		if len(reply.Error) != 0 || json.Unmarshal(reply.Result, &hello) != nil || hello.ServerVersion == "" {
			return relayReason(ctx, "shutdown")
		}
		break
	}
	gateway.mu.Lock()
	hosts := append([]string{}, gateway.hosts...)
	bridges := gateway.bridge.PhoneURLs()
	gateway.mu.Unlock()
	if hello.Features == nil {
		hello.Features = []string{}
	}
	if err := link.control(dial, mobileControl{Type: "welcome", DeviceID: device.ID, Access: device.Access,
		Computer: gateway.config.ComputerName, ServerVersion: hello.ServerVersion, Features: &hello.Features,
		Home: hello.Home, Hosts: &hosts, Bridges: &bridges,
	}); err != nil {
		return relayReason(ctx, "error")
	}
	cancel()
	return relayFrames(ctx, core, link)
}

func relayFrames(ctx context.Context, core *websocket.Conn, link *mobileLink) closingReason {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	phoneFrames := make(chan []byte)
	coreFrames := make(chan []byte)
	// Reading with a canceled WebSocket context closes the socket. Keep the reader alive
	// until the encrypted closing notice is sent and admit closes the connection.
	go mobileFrames(ctx, phoneFrames, func(context.Context) ([]byte, error) { return link.readFrame(context.Background()) })
	go mobileFrames(ctx, coreFrames, func(ctx context.Context) ([]byte, error) {
		_, data, err := core.Read(ctx)
		return data, err
	})
	pending := map[string]bool{}
	for {
		select {
		case <-ctx.Done():
			return relayReason(ctx, "shutdown")
		case data, open := <-phoneFrames:
			if !open {
				return relayReason(ctx, "error")
			}
			frame, err := protocolObject(data)
			if err != nil {
				return "error"
			}
			id := frame["id"]
			if len(id) > 0 && string(id) != "null" {
				if len(pending) >= maxPendingRequests {
					reply := protocol.Response{JSONRPC: "2.0", ID: id, Error: protocol.Reject("mobile-busy", "too many requests at once")}
					if link.writeJSON(ctx, reply) != nil {
						return relayReason(ctx, "error")
					}
					continue
				}
				pending[string(id)] = true
			}
			write, cancel := context.WithTimeout(ctx, 5*time.Second)
			err = core.Write(write, websocket.MessageText, data)
			cancel()
			if err != nil {
				return relayReason(ctx, "shutdown")
			}
		case data, open := <-coreFrames:
			if !open {
				return relayReason(ctx, "shutdown")
			}
			var frame rpcFrame
			if json.Unmarshal(data, &frame) != nil {
				continue
			}
			delete(pending, string(frame.ID))
			if err := link.writeFrame(ctx, data); err != nil {
				return relayReason(ctx, "error")
			}
		}
	}
}

func mobileFrames(ctx context.Context, frames chan<- []byte, read func(context.Context) ([]byte, error)) {
	defer close(frames)
	for {
		data, err := read(ctx)
		if err != nil {
			return
		}
		select {
		case frames <- data:
		case <-ctx.Done():
			return
		}
	}
}

func relayReason(ctx context.Context, fallback closingReason) closingReason {
	var reason closingReason
	if errors.As(context.Cause(ctx), &reason) {
		return reason
	}
	return fallback
}
