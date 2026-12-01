package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"time"

	"github.com/coder/websocket"
)

const BridgeDefaultPort = "7830"

var (
	bridgeIDPattern     = regexp.MustCompile(`^[A-Za-z0-9_-]{22}$`)
	bridgeStreamPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16}$`)
	bridgeRetry         = []time.Duration{time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute}
)

type bridgeControl struct {
	Type   string `json:"type"`
	Stream string `json:"stream,omitempty"`
	From   string `json:"from,omitempty"`
}

func (config *BridgeConfig) baseURL() string {
	address := config.Address
	if _, _, err := net.SplitHostPort(address); err != nil {
		address = net.JoinHostPort(address, BridgeDefaultPort)
	}
	return "ws://" + address + "/v1/"
}

func (config *BridgeConfig) PhoneURLs() []string {
	if config == nil {
		return []string{}
	}
	return []string{config.baseURL() + "phone/" + config.ID}
}

func (gateway *Gateway) setBridgeLocked(config *BridgeConfig) {
	if config != nil && gateway.bridge != nil && *config == *gateway.bridge {
		return
	}
	if gateway.stopBridge != nil {
		gateway.stopBridge()
		gateway.stopBridge = nil
	}
	gateway.bridge = config
	if config == nil {
		return
	}
	ctx, stop := context.WithCancel(gateway.ctx)
	gateway.stopBridge = stop
	go gateway.runBridge(ctx, *config)
}

func (gateway *Gateway) runBridge(ctx context.Context, config BridgeConfig) {
	active := make(chan struct{}, 16)
	attempt := 0
	for ctx.Err() == nil {
		_ = gateway.emit(Event{Type: "bridge", Address: config.Address, State: "connecting"})
		err := gateway.bridgeControl(ctx, config, active, func() {
			attempt = 0
			_ = gateway.emit(Event{Type: "bridge", Address: config.Address, State: "connected"})
		})
		if ctx.Err() != nil {
			return
		}
		message := "connection closed"
		if err != nil {
			message = err.Error()
		}
		if websocket.CloseStatus(err) == 4401 {
			message = "wrong-secret"
		}
		_ = gateway.emit(Event{Type: "bridge", Address: config.Address, State: "failed", Message: message})
		delay := bridgeRetry[min(attempt, len(bridgeRetry)-1)]
		attempt++
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func dialBridge(ctx context.Context, config BridgeConfig, path string) (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	if !bridgeIDPattern.MatchString(config.ID) || len(config.Secret) < 32 || len(config.Secret) > 100 {
		return nil, errors.New("invalid bridge identity")
	}
	socket, response, err := websocket.Dial(ctx, config.baseURL()+path, nil)
	if err != nil {
		if response != nil {
			return nil, fmt.Errorf("HTTP %d", response.StatusCode)
		}
		return nil, err
	}
	socket.SetReadLimit(70 * 1024)
	frame, _ := json.Marshal(map[string]string{"secret": config.Secret})
	if err := socket.Write(ctx, websocket.MessageText, frame); err != nil {
		_ = socket.CloseNow()
		return nil, err
	}
	return socket, nil
}

func (gateway *Gateway) bridgeControl(ctx context.Context, config BridgeConfig, active chan struct{}, ready func()) error {
	socket, err := dialBridge(ctx, config, "computer/"+config.ID)
	if err != nil {
		return err
	}
	defer socket.CloseNow()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	go pingBridge(ctx, socket, 25*time.Second)
	for {
		kind, data, err := socket.Read(ctx)
		if err != nil {
			return err
		}
		var message bridgeControl
		if kind != websocket.MessageText || json.Unmarshal(data, &message) != nil {
			continue
		}
		if message.Type == "ready" {
			ready()
			continue
		}
		if message.Type != "incoming" || !bridgeStreamPattern.MatchString(message.Stream) || len(message.From) > 64 {
			continue
		}
		address := "bridge:" + message.From
		if gateway.blocked(address) {
			continue
		}
		select {
		case active <- struct{}{}:
			go func() {
				defer func() { <-active }()
				if stream, err := dialBridge(ctx, config, "accept/"+config.ID+"/"+message.Stream); err == nil {
					gateway.admit(stream, address)
				}
			}()
		default:
		}
	}
}

func pingBridge(ctx context.Context, socket *websocket.Conn, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			probe, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := socket.Ping(probe)
			cancel()
			if err != nil {
				_ = socket.CloseNow()
				return
			}
		}
	}
}
