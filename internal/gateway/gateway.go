package gateway

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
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
	pairCodeAttempts   = 3
)

type pairingAttempt struct {
	Pairing
	answer           chan PairingAnswer
	stopVerification context.CancelFunc
	used             bool
	verified         bool
}

type mobileSession struct {
	deviceID  string
	publicKey string
	stop      context.CancelCauseFunc
}

type closingReason string

func (reason closingReason) Error() string { return string(reason) }

type Gateway struct {
	ctx    context.Context
	config Config
	key    noise.DHKey
	emit   func(Event) error

	mu                 sync.Mutex
	work               sync.WaitGroup
	devices            map[string]Device
	pairing            *pairingAttempt
	sessions           []*mobileSession
	failures           map[string][]time.Time
	remote             *RemoteConfig
	stopRemote         context.CancelFunc
	feishuClient       *feishuClient
	feishuCommand      chan struct{}
	devicesInitialized bool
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
		gateway.devicesInitialized = true
		gateway.devices = make(map[string]Device, len(command.Devices))
		for _, device := range command.Devices {
			gateway.devices[device.PublicKey] = device
		}
		for _, session := range gateway.sessions {
			if session.deviceID == "" {
				continue
			}
			current := gateway.devices[session.publicKey]
			if current.ID != session.deviceID || current.FeishuAccountKey != "" {
				session.stop(closingReason("revoked"))
			}
		}
		gateway.queueFeishuSyncLocked()
	case "pairing":
		if current := gateway.pairing; current != nil && current.stopVerification != nil {
			current.stopVerification()
		}
		gateway.pairing = nil
		if command.Pairing != nil {
			gateway.pairing = &pairingAttempt{Pairing: *command.Pairing, answer: make(chan PairingAnswer, 1)}
		}
	case "answer":
		if pairing := gateway.pairing; pairing != nil && pairing.ID == command.PairingID && pairing.used && command.Answer != nil {
			if !pairing.verified && command.Answer.Rejected == "" {
				return
			}
			select {
			case pairing.answer <- *command.Answer:
			default:
			}
		}
	case "revoke", "feishuRevoke":
		for _, session := range gateway.sessions {
			if session.deviceID == command.DeviceID {
				session.stop(closingReason("revoked"))
			}
		}
		if command.Type == "feishuRevoke" {
			if device := gateway.devices[command.PublicKey]; device.FeishuAccountKey != "" && device.ID == command.DeviceID {
				delete(gateway.devices, command.PublicKey)
			}
			gateway.sendFeishuLocked(BridgeCommand{Type: "revoke", Device: &Device{ID: command.DeviceID, PublicKey: command.PublicKey}})
		}
	case "feishu":
		gateway.setRemoteLocked(command.Remote)
	case "feishuNotify":
		if command.FeishuNotification != nil {
			gateway.sendFeishuLocked(BridgeCommand{Type: "notify", Event: command.FeishuNotification})
		}
	}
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

func (gateway *Gateway) admit(parent context.Context, socket *websocket.Conn, address string) {
	defer socket.CloseNow()
	if gateway.blocked(address) {
		return
	}
	socket.SetReadLimit(66 * 1024)
	ctx, stop := context.WithCancelCause(parent)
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
	if !gateway.assign(session, device) {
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
		current := gateway.pairing
		if current != nil && !current.used && current.ID == o.Pairing && current.ExpiresAt > time.Now().UnixMilli() {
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
	_ = json.Unmarshal(fields["pairingCodeEntry"], &hello.PairingCodeEntry)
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
		if device.ID == "" || device.FeishuAccountKey != "" {
			return Device{}, closingReason("revoked")
		}
		return device, nil
	}
	current := gateway.pairing
	if current != pairing || pairing.used || pairing.ExpiresAt <= time.Now().UnixMilli() {
		gateway.mu.Unlock()
		return Device{}, closingReason("error")
	}
	if gateway.devices[publicKey].FeishuAccountKey != "" {
		gateway.mu.Unlock()
		return Device{}, closingReason("revoked")
	}
	if !hello.PairingCodeEntry {
		gateway.mu.Unlock()
		return Device{}, link.control(ctx, mobileControl{Type: "pairing", State: "rejected", Reason: "client-update-required"})
	}
	deadline := time.Now().Add(min(2*time.Minute, time.Until(time.UnixMilli(pairing.ExpiresAt))))
	verifyCtx, stopVerification := context.WithDeadline(ctx, deadline)
	defer stopVerification()
	pairing.used = true
	pairing.stopVerification = stopVerification
	gateway.mu.Unlock()

	number, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return Device{}, err
	}
	code := fmt.Sprintf("%06d", number.Int64())
	if err := gateway.emit(Event{Type: "paired", PairingID: pairing.ID, PublicKey: publicKey, Hello: &hello, Code: code}); err != nil {
		return Device{}, err
	}
	approved := false
	defer func() {
		if !approved {
			_ = gateway.emit(Event{Type: "pairingFailed", PairingID: pairing.ID, PublicKey: publicKey})
		}
	}()
	verified, err := verifyPairingCode(verifyCtx, link, code)
	if !verified || err != nil {
		return Device{}, err
	}
	gateway.mu.Lock()
	if gateway.pairing != pairing || verifyCtx.Err() != nil {
		gateway.mu.Unlock()
		return Device{}, closingReason("error")
	}
	pairing.stopVerification = nil
	pairing.verified = true
	gateway.mu.Unlock()
	if err := link.control(ctx, mobileControl{Type: "pairing", State: "verified"}); err != nil {
		return Device{}, err
	}
	if err := gateway.emit(Event{Type: "pairingVerified", PairingID: pairing.ID, PublicKey: publicKey}); err != nil {
		return Device{}, err
	}
	timer := time.NewTimer(time.Until(deadline))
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
		approved = true
		return Device{ID: answer.DeviceID, PublicKey: publicKey, Access: answer.Access}, nil
	}
}

func verifyPairingCode(ctx context.Context, link *mobileLink, expected string) (bool, error) {
	state := "enter-code"
	for remaining := pairCodeAttempts; remaining > 0; remaining-- {
		if err := link.control(ctx, mobileControl{Type: "pairing", State: state, AttemptsLeft: remaining}); err != nil {
			return false, err
		}
		data, err := link.readFrame(ctx)
		if err != nil {
			return false, err
		}
		var frame struct {
			Mobile struct {
				Type string `json:"type"`
				Code string `json:"code"`
			} `json:"mobile"`
		}
		if len(data) <= 128 && json.Unmarshal(data, &frame) == nil && frame.Mobile.Type == "pairing-code" &&
			subtle.ConstantTimeCompare([]byte(frame.Mobile.Code), []byte(expected)) == 1 {
			return true, nil
		}
		state = "incorrect-code"
	}
	return false, link.control(ctx, mobileControl{Type: "pairing", State: "rejected", Reason: "code-attempts-exhausted"})
}

func (gateway *Gateway) assign(session *mobileSession, device Device) bool {
	gateway.mu.Lock()
	defer gateway.mu.Unlock()
	deviceID := device.ID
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
	session.publicKey = device.PublicKey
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
	client := map[string]string{"kind": "mobile", "deviceId": device.ID}
	handshake, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 0, "method": "system.hello", "params": map[string]any{
		"protocolVersion": protocol.Version, "client": client,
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
	bridges := gateway.remote.PhoneURLs()
	gateway.mu.Unlock()
	if hello.Features == nil {
		hello.Features = []string{}
	}
	if err := link.control(dial, mobileControl{Type: "welcome", DeviceID: device.ID, Access: device.Access,
		Computer: gateway.config.ComputerName, ServerVersion: hello.ServerVersion, Features: &hello.Features,
		Home: hello.Home, Bridges: &bridges,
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
