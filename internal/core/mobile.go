package core

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/flynn/noise"
	"github.com/google/uuid"

	"helico/internal/gateway"
	"helico/internal/privatejson"
	"helico/internal/protocol"
	"helico/internal/store"
)

var gatewayRestartDelays = []time.Duration{time.Second, 5 * time.Second, 30 * time.Second, time.Minute}

type mobileService struct {
	server *Server
	binary string
	name   string

	mu                   sync.Mutex
	endpoint             *http.Server
	settings             store.MobileSettings
	state                string
	failure              *string
	key                  noise.DHKey
	child                *gateway.Child
	restart              *time.Timer
	attempts             int
	pairing              *mobilePairing
	online               map[string]int
	seen                 map[string]mobileConversationState
	pushed               map[mobilePushKey]time.Time
	tasks                map[string]protocol.TaskStatus
	alerts               []gateway.FeishuNotification
	remote               *gateway.RemoteConfig
	remoteState          string
	remoteError          *string
	remoteEnrolled       bool
	remoteRemoving       bool
	feishuRecipientCount int
}

type mobilePairing struct {
	ID        string                `json:"id"`
	URI       string                `json:"uri"`
	ExpiresAt int64                 `json:"expiresAt"`
	Request   *mobilePairingRequest `json:"request"`
	timer     *time.Timer
}

type mobilePairingRequest struct {
	Name      string `json:"name"`
	Platform  string `json:"platform"`
	Code      string `json:"code"`
	Verified  bool   `json:"verified"`
	publicKey string
}

type mobileStatusDevice struct {
	store.MobileDevice
	Online bool   `json:"online"`
	Source string `json:"source,omitempty"`
}

type mobileStatus struct {
	store.MobileSettings
	State   string               `json:"state"`
	Error   *string              `json:"error"`
	Pairing *mobilePairing       `json:"pairing"`
	Devices []mobileStatusDevice `json:"devices"`
	Feishu  *mobileRemoteStatus  `json:"feishu"`
}

func (s *Server) StartMobile(endpoint protocol.CoreEndpoint, binary string) error {
	if endpoint.Token == "" || endpoint.Token != s.token || binary == "" {
		return protocol.Reject("mobile-unavailable", "the remote access companion is unavailable")
	}
	info, err := os.Stat(binary)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || !filepath.IsAbs(binary) {
		return protocol.Reject("mobile-unavailable", "the remote access companion path is invalid")
	}
	settings, err := s.db.MobileSettings(s.ctx)
	if err != nil {
		return err
	}
	settings.Enabled = settings.Enabled && settings.RemoteAccessOptIn
	name, _ := os.Hostname()
	if name == "" {
		name = "Helico"
	}
	service := &mobileService{server: s, binary: binary, name: name, settings: settings, state: "off",
		remoteState: "off",
		online:      make(map[string]int), seen: make(map[string]mobileConversationState), pushed: make(map[mobilePushKey]time.Time),
		tasks: make(map[string]protocol.TaskStatus)}
	if tasks, err := s.db.Tasks(s.ctx, ""); err == nil {
		for _, task := range tasks {
			service.tasks[task.ID] = task.Status
		}
	}
	service.loadRemoteConfig()
	service.settings.Enabled = service.settings.Enabled && service.remote != nil
	service.mu.Lock()
	defer service.mu.Unlock()
	if !s.mobile.CompareAndSwap(nil, service) {
		return protocol.Reject("mobile-unavailable", "remote access is already configured")
	}
	if service.settings.Enabled {
		service.launchLocked()
	}
	return nil
}

func (service *mobileService) startEndpointLocked() (*http.Server, string, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, "", err
	}
	token := base64.RawURLEncoding.EncodeToString(randBytes(32))
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second}
	server.Handler = http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		host, _, _ := net.SplitHostPort(request.RemoteAddr)
		if host != "127.0.0.1" || request.URL.Path != "/remote-gateway" || !validRPCToken(request, token) {
			http.Error(writer, "Unauthorized", http.StatusUnauthorized)
			return
		}
		service.server.serveRPC(writer, request, service, server)
	})
	go func() { _ = server.Serve(listener) }()
	return server, "ws://" + listener.Addr().String() + "/remote-gateway?token=" + token, nil
}

func randBytes(size int) []byte {
	data := make([]byte, size)
	_, _ = rand.Read(data)
	return data
}

func (service *mobileService) stopEndpointLocked() {
	if service.endpoint != nil {
		_ = service.endpoint.Close()
		service.endpoint = nil
	}
	service.cancelSessionsLocked(func(*mobileIdentity) bool { return true })
}

func (service *mobileService) cancelSessionsLocked(match func(*mobileIdentity) bool) {
	service.server.clientsMu.Lock()
	defer service.server.clientsMu.Unlock()
	for client := range service.server.clients {
		if !client.gateway {
			continue
		}
		if match(client.mobileID.Load()) {
			client.cancel()
		}
	}
}

func (service *mobileService) invalidateMobileDeviceLocked(id string) {
	service.server.clientsMu.Lock()
	defer service.server.clientsMu.Unlock()
	for client := range service.server.clients {
		if identity := client.mobileID.Load(); identity != nil && identity.DeviceID == id {
			client.mobileBlocked.Store(true)
			time.AfterFunc(time.Second, client.cancel)
		}
	}
}

func (service *mobileService) statusLocked() (mobileStatus, error) {
	devices, err := service.server.db.MobileDevices(service.server.ctx)
	status := mobileStatus{MobileSettings: service.settings, State: service.state, Error: service.failure,
		Devices: make([]mobileStatusDevice, 0, len(devices))}
	if current := service.pairing; current != nil {
		pairing := *current
		status.Pairing = &pairing
	}
	if service.remote != nil {
		status.Feishu = &mobileRemoteStatus{URL: service.remote.URL, State: service.remoteState, Error: service.remoteError, Enrolled: service.remoteEnrolled}
		if service.remoteRemoving {
			status.Feishu.Error = new("removing")
		}
	}
	for _, device := range devices {
		if service.remoteRemoving && device.FeishuAccountKey != "" {
			continue
		}
		row := mobileStatusDevice{MobileDevice: device, Online: service.online[device.ID] > 0}
		if device.FeishuAccountKey != "" {
			row.Source = "feishu"
		}
		status.Devices = append(status.Devices, row)
	}
	return status, err
}

func (service *mobileService) changedLocked() (mobileStatus, error) {
	status, err := service.statusLocked()
	if err == nil {
		service.server.broadcast("mobile.changed", map[string]any{"status": status})
	}
	return status, err
}

func (service *mobileService) sendLocked(command gateway.Command) {
	if service.child != nil {
		if err := service.child.Send(command); err != nil && service.server.ctx.Err() == nil {
			log.Printf("phone gateway IPC: %v", err)
			service.stopEndpointLocked()
		}
	}
}

func (service *mobileService) devicesLocked() ([]gateway.Device, error) {
	devices, err := service.server.db.MobileDevices(service.server.ctx)
	if err != nil {
		return nil, err
	}
	rules := make([]gateway.Device, 0, len(devices))
	for _, device := range devices {
		if service.remoteRemoving && device.FeishuAccountKey != "" {
			continue
		}
		rules = append(rules, gateway.Device{ID: device.ID, PublicKey: device.PublicKey, Access: device.Access, FeishuAccountKey: device.FeishuAccountKey})
	}
	return rules, nil
}

func (service *mobileService) refreshMobileDevicesLocked() {
	devices, err := service.devicesLocked()
	if err != nil {
		log.Printf("Read remote access devices: %v", err)
		return
	}
	service.sendLocked(gateway.Command{Type: "devices", Devices: devices})
}

func (service *mobileService) loadKeyLocked() error {
	if service.key.Private != nil {
		return nil
	}
	dir := filepath.Join(service.server.dataHome, "mobile")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	name := filepath.Join(dir, "key.json")
	var saved struct {
		PrivateKey string `json:"privateKey"`
	}
	data, err := os.ReadFile(name)
	if err == nil {
		if json.Unmarshal(data, &saved) != nil {
			return fmt.Errorf("the remote access identity file is invalid")
		}
		key, err := gateway.PrivateKey(saved.PrivateKey)
		if err != nil {
			return fmt.Errorf("the remote access identity key is invalid")
		}
		service.key = key
		return nil
	}
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	key, err := noise.DH25519.GenerateKeypair(rand.Reader)
	if err != nil {
		return err
	}
	saved.PrivateKey = base64.RawURLEncoding.EncodeToString(key.Private)
	if err := privatejson.Write(name, saved); err != nil {
		return err
	}
	service.key = key
	return nil
}

func (service *mobileService) launchLocked() {
	if service.child != nil || service.remote == nil || !service.settings.Enabled || service.server.ctx.Err() != nil {
		return
	}
	if err := service.startChildLocked(); err != nil {
		message := err.Error()
		service.state, service.failure = "failed", &message
		service.retryLocked()
	}
}

func (service *mobileService) startChildLocked() error {
	if err := service.loadKeyLocked(); err != nil {
		return err
	}
	devices, err := service.devicesLocked()
	if err != nil {
		return err
	}
	endpoint, coreURL, err := service.startEndpointLocked()
	if err != nil {
		return err
	}
	service.endpoint = endpoint
	child, err := gateway.Launch(service.binary, os.Stderr)
	if err != nil {
		service.stopEndpointLocked()
		return err
	}
	config := gateway.Config{PrivateKey: base64.RawURLEncoding.EncodeToString(service.key.Private),
		CoreURL: coreURL, ComputerName: service.name}
	commands := []gateway.Command{
		{Type: "start", Config: &config}, {Type: "devices", Devices: devices}, {Type: "feishu", Remote: service.remote},
	}
	for _, command := range commands {
		if err := child.Send(command); err != nil {
			service.stopEndpointLocked()
			child.Close()
			return err
		}
	}
	service.child = child
	service.state, service.failure = "starting", nil
	service.remoteState, service.remoteError = "connecting", nil
	go service.watchChild(child)
	return nil
}

func (service *mobileService) watchChild(child *gateway.Child) {
	for event := range child.Events {
		service.mu.Lock()
		if service.child == child {
			switch event.Type {
			case "started":
				service.state, service.failure, service.attempts = "running", nil, 0
			case "paired":
				service.pairedLocked(event)
			case "pairingVerified", "pairingFailed":
				service.pairingProgressLocked(event)
			case "feishu", "feishuBindings":
				service.remoteEventLocked(event)
			}
			_, _ = service.changedLocked()
		}
		service.mu.Unlock()
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.child != child {
		return
	}
	service.child = nil
	service.stopEndpointLocked()
	service.remoteState, service.remoteError = "off", nil
	service.closePairingLocked("shutdown")
	service.state = "starting"
	service.retryLocked()
	_, _ = service.changedLocked()
}

func (service *mobileService) retryLocked() {
	if service.restart != nil || !service.settings.Enabled || service.server.ctx.Err() != nil {
		return
	}
	delay := gatewayRestartDelays[min(service.attempts, len(gatewayRestartDelays)-1)]
	service.attempts++
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		service.mu.Lock()
		defer service.mu.Unlock()
		if service.restart == timer {
			service.restart = nil
			service.launchLocked()
			_, _ = service.changedLocked()
		}
	})
	service.restart = timer
}

func (service *mobileService) stopLocked() {
	if service.restart != nil {
		service.restart.Stop()
		service.restart = nil
	}
	service.closePairingLocked("shutdown")
	service.stopEndpointLocked()
	if service.child != nil {
		service.child.Close()
		service.child = nil
	}
	service.state, service.failure, service.attempts = "off", nil, 0
	service.remoteState, service.remoteError = "off", nil
	if !service.settings.Enabled {
		service.alerts = nil
	}
}

func (service *mobileService) closePairingLocked(reason string) {
	pairing := service.pairing
	if pairing == nil {
		return
	}
	pairing.timer.Stop()
	service.pairing = nil
	// A handshake may have just finished in the child even if its event is still queued.
	service.sendLocked(gateway.Command{Type: "answer", PairingID: pairing.ID, Answer: &gateway.PairingAnswer{Rejected: reason}})
	service.sendLocked(gateway.Command{Type: "pairing"})
}

func (service *mobileService) pairingTimer(pairing *mobilePairing, duration time.Duration, reason string) *time.Timer {
	var timer *time.Timer
	timer = time.AfterFunc(duration, func() {
		service.mu.Lock()
		defer service.mu.Unlock()
		if service.pairing == pairing && pairing.timer == timer {
			service.closePairingLocked(reason)
			_, _ = service.changedLocked()
		}
	})
	return timer
}

func (service *mobileService) pairedLocked(event gateway.Event) {
	pairing := service.pairing
	if pairing == nil || pairing.ID != event.PairingID || pairing.Request != nil || pairing.ExpiresAt <= time.Now().UnixMilli() || event.Hello == nil {
		service.sendLocked(gateway.Command{Type: "answer", PairingID: event.PairingID, Answer: &gateway.PairingAnswer{Rejected: "expired"}})
		return
	}
	pairing.Request = &mobilePairingRequest{Name: event.Hello.Name, Platform: event.Hello.Platform, Code: event.Code, publicKey: event.PublicKey}
	pairing.timer.Stop()
	pairing.timer = service.pairingTimer(pairing, 2*time.Minute, "timeout")
}

func (service *mobileService) pairingProgressLocked(event gateway.Event) {
	pairing := service.pairing
	if pairing == nil || pairing.ID != event.PairingID || pairing.Request == nil || pairing.Request.publicKey != event.PublicKey {
		return
	}
	if event.Type == "pairingVerified" {
		pairing.Request.Verified = true
	} else {
		service.closePairingLocked("cancelled")
	}
}

func (service *mobileService) beginPairingLocked() (mobilePairing, error) {
	if service.state != "running" || service.child == nil || service.remoteState != "connected" || service.remoteRemoving {
		return mobilePairing{}, protocol.Reject("mobile-not-running", "connect the HTTPS service before pairing a phone")
	}
	service.closePairingLocked("replaced")
	var random [32]byte
	_, _ = rand.Read(random[:])
	psk := base64.RawURLEncoding.EncodeToString(random[:])
	id := uuid.NewString()
	code, err := json.Marshal(map[string]any{"v": gateway.MobileVersion, "name": service.name,
		"key": base64.RawURLEncoding.EncodeToString(service.key.Public), "pairing": id, "psk": psk,
		// Older App builds still require these fields. An empty host list prevents a direct connection.
		"port": 7820, "hosts": []string{}, "bridges": service.remote.PhoneURLs()})
	if err != nil {
		return mobilePairing{}, err
	}
	pairing := &mobilePairing{ID: id, ExpiresAt: time.Now().Add(5 * time.Minute).UnixMilli(),
		URI: "helico://pair?p=" + base64.RawURLEncoding.EncodeToString(code)}
	pairing.timer = service.pairingTimer(pairing, 5*time.Minute, "expired")
	service.pairing = pairing
	service.sendLocked(gateway.Command{Type: "pairing", Pairing: &gateway.Pairing{ID: id, PSK: psk, ExpiresAt: pairing.ExpiresAt}})
	_, err = service.changedLocked()
	return *pairing, err
}

func (service *mobileService) confirmLocked(id string, access *string) error {
	pairing := service.pairing
	if pairing == nil || pairing.ID != id || pairing.Request == nil {
		return protocol.Reject("mobile-pairing-gone", "this pairing is no longer open")
	}
	if access == nil {
		service.closePairingLocked("refused")
		return nil
	}
	request := pairing.Request
	if !request.Verified {
		return protocol.Reject("mobile-pairing-code-required", "enter the code on the client before approving")
	}
	key, err := base64.RawURLEncoding.DecodeString(request.publicKey)
	if err != nil || len(key) != 32 {
		return fmt.Errorf("invalid phone key in pairing %s", id)
	}
	device := store.MobileDevice{ID: gateway.DeviceID(key), Name: request.Name, Platform: request.Platform,
		PublicKey: request.publicKey, Access: *access, PairedAt: time.Now().UnixMilli()}
	if err := service.server.db.SaveMobileDevice(service.server.ctx, device); err != nil {
		return err
	}
	answer := gateway.Command{Type: "answer", PairingID: id, Answer: &gateway.PairingAnswer{DeviceID: device.ID, Access: *access}}
	service.refreshMobileDevicesLocked()
	service.sendLocked(answer)
	pairing.timer.Stop()
	service.pairing = nil
	service.sendLocked(gateway.Command{Type: "pairing"})
	return nil
}

func mobilePushURLValid(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || len(utf16.Encode([]rune(raw))) > 500 || parsed.Hostname() == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return false
	}
	if port := parsed.Port(); port != "" {
		_, err = strconv.ParseUint(port, 10, 16)
	}
	return err == nil
}

func (service *mobileService) updateOnline(ctx context.Context, id string, delta int) {
	service.mu.Lock()
	defer service.mu.Unlock()
	service.updateOnlineLocked(ctx, id, delta)
}

func (service *mobileService) updateOnlineLocked(ctx context.Context, id string, delta int) {
	service.online[id] += delta
	if service.online[id] <= 0 {
		delete(service.online, id)
	}
	if err := service.server.db.MarkMobileSeen(ctx, id, time.Now().UnixMilli()); err != nil && ctx.Err() == nil {
		log.Printf("record phone connection: %v", err)
	}
	_, _ = service.changedLocked()
}
