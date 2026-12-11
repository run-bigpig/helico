package gateway

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

var errUnifiedServiceRequired = errors.New("unified HTTPS remote service required")

var remoteHTTPClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("service redirect rejected") },
}

func ValidPublicKey(value string) bool {
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(value)
	return len(value) == 43 && err == nil && len(decoded) == 32 && base64.RawURLEncoding.EncodeToString(decoded) == value
}

func ValidRemoteOrigin(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Scheme == "https" && parsed.Hostname() != "" && parsed.User == nil && raw == "https://"+parsed.Host
}

func (config *RemoteConfig) PhoneURLs() []string {
	if config == nil || !ValidRemoteOrigin(config.URL) || !bridgeIDPattern.MatchString(config.ID) {
		return []string{}
	}
	return []string{config.baseURL() + "phone/" + config.ID}
}

func (config RemoteConfig) baseURL() string {
	return "wss://" + strings.TrimPrefix(config.URL, "https://") + "/v1/"
}

type feishuClient struct {
	socket   *websocket.Conn
	ctx      context.Context
	mu       sync.Mutex
	waiting  map[string]chan BridgeResult
	draining bool
}

func (client *feishuClient) call(ctx context.Context, command BridgeCommand) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := client.ctx.Err(); err != nil {
		return err
	}
	command.Request = rand.Text()
	result := make(chan BridgeResult, 1)
	client.mu.Lock()
	client.waiting[command.Request] = result
	client.mu.Unlock()
	defer func() {
		client.mu.Lock()
		delete(client.waiting, command.Request)
		client.mu.Unlock()
	}()
	data, err := json.Marshal(command)
	if err != nil {
		return err
	}
	if err := writeBridgeMessage(ctx, client.socket, websocket.MessageText, data); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-client.ctx.Done():
		return client.ctx.Err()
	case reply := <-result:
		if reply.Error != "" {
			return errors.New(reply.Error)
		}
		return nil
	}
}

func (gateway *Gateway) setRemoteLocked(config *RemoteConfig) {
	if config != nil && gateway.remote != nil && *config == *gateway.remote {
		return
	}
	if gateway.stopRemote != nil {
		gateway.stopRemote()
		gateway.stopRemote = nil
	}
	gateway.feishuClient = nil
	gateway.remote = config
	if config == nil {
		return
	}
	ctx, stop := context.WithCancel(gateway.ctx)
	gateway.stopRemote = stop
	gateway.work.Go(func() { gateway.runRemote(ctx, *config) })
}

func (gateway *Gateway) runRemote(ctx context.Context, config RemoteConfig) {
	if !ValidRemoteOrigin(config.URL) || !bridgeIDPattern.MatchString(config.ID) || len(config.Secret) < 32 || len(config.Secret) > 100 {
		_ = gateway.emit(Event{Type: "feishu", State: "failed", Message: "invalid service settings"})
		return
	}
	attempt := 0
	for ctx.Err() == nil {
		_ = gateway.emit(Event{Type: "feishu", State: "connecting"})
		err := gateway.remoteControl(ctx, config, func() {
			attempt = 0
			config.EnrollmentToken = ""
		})
		if ctx.Err() != nil {
			return
		}
		message := "service unavailable"
		switch {
		case websocket.CloseStatus(err) == 4401:
			message = "enrollment-rejected"
		case errors.Is(err, errUnifiedServiceRequired):
			message = "wrong-service"
		}
		_ = gateway.emit(Event{Type: "feishu", State: "failed", Message: message})
		delay := bridgeRetry[min(attempt, len(bridgeRetry)-1)]
		attempt++
		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
	}
}

func (config RemoteConfig) dial(ctx context.Context, path string, key string) (*websocket.Conn, error) {
	ctx, stop := context.WithTimeout(ctx, handshakeTimeout)
	defer stop()
	socket, _, err := websocket.Dial(ctx, config.baseURL()+path, &websocket.DialOptions{HTTPClient: remoteHTTPClient})
	if err != nil {
		return nil, err
	}
	socket.SetReadLimit(70 * 1024)
	if key == "" {
		config.EnrollmentToken = ""
	}
	data, _ := json.Marshal(struct {
		Secret          string `json:"secret"`
		EnrollmentToken string `json:"enrollmentToken,omitempty"`
		PublicKey       string `json:"publicKey,omitempty"`
	}{config.Secret, config.EnrollmentToken, key})
	if err := socket.Write(ctx, websocket.MessageText, data); err != nil {
		socket.CloseNow()
		return nil, err
	}
	return socket, nil
}

func (gateway *Gateway) remoteControl(parent context.Context, config RemoteConfig, onReady func()) error {
	check, cancel := context.WithTimeout(parent, handshakeTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(check, http.MethodGet, config.URL+BridgeHealthPath, nil)
	if err != nil {
		return err
	}
	response, err := remoteHTTPClient.Do(request)
	if err != nil {
		return err
	}
	var identity bridgeHealth
	err = json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&identity)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || err != nil || identity.Service != bridgeServiceName {
		return errUnifiedServiceRequired
	}
	cancel()
	key := base64.RawURLEncoding.EncodeToString(gateway.key.Public)
	socket, err := config.dial(parent, "computer/"+config.ID, key)
	if err != nil {
		return err
	}
	defer socket.CloseNow()
	ctx, stop := context.WithCancel(parent)
	defer stop()
	client := &feishuClient{socket: socket, ctx: ctx, waiting: make(map[string]chan BridgeResult)}
	var streams sync.Map
	defer func() {
		gateway.mu.Lock()
		if gateway.feishuClient == client {
			gateway.feishuClient = nil
		}
		gateway.mu.Unlock()
	}()
	go pingBridge(ctx, socket, 25*time.Second)
	for {
		kind, data, err := socket.Read(ctx)
		if err != nil {
			return err
		}
		var message bridgeControl
		if kind != websocket.MessageText || json.Unmarshal(data, &message) != nil {
			return errors.New("invalid control frame")
		}
		switch message.Type {
		case "ready":
			gateway.mu.Lock()
			if parent.Err() != nil || gateway.feishuClient != nil {
				gateway.mu.Unlock()
				return errors.New("stale control connection")
			}
			gateway.feishuClient = client
			gateway.queueFeishuSyncLocked()
			gateway.mu.Unlock()
			onReady()
			if err := gateway.emit(Event{Type: "feishuBindings", FeishuBindings: append([]FeishuBinding{}, message.Bindings...)}); err != nil {
				return err
			}
			if err := gateway.emit(Event{Type: "feishu", State: "connected"}); err != nil {
				return err
			}
		case "bindings":
			if err := gateway.emit(Event{Type: "feishuBindings", FeishuBindings: append([]FeishuBinding{}, message.Bindings...)}); err != nil {
				return err
			}
		case "result":
			client.mu.Lock()
			if waiting := client.waiting[message.Request]; waiting != nil && message.Result != nil {
				select {
				case waiting <- *message.Result:
				default:
				}
			}
			client.mu.Unlock()
		case "departed":
			if cancel, ok := streams.Load(message.Stream); ok {
				cancel.(context.CancelFunc)()
			}
		case "incoming":
			address := "bridge:" + message.From
			if !bridgeStreamPattern.MatchString(message.Stream) || len(address) > 75 || gateway.blocked(address) {
				continue
			}
			streamCtx, cancel := context.WithCancel(ctx)
			streams.Store(message.Stream, cancel)
			go func() {
				defer cancel()
				defer streams.Delete(message.Stream)
				stream, err := config.dial(streamCtx, "accept/"+config.ID+"/"+message.Stream, "")
				if err == nil {
					gateway.admit(streamCtx, stream, address)
				}
			}()
		}
	}
}

func (gateway *Gateway) sendFeishuLocked(command BridgeCommand) {
	client := gateway.feishuClient
	if client == nil || client.draining {
		return
	}
	previous := gateway.feishuCommand
	done := make(chan struct{})
	gateway.feishuCommand = done
	gateway.work.Go(func() {
		defer close(done)
		if previous != nil {
			select {
			case <-previous:
			case <-client.ctx.Done():
			case <-gateway.ctx.Done():
			}
		}
		ctx, stop := context.WithTimeout(gateway.ctx, handshakeTimeout)
		defer stop()
		defer context.AfterFunc(client.ctx, stop)()
		if command.Type == "sync" {
			gateway.mu.Lock()
			command.Devices = gateway.feishuDevicesLocked()
			gateway.mu.Unlock()
		}
		err := client.call(ctx, command)
		if err != nil && (command.Type == "sync" || command.Type == "revoke") {
			_ = client.socket.CloseNow()
		}
	})
}

func (gateway *Gateway) drainFeishuCommands() {
	gateway.mu.Lock()
	client, pending := gateway.feishuClient, gateway.feishuCommand
	if client != nil {
		client.draining = true
	}
	gateway.mu.Unlock()
	if client == nil || pending == nil {
		return
	}
	select {
	case <-pending:
	case <-client.ctx.Done():
	case <-time.After(time.Second):
	}
}

func (gateway *Gateway) queueFeishuSyncLocked() {
	if gateway.devicesInitialized {
		gateway.sendFeishuLocked(BridgeCommand{Type: "sync"})
	}
}

func (gateway *Gateway) feishuDevicesLocked() []Device {
	devices := make([]Device, 0, len(gateway.devices))
	for _, device := range gateway.devices {
		if device.FeishuAccountKey != "" {
			devices = append(devices, device)
		}
	}
	return devices
}
