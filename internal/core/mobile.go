package core

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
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
	server    *Server
	binary    string
	coreURL   string
	token     string
	name      string
	available bool

	mu          sync.Mutex
	settings    store.MobileSettings
	state       string
	failure     *string
	key         noise.DHKey
	hosts       []string
	child       *gateway.Child
	restart     *time.Timer
	attempts    int
	pairing     *mobilePairing
	online      map[string]int
	seen        map[string]mobileConversationState
	pushed      map[mobilePushKey]time.Time
	bridge      *gateway.BridgeConfig
	bridgeState string
	bridgeError *string
	relay       *gateway.RelayConfig
	relayID     string
	relayState  string
	relayError  *string
	handshakeAt *int64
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
	publicKey string
}

type mobileStatusDevice struct {
	store.MobileDevice
	Online bool `json:"online"`
}

type mobileStatus struct {
	store.MobileSettings
	State     string               `json:"state"`
	Error     *string              `json:"error"`
	Addresses []string             `json:"addresses"`
	Pairing   *mobilePairing       `json:"pairing"`
	Devices   []mobileStatusDevice `json:"devices"`
	Bridge    *mobileBridgeStatus  `json:"bridge"`
	Relay     *mobileRelayStatus   `json:"relay"`
}

func (s *Server) StartMobile(endpoint protocol.CoreEndpoint, binary string) error {
	// Phone connectivity is intentionally unavailable in the current Helico desktop
	// release. Keep the legacy implementation isolated so no gateway process can be
	// started accidentally by a caller that still knows this historical hook.
	return protocol.Reject("mobile-unavailable", "phone connectivity is deferred")
}

func (service *mobileService) statusLocked() (mobileStatus, error) {
	devices, err := service.server.db.MobileDevices(service.server.ctx)
	status := mobileStatus{MobileSettings: service.settings, State: service.state, Error: service.failure,
		Addresses: service.addressesLocked(), Devices: make([]mobileStatusDevice, 0, len(devices))}
	if current := service.pairing; current != nil {
		pairing := *current
		status.Pairing = &pairing
	}
	if service.bridge != nil {
		status.Bridge = &mobileBridgeStatus{Address: service.bridge.Address, State: service.bridgeState, Error: service.bridgeError}
	}
	if config := service.relay; config != nil {
		status.Relay = &mobileRelayStatus{Server: config.Server, Port: config.Port, Address: gateway.RelayAddress,
			State: service.relayState, Error: service.relayError, HandshakeAt: service.handshakeAt, Bandwidth: config.Bandwidth}
	}
	for _, device := range devices {
		status.Devices = append(status.Devices, mobileStatusDevice{MobileDevice: device, Online: service.online[device.ID] > 0})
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
		rules = append(rules, gateway.Device{ID: device.ID, PublicKey: device.PublicKey, Access: device.Access})
	}
	return rules, nil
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
	if err == nil && json.Unmarshal(data, &saved) == nil {
		if key, err := gateway.PrivateKey(saved.PrivateKey); err == nil {
			service.key = key
			return nil
		}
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
	if service.child != nil || !service.settings.Enabled || service.server.ctx.Err() != nil {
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
	child, err := gateway.Launch(service.binary, os.Stderr)
	if err != nil {
		return err
	}
	config := gateway.Config{Port: service.settings.Port, PrivateKey: base64.RawURLEncoding.EncodeToString(service.key.Private),
		CoreURL: service.coreURL, ComputerName: service.name, DataDir: filepath.Join(service.server.dataHome, "mobile")}
	for _, command := range []gateway.Command{
		{Type: "start", Config: &config}, {Type: "devices", Devices: devices}, {Type: "hosts", Hosts: service.addressesLocked()},
		{Type: "bridge", Bridge: service.bridge},
	} {
		if err := child.Send(command); err != nil {
			child.Close()
			return err
		}
	}
	service.child = child
	service.state, service.failure = "starting", nil
	if service.bridge != nil {
		service.bridgeState, service.bridgeError = "connecting", nil
	}
	go service.watchChild(child)
	return nil
}

func (service *mobileService) watchChild(child *gateway.Child) {
	for event := range child.Events {
		service.mu.Lock()
		if service.child == child {
			switch event.Type {
			case "listening":
				service.state, service.failure, service.attempts = "running", nil, 0
				service.refreshRelayLocked()
			case "failed":
				message := event.Message
				if event.Reason == "port-in-use" {
					message = event.Reason
				}
				service.state, service.failure = "failed", &message
			case "paired":
				service.pairedLocked(event)
			case "bridge":
				if service.bridge != nil && service.bridge.Address == event.Address {
					service.bridgeState, service.bridgeError = event.State, nil
					if event.Message != "" {
						service.bridgeError = &event.Message
					}
				}
			case "relay":
				if service.relay != nil && event.RelayID == service.relayID {
					service.relayState, service.relayError, service.handshakeAt = event.State, nil, event.HandshakeAt
					if event.Message != "" {
						service.relayError = &event.Message
					}
				}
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
	service.relayState, service.relayError, service.handshakeAt = "off", nil, nil
	service.closePairingLocked("shutdown")
	if service.failure == nil || *service.failure != "port-in-use" {
		service.state = "starting"
		service.retryLocked()
	}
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
	if service.child != nil {
		service.child.Close()
		service.child = nil
	}
	service.state, service.failure, service.attempts = "off", nil, 0
	service.bridgeState, service.bridgeError = "off", nil
	service.relayState, service.relayError, service.handshakeAt = "off", nil, nil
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

func (service *mobileService) beginPairingLocked() (mobilePairing, error) {
	if service.state != "running" || service.child == nil {
		return mobilePairing{}, protocol.Reject("mobile-not-running", "turn on phone access first")
	}
	service.closePairingLocked("replaced")
	service.hosts = localMobileHosts()
	if name := gateway.TailscaleName(service.server.ctx); name != "" && !slices.Contains(service.hosts, name) {
		service.hosts = append(service.hosts, name)
	}
	hosts := service.addressesLocked()
	service.sendLocked(gateway.Command{Type: "hosts", Hosts: hosts})
	var random [32]byte
	_, _ = rand.Read(random[:])
	psk := base64.RawURLEncoding.EncodeToString(random[:])
	id := uuid.NewString()
	code, err := json.Marshal(map[string]any{"v": gateway.MobileVersion, "name": service.name,
		"key": base64.RawURLEncoding.EncodeToString(service.key.Public), "pairing": id, "psk": psk,
		"port": service.settings.Port, "hosts": hosts, "bridges": service.bridge.PhoneURLs()})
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

func (service *mobileService) findTailscaleHost() {
	if name := gateway.TailscaleName(service.server.ctx); name != "" {
		service.mu.Lock()
		defer service.mu.Unlock()
		if !slices.Contains(service.hosts, name) {
			service.hosts = append(service.hosts, name)
			service.sendLocked(gateway.Command{Type: "hosts", Hosts: service.addressesLocked()})
			_, _ = service.changedLocked()
		}
	}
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
	key, err := base64.RawURLEncoding.DecodeString(request.publicKey)
	if err != nil || len(key) != 32 {
		return fmt.Errorf("invalid phone key in pairing %s", id)
	}
	device := store.MobileDevice{ID: gateway.DeviceID(key), Name: request.Name, Platform: request.Platform,
		PublicKey: request.publicKey, Access: *access, PairedAt: time.Now().UnixMilli()}
	if err := service.server.db.SaveMobileDevice(service.server.ctx, device); err != nil {
		return err
	}
	devices, err := service.devicesLocked()
	if err != nil {
		return err
	}
	service.sendLocked(gateway.Command{Type: "devices", Devices: devices})
	service.sendLocked(gateway.Command{Type: "answer", PairingID: id, Answer: &gateway.PairingAnswer{DeviceID: device.ID, Access: *access}})
	pairing.timer.Stop()
	service.pairing = nil
	service.sendLocked(gateway.Command{Type: "pairing"})
	return nil
}

func (service *mobileService) addressesLocked() []string {
	added := service.settings.ExtraHosts
	if service.relay != nil && !slices.Contains(added, gateway.RelayAddress) {
		added = append([]string{gateway.RelayAddress}, added...)
	}
	addresses := make([]string, 0, 16)
	for _, host := range service.hosts {
		if len(addresses) >= 16-len(added) {
			break
		}
		if !slices.Contains(added, host) {
			addresses = append(addresses, host)
		}
	}
	return append(addresses, added...)
}

func localMobileHosts() []string {
	interfaces, _ := net.Interfaces()
	var ranked [3][]string
	for _, iface := range interfaces {
		if iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, _ := iface.Addrs()
		for _, address := range addresses {
			ip, err := netip.ParsePrefix(address.String())
			if err != nil || !ip.Addr().Is4() || ip.Addr().IsLinkLocalUnicast() || !gateway.IsPrivateAddress(ip.Addr()) {
				continue
			}
			host := ip.Addr().String()
			name := strings.ToLower(iface.Name)
			rank := 1
			if strings.HasPrefix(host, "100.") {
				rank = 2
			} else if strings.HasPrefix(name, "en") || strings.HasPrefix(name, "et") || strings.HasPrefix(name, "wl") || strings.HasPrefix(name, "wi") {
				rank = 0
			}
			ranked[rank] = append(ranked[rank], host)
		}
	}
	hosts := []string{}
	for _, group := range ranked {
		for _, host := range group {
			if !slices.Contains(hosts, host) {
				hosts = append(hosts, host)
			}
		}
	}
	return hosts
}

var mobileHostname = regexp.MustCompile(`(?i)^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

func mobileHostValid(host string) bool {
	if address, err := netip.ParseAddr(host); err == nil {
		return address.Zone() == ""
	}
	return len(host) <= 253 && mobileHostname.MatchString(host)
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
	service.online[id] += delta
	if service.online[id] <= 0 {
		delete(service.online, id)
	}
	if err := service.server.db.MarkMobileSeen(ctx, id, time.Now().UnixMilli()); err != nil && ctx.Err() == nil {
		log.Printf("record phone connection: %v", err)
	}
	_, _ = service.changedLocked()
}
