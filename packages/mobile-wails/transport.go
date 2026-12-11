package main

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/flynn/noise"

	"helico/internal/gateway"
)

const (
	pairPrefix = "helico://pair?p="
	chunkSize  = 60 * 1024
	headerSize = 5
	frameLimit = 8 * 1024 * 1024
)

var mobileRelayPath = regexp.MustCompile(`^/v1/phone/[A-Za-z0-9_-]{22}$`)

type Computer struct {
	Key          string   `json:"key"`
	Name         string   `json:"name"`
	Bridges      []string `json:"bridges"`
	DeviceID     string   `json:"deviceId"`
	Access       string   `json:"access"`
	PairedAt     int64    `json:"pairedAt"`
	LastOnlineAt int64    `json:"lastOnlineAt"`
}

type pairingCode struct {
	Computer
	Version int    `json:"v"`
	ID      string `json:"pairing"`
	PSK     string `json:"psk"`
}

type Welcome struct {
	Type          string          `json:"type"`
	DeviceID      string          `json:"deviceId"`
	Access        string          `json:"access"`
	Computer      string          `json:"computer"`
	ServerVersion string          `json:"serverVersion"`
	Features      []string        `json:"features"`
	Home          json.RawMessage `json:"home,omitempty"`
	Bridges       []string        `json:"bridges,omitempty"`
}

type controlFrame struct {
	Welcome
	State        string `json:"state"`
	AttemptsLeft int    `json:"attemptsLeft"`
	Reason       string `json:"reason"`
}

type connectionError struct {
	reason string
}

func (err connectionError) Error() string { return err.reason }

func decodeKey(encoded string) ([]byte, error) {
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || len(decoded) != 32 || base64.RawURLEncoding.EncodeToString(decoded) != encoded {
		return nil, errors.New("invalid mobile key")
	}
	return decoded, nil
}

func decodePairingLink(link string) (pairingCode, error) {
	var pairing pairingCode
	encoded, ok := strings.CutPrefix(strings.TrimSpace(link), pairPrefix)
	if !ok || len(encoded) > 16*1024 {
		return pairing, errors.New("invalid Helico pairing link")
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || !utf8.Valid(decoded) || json.Unmarshal(decoded, &pairing) != nil ||
		pairing.Version != gateway.MobileVersion || pairing.ID == "" || len(pairing.ID) > 100 ||
		len([]rune(pairing.Name)) > 200 || len(pairing.Bridges) > 4 {
		return pairing, errors.New("invalid Helico pairing link")
	}
	if _, err := decodeKey(pairing.Key); err != nil {
		return pairing, errors.New("invalid computer key in pairing link")
	}
	if _, err := decodeKey(pairing.PSK); err != nil {
		return pairing, errors.New("invalid secret in pairing link")
	}
	if len(pairing.Computer.urls()) == 0 {
		return pairing, connectionError{"https-service-required"}
	}
	return pairing, nil
}

func (computer Computer) urls() []string {
	urls := make([]string, 0, len(computer.Bridges))
	for _, bridge := range computer.Bridges {
		endpoint, err := url.Parse(bridge)
		if err != nil || len(bridge) > 2048 || endpoint.User != nil || endpoint.Scheme != "wss" ||
			endpoint.Hostname() == "" || strings.ContainsAny(bridge, "?#") || !mobileRelayPath.MatchString(endpoint.EscapedPath()) {
			continue
		}
		if !slices.Contains(urls, bridge) {
			urls = append(urls, bridge)
		}
	}
	return urls
}

type pairingProgress func(state string, attemptsLeft int, submit func(string) error)

var pairingDigits = regexp.MustCompile(`^[0-9]{6}$`)

func dialMobile(ctx context.Context, urls []string, computerKey []byte, device noise.DHKey, hello gateway.Hello, pairing *pairingCode, progress pairingProgress) (*mobileLink, Welcome, error) {
	for len(urls) != 0 {
		socket, index := firstSocket(ctx, urls)
		if socket == nil {
			break
		}
		urls = append(urls[:index], urls[index+1:]...)
		link, welcome, proven, err := secureMobile(ctx, socket, computerKey, device, hello, pairing, progress)
		if err == nil {
			return link, welcome, nil
		}
		_ = socket.CloseNow()
		var terminal connectionError
		if proven || errors.As(err, &terminal) {
			return nil, Welcome{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, Welcome{}, err
	}
	return nil, Welcome{}, connectionError{"unreachable"}
}

func firstSocket(ctx context.Context, endpoints []string) (*websocket.Conn, int) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type openResult struct {
		socket *websocket.Conn
		index  int
	}
	result := make(chan openResult)
	var running sync.WaitGroup
	for index, endpoint := range endpoints {
		running.Go(func() {
			timer := time.NewTimer(time.Duration(index) * 200 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			attempt, stop := context.WithTimeout(ctx, 5*time.Second)
			defer stop()
			socket, _, err := websocket.Dial(attempt, endpoint, &websocket.DialOptions{HTTPClient: &http.Client{
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			}})
			if err != nil {
				return
			}
			select {
			case result <- openResult{socket, index}:
			case <-ctx.Done():
				_ = socket.CloseNow()
			}
		})
	}
	go func() {
		running.Wait()
		close(result)
	}()
	opened := <-result
	return opened.socket, opened.index
}

func secureMobile(ctx context.Context, socket *websocket.Conn, computerKey []byte, device noise.DHKey, hello gateway.Hello, pairing *pairingCode, progress pairingProgress) (*mobileLink, Welcome, bool, error) {
	var empty Welcome
	var id string
	var psk []byte
	var placement int
	mode := "connect"
	if pairing != nil {
		mode, id, placement = "pair", pairing.ID, 3
		hello.PairingCodeEntry = true
		psk, _ = decodeKey(pairing.PSK)
	}
	version := gateway.MobileVersion
	opening, err := json.Marshal(map[string]any{"helico": "mobile", "v": version, "mode": mode, "pairing": id})
	if err != nil {
		return nil, empty, false, err
	}
	socket.SetReadLimit(noise.MaxMsgLen)
	handshakeContext, stop := context.WithTimeout(ctx, 8*time.Second)
	defer stop()
	if err := socket.Write(handshakeContext, websocket.MessageText, opening); err != nil {
		return nil, empty, false, err
	}
	handshake, err := noise.NewHandshakeState(noise.Config{
		CipherSuite: noise.NewCipherSuite(noise.DH25519, noise.CipherChaChaPoly, noise.HashBLAKE2s),
		Pattern:     noise.HandshakeXX, Initiator: true, StaticKeypair: device,
		Prologue:     fmt.Appendf(nil, "helico-mobile/%d/%s/%s", version, mode, id),
		PresharedKey: psk, PresharedKeyPlacement: placement,
	})
	if err != nil {
		return nil, empty, false, err
	}
	first, _, _, err := handshake.WriteMessage(nil, nil)
	if err != nil {
		return nil, empty, false, err
	}
	if err := socket.Write(handshakeContext, websocket.MessageBinary, first); err != nil {
		return nil, empty, false, err
	}
	second, err := binaryMessage(handshakeContext, socket)
	if err != nil {
		return nil, empty, false, err
	}
	if _, _, _, err := handshake.ReadMessage(nil, second); err != nil {
		return nil, empty, false, err
	}
	if subtle.ConstantTimeCompare(computerKey, handshake.PeerStatic()) != 1 {
		return nil, empty, false, connectionError{"identity mismatch"}
	}
	helloJSON, err := json.Marshal(hello)
	if err != nil {
		return nil, empty, true, err
	}
	third, send, receive, err := handshake.WriteMessage(nil, helloJSON)
	if err != nil {
		return nil, empty, true, err
	}
	if err := socket.Write(handshakeContext, websocket.MessageBinary, third); err != nil {
		return nil, empty, true, err
	}
	link := &mobileLink{socket: socket, send: send, receive: receive}
	verified := pairing == nil
	var submitted atomic.Bool
	deadline := 10 * time.Second
	if pairing != nil {
		deadline = 130 * time.Second
	}
	wait, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	for {
		data, err := link.read(wait)
		if err != nil {
			if ctx.Err() != nil {
				return nil, empty, true, ctx.Err()
			}
			if errors.Is(wait.Err(), context.DeadlineExceeded) {
				return nil, empty, true, connectionError{"timeout"}
			}
			return nil, empty, true, connectionError{"unreachable"}
		}
		var frame struct {
			Mobile *controlFrame `json:"mobile"`
		}
		if json.Unmarshal(data, &frame) != nil || frame.Mobile == nil {
			return nil, empty, true, connectionError{"protocol"}
		}
		control := frame.Mobile
		switch control.Type {
		case "welcome":
			if control.DeviceID == gateway.DeviceID(device.Public) && (control.Access == "view" || control.Access == "operate") &&
				control.ServerVersion != "" && control.Features != nil && len(control.Bridges) <= 4 &&
				verified {
				return link, control.Welcome, true, nil
			}
		case "closing":
			return nil, empty, true, connectionError{closingReason(control.Reason)}
		case "pairing":
			if pairing == nil {
				return nil, empty, true, connectionError{"protocol"}
			}
			switch control.State {
			case "rejected":
				switch control.Reason {
				case "expired", "timeout", "code-attempts-exhausted", "client-update-required":
					return nil, empty, true, connectionError{control.Reason}
				default:
					return nil, empty, true, connectionError{"rejected"}
				}
			case "confirming":
				return nil, empty, true, connectionError{"desktop-update-required"}
			case "enter-code", "incorrect-code":
				if verified || progress == nil || control.AttemptsLeft < 1 || control.AttemptsLeft > 3 {
					return nil, empty, true, connectionError{"protocol"}
				}
				submitted.Store(false)
				progress(control.State, control.AttemptsLeft, func(code string) error {
					if !pairingDigits.MatchString(code) || !submitted.CompareAndSwap(false, true) {
						return errors.New("pairing code is no longer requested")
					}
					frame, _ := json.Marshal(map[string]any{"mobile": map[string]string{"type": "pairing-code", "code": code}})
					write, stop := context.WithTimeout(wait, 5*time.Second)
					defer stop()
					return link.write(write, frame)
				})
				continue
			case "verified":
				if progress == nil || !submitted.Load() {
					return nil, empty, true, connectionError{"protocol"}
				}
				verified = true
				progress(control.State, 0, nil)
				continue
			}
		}
		return nil, empty, true, connectionError{"protocol"}
	}
}

func closingReason(reason string) string {
	switch reason {
	case "revoked", "shutdown", "replaced":
		return reason
	default:
		return "error"
	}
}

type mobileLink struct {
	socket  *websocket.Conn
	send    *noise.CipherState
	receive *noise.CipherState
	writeMu sync.Mutex
	written uint64
	readSeq uint64
}

func binaryMessage(ctx context.Context, socket *websocket.Conn) ([]byte, error) {
	kind, data, err := socket.Read(ctx)
	if err == nil && kind != websocket.MessageBinary {
		err = errors.New("expected a binary mobile message")
	}
	return data, err
}

func (link *mobileLink) write(ctx context.Context, frame []byte) error {
	if len(frame) > frameLimit || !utf8.Valid(frame) {
		return errors.New("invalid mobile RPC frame")
	}
	link.writeMu.Lock()
	defer link.writeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	for {
		if link.written > 1<<32-1 {
			return errors.New("mobile sequence exhausted")
		}
		size := min(chunkSize, len(frame))
		chunk := make([]byte, headerSize+size)
		if size == len(frame) {
			chunk[0] = 1
		}
		binary.BigEndian.PutUint32(chunk[1:headerSize], uint32(link.written))
		copy(chunk[headerSize:], frame[:size])
		ciphertext, err := link.send.Encrypt(nil, nil, chunk)
		if err != nil {
			return err
		}
		if err := link.socket.Write(ctx, websocket.MessageBinary, ciphertext); err != nil {
			return err
		}
		link.written++
		frame = frame[size:]
		if len(frame) == 0 {
			return nil
		}
	}
}

func (link *mobileLink) read(ctx context.Context) ([]byte, error) {
	data, err := binaryMessage(ctx, link.socket)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var frame []byte
	for {
		if len(data) < headerSize+16 || len(data) > headerSize+chunkSize+16 {
			return nil, errors.New("invalid mobile chunk size")
		}
		chunk, err := link.receive.Decrypt(nil, nil, data)
		if err != nil {
			return nil, err
		}
		if chunk[0] > 1 || uint64(binary.BigEndian.Uint32(chunk[1:headerSize])) != link.readSeq {
			return nil, errors.New("invalid mobile chunk sequence")
		}
		link.readSeq++
		if len(frame)+len(chunk)-headerSize > frameLimit || (chunk[0] == 0 && len(chunk) != headerSize+chunkSize) {
			return nil, errors.New("invalid mobile frame size")
		}
		frame = append(frame, chunk[headerSize:]...)
		if chunk[0] == 1 {
			if !utf8.Valid(frame) {
				return nil, errors.New("invalid mobile frame encoding")
			}
			return frame, nil
		}
		data, err = binaryMessage(ctx, link.socket)
		if err != nil {
			return nil, err
		}
	}
}
