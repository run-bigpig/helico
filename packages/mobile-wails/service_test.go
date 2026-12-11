package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/flynn/noise"

	"helico/internal/gateway"
)

type testPlatform struct {
	root        string
	key         []byte
	old         legacyStore
	legacyChats map[string]json.RawMessage
	auth        bool
}

func (platform *testPlatform) platformName() string { return "android" }
func (platform *testPlatform) storage() (string, []byte, error) {
	return platform.root, bytes.Clone(platform.key), nil
}
func (platform *testPlatform) legacy() (legacyStore, error) { return platform.old, nil }
func (platform *testPlatform) legacyCache(key string) (json.RawMessage, error) {
	return platform.legacyChats[key], nil
}
func (platform *testPlatform) removeLegacyCache(key string) error {
	delete(platform.legacyChats, key)
	return nil
}
func (platform *testPlatform) authenticate(context.Context) (bool, error)  { return platform.auth, nil }
func (platform *testPlatform) scan(context.Context) (string, error)        { return "", nil }
func (platform *testPlatform) image(context.Context, bool) (*Image, error) { return nil, nil }
func (platform *testPlatform) saveImage(context.Context, Image) error      { return nil }

func newTestPlatform(t *testing.T) *testPlatform {
	t.Helper()
	return &testPlatform{root: t.TempDir(), key: bytes.Repeat([]byte{0x52}, 32)}
}

type localNetwork map[string]*localListener

type localListener struct {
	addr     *net.TCPAddr
	accepted chan net.Conn
	closed   chan struct{}
	stop     sync.Once
}

type localConn struct {
	net.Conn
	address *net.TCPAddr
}

func (conn localConn) RemoteAddr() net.Addr    { return conn.address }
func (listener *localListener) Addr() net.Addr { return listener.addr }
func (listener *localListener) Close() error {
	listener.stop.Do(func() { close(listener.closed) })
	return nil
}
func (listener *localListener) Accept() (net.Conn, error) {
	select {
	case <-listener.closed:
		return nil, net.ErrClosed
	case conn := <-listener.accepted:
		return conn, nil
	}
}

func newLocalNetwork(t *testing.T, ports ...int) localNetwork {
	t.Helper()
	network := make(localNetwork, len(ports))
	for _, port := range ports {
		address := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}
		network[address.String()] = &localListener{addr: address, accepted: make(chan net.Conn), closed: make(chan struct{})}
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, address string) (net.Conn, error) {
		listener, exists := network[address]
		if !exists {
			return nil, errors.New("no test server at that address")
		}
		client, server := net.Pipe()
		select {
		case listener.accepted <- localConn{Conn: server, address: listener.addr}:
			return client, nil
		case <-ctx.Done():
			client.Close()
			server.Close()
			return nil, ctx.Err()
		case <-listener.closed:
			client.Close()
			server.Close()
			return nil, net.ErrClosed
		}
	}}
	previous := http.DefaultTransport
	http.DefaultTransport = transport
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		http.DefaultTransport = previous
	})
	return network
}

func (network localNetwork) serve(t *testing.T, port int, handler http.Handler, encrypted bool) *httptest.Server {
	t.Helper()
	listener := network[net.JoinHostPort("127.0.0.1", strconv.Itoa(port))]
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: handler}}
	if encrypted {
		server.StartTLS()
		certificates := x509.NewCertPool()
		certificates.AddCert(server.Certificate())
		http.DefaultTransport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: certificates}
	} else {
		server.Start()
	}
	t.Cleanup(server.Close)
	return server
}

func startTestRelay(t *testing.T, network localNetwork, port int, gate *gateway.Gateway) *gateway.RemoteConfig {
	t.Helper()
	enrollment := strings.Repeat("E", 32)
	bridge, err := gateway.NewBridge(t.Context(), t.TempDir(), gateway.BridgeSecurity{EnrollmentToken: enrollment})
	if err != nil {
		t.Fatal(err)
	}
	public := network.serve(t, port, bridge, true)
	config := &gateway.RemoteConfig{URL: public.URL, ID: strings.Repeat("A", 22), Secret: strings.Repeat("S", 32), EnrollmentToken: enrollment}
	gate.Apply(gateway.Command{Type: "feishu", Remote: config})
	return config
}

func TestMobilePairsRequestsAndReopensAgainstGateway(t *testing.T) {
	ctx, stop := context.WithTimeout(context.Background(), 12*time.Second)
	defer stop()
	network := newLocalNetwork(t, 60100, 60101)
	core := network.serve(t, 60100, http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		socket, err := websocket.Accept(response, request, nil)
		if err != nil {
			return
		}
		defer socket.CloseNow()
		socket.SetReadLimit(frameLimit)
		var frame struct {
			ID     uint64          `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		for wsjson.Read(ctx, socket, &frame) == nil {
			switch frame.Method {
			case "system.hello":
				if !bytes.Contains(frame.Params, []byte(`"kind":"mobile"`)) {
					t.Errorf("expected mobile welcome request, got %s", frame.Params)
				}
				_ = wsjson.Write(ctx, socket, map[string]any{"jsonrpc": "2.0", "id": frame.ID, "result": map[string]any{"serverVersion": "test", "features": []string{"conversations"}}})
			case "conversations.list":
				_ = wsjson.Write(ctx, socket, map[string]any{"jsonrpc": "2.0", "method": "conversations.chatItems", "params": frame.Params})
				_ = wsjson.Write(ctx, socket, map[string]any{"jsonrpc": "2.0", "id": frame.ID, "result": frame.Params})
			default:
				_ = wsjson.Write(ctx, socket, map[string]any{"jsonrpc": "2.0", "id": frame.ID, "error": map[string]any{"code": -32000, "message": "view only", "data": map[string]string{"reason": "mobile-view-only"}}})
			}
		}
	}), false)
	desktop, err := noise.DH25519.GenerateKeypair(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pairings := make(chan gateway.Event, 1)
	verified := make(chan gateway.Event, 1)
	controlConnected := make(chan struct{}, 1)
	gate, err := gateway.New(ctx, gateway.Config{CoreURL: "ws" + strings.TrimPrefix(core.URL, "http"),
		ComputerName: "Desktop", PrivateKey: base64.RawURLEncoding.EncodeToString(desktop.Private)}, func(event gateway.Event) error {
		if event.Type == "paired" {
			pairings <- event
		} else if event.Type == "pairingVerified" {
			verified <- event
		} else if event.Type == "feishu" && event.State == "connected" {
			select {
			case controlConnected <- struct{}{}:
			default:
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	config := startTestRelay(t, network, 60101, gate)
	select {
	case <-controlConnected:
	case <-ctx.Done():
		t.Fatal("computer did not enroll with the unified service")
	}
	computer := Computer{Key: base64.RawURLEncoding.EncodeToString(desktop.Public), Name: "Desktop", Bridges: config.PhoneURLs()}
	secret := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{0x37}, 32))
	gate.Apply(gateway.Command{Type: "pairing", Pairing: &gateway.Pairing{ID: "test-pair", PSK: secret, ExpiresAt: time.Now().Add(time.Minute).UnixMilli()}})
	public := computer.Key
	data, _ := json.Marshal(pairingCode{Computer: computer, Version: 1, ID: "test-pair", PSK: secret})
	qr := pairPrefix + base64.RawURLEncoding.EncodeToString(data)
	prompts := make(chan map[string]any, 3)
	notifications := make(chan map[string]any, 4)
	closed := make(chan map[string]string, 4)
	platform := newTestPlatform(t)
	service := &RemoteService{platform: platform, emit: func(name string, data any) {
		switch name {
		case mobileEvent + "pairing":
			prompts <- data.(map[string]any)
		case mobileEvent + "notification":
			notifications <- data.(map[string]any)
		case mobileEvent + "disconnected":
			closed <- data.(map[string]string)
		}
	}}
	defer service.Disconnect("")
	device := make(chan gateway.Device, 1)
	go func() {
		var paired gateway.Event
		select {
		case paired = <-pairings:
		case <-ctx.Done():
			return
		}
		nextPrompt := func(state string, attemptsLeft int) bool {
			select {
			case prompt := <-prompts:
				if prompt["state"] != state || prompt["attemptsLeft"] != attemptsLeft || prompt["code"] != nil {
					t.Errorf("unexpected pairing prompt: %+v", prompt)
					return false
				}
				return true
			case <-ctx.Done():
				t.Error("pairing prompt timed out")
				return false
			}
		}
		if !nextPrompt("enter-code", 3) || len(paired.Code) != 6 {
			return
		}
		wrong := "000000"
		if wrong == paired.Code {
			wrong = "000001"
		}
		if err := service.SubmitPairingCode(wrong); err != nil {
			t.Error(err)
			return
		}
		if !nextPrompt("incorrect-code", 2) {
			return
		}
		if err := service.SubmitPairingCode(paired.Code); err != nil {
			t.Error(err)
			return
		}
		if !nextPrompt("verified", 0) {
			return
		}
		select {
		case event := <-verified:
			if event.PairingID != paired.PairingID {
				t.Error("verified a different pairing")
				return
			}
		case <-ctx.Done():
			t.Error("gateway did not verify the code")
			return
		}
		phonePublic, _ := decodeKey(paired.PublicKey)
		saved := gateway.Device{ID: gateway.DeviceID(phonePublic), PublicKey: paired.PublicKey, Access: "view"}
		gate.Apply(gateway.Command{Type: "devices", Devices: []gateway.Device{saved}})
		gate.Apply(gateway.Command{Type: "answer", PairingID: paired.PairingID, Answer: &gateway.PairingAnswer{DeviceID: saved.ID, Access: saved.Access}})
		device <- saved
	}()

	service.acceptLink(qr)
	first, err := service.Initialize()
	if err != nil || first.PendingLink != qr || service.TakePendingLink() != "" {
		t.Fatalf("cold link did not become available once: %v", err)
	}
	connection, err := service.Pair(ctx, qr)
	if err != nil {
		t.Fatal(err)
	}
	phone := <-device
	if connection.Computer.Key != public || connection.Welcome.Access != "view" || connection.Welcome.DeviceID != phone.ID {
		t.Fatalf("unexpected authenticated welcome: %+v", connection.Welcome)
	}
	params, _ := json.Marshal(map[string]string{"large": strings.Repeat("袖蝶", chunkSize)})
	reply, err := service.Request(ctx, connection.ConnectionID, "conversations.list", params)
	if err != nil || !bytes.Equal(reply.Result, params) {
		t.Fatalf("chunked RPC failed: %v", err)
	}
	select {
	case event := <-notifications:
		if event["connectionId"] != connection.ConnectionID || event["computerKey"] != public || event["method"] != "conversations.chatItems" {
			t.Fatalf("unexpected notification: %+v", event)
		}
	case <-ctx.Done():
		t.Fatal("no notification")
	}
	reply, err = service.Request(ctx, connection.ConnectionID, "tasks.create", nil)
	if err != nil || reply.Error == nil || !bytes.Contains(reply.Error.Data, []byte(`"mobile-view-only"`)) {
		t.Fatalf("Core rejection was not preserved: %+v, %v", reply, err)
	}
	private := json.RawMessage(`{"sample":"must never appear in the cache file as plaintext"}`)
	if err := service.WriteCache(public, private); err != nil {
		t.Fatal(err)
	}
	cacheFile, err := os.ReadFile(filepath.Join(platform.root, "cache-"+public+".json"))
	if err != nil || bytes.Contains(cacheFile, private[12:35]) {
		t.Fatalf("expected encrypted cache: %v", err)
	}
	service.Disconnect(connection.ConnectionID)
	restarted := &RemoteService{platform: platform, emit: service.emit}
	defer restarted.Disconnect("")
	snapshot, err := restarted.Initialize()
	if err != nil || len(snapshot.Computers) != 1 || snapshot.Computers[0].Key != public {
		t.Fatalf("authorization not restored after restart: %+v, %v", snapshot, err)
	}
	newConnection, err := restarted.Connect(ctx, public)
	if err != nil || newConnection.Computer.DeviceID != phone.ID {
		t.Fatalf("could not reconnect with stored device identity: %v", err)
	}
	if _, err := restarted.Request(ctx, connection.ConnectionID, "conversations.list", nil); !errors.Is(err, errStale) {
		t.Fatalf("stale connection id was accepted: %v", err)
	}
	if cache, err := restarted.ReadCache(public); err != nil || !bytes.Equal(cache, private) {
		t.Fatalf("cache did not survive restart: %v", err)
	}
	<-closed
	gate.Apply(gateway.Command{Type: "devices"})
	select {
	case event := <-closed:
		if event["reason"] != "revoked" || event["connectionId"] != newConnection.ConnectionID {
			t.Fatalf("revocation not reported: %v", event)
		}
	case <-ctx.Done():
		t.Fatal("revocation was not received")
	}
	if cache, err := restarted.ReadCache(public); err != nil || cache != nil {
		t.Fatalf("revoked desktop cache is still visible: %v", err)
	}
}

func TestAppLockProtectsMigratedCacheAndRequiresNativeAuthentication(t *testing.T) {
	platform := newTestPlatform(t)
	device, _ := noise.DH25519.GenerateKeypair(rand.Reader)
	computer, _ := noise.DH25519.GenerateKeypair(rand.Reader)
	computerKey := base64.RawURLEncoding.EncodeToString(computer.Public)
	computers, _ := json.Marshal([]map[string]any{{
		"key": computerKey, "name": "Migrated PC", "port": 7820, "hosts": []string{"192.168.1.2"},
		"access": "operate", "deviceId": gateway.DeviceID(device.Public),
	}})
	platform.old = legacyStore{PhoneKey: base64.RawURLEncoding.EncodeToString(device.Private), Computers: string(computers), Settings: `{"lock":true}`}
	platform.legacyChats = map[string]json.RawMessage{computerKey: json.RawMessage(`{"conversations":[],"chats":{}}`)}
	service := &RemoteService{platform: platform}
	ctx := context.Background()
	state, err := service.Initialize()
	if err != nil || !state.Locked || state.Migration != "imported" || len(state.Computers) != 0 {
		t.Fatalf("unexpected locked bootstrap: %+v, %v", state, err)
	}
	if _, err := service.ReadCache(computerKey); !errors.Is(err, errLocked) {
		t.Fatalf("locked cache exposed: %v", err)
	}
	if confirmed, err := service.Unlock(ctx); confirmed || err != nil {
		t.Fatalf("bad authentication unexpectedly succeeded: %v", err)
	}
	platform.auth = true
	if confirmed, err := service.Unlock(ctx); !confirmed || err != nil {
		t.Fatalf("unlock failed: %v", err)
	}
	state, err = service.Initialize()
	if err != nil || state.Locked || len(state.Computers) != 1 {
		t.Fatalf("unexpected unlocked bootstrap: %+v, %v", state, err)
	}
	if _, err := service.Connect(ctx, computerKey); !errors.Is(err, connectionError{"https-service-required"}) {
		t.Fatalf("old direct pairing must request HTTPS pairing: %v", err)
	}
	if cache, err := service.ReadCache(computerKey); err != nil || len(cache) == 0 || platform.legacyChats[computerKey] != nil {
		t.Fatalf("legacy cache was not migrated: %v", err)
	}
	service.lifecycle(true)
	service.lifecycle(false)
	if _, err := service.ReadCache(computerKey); !errors.Is(err, errLocked) {
		t.Fatalf("foreground restore did not require reauthentication: %v", err)
	}
	if confirmed, _ := service.Unlock(ctx); !confirmed {
		t.Fatal("second unlock failed")
	}
	if err := service.Forget(computerKey); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(platform.root, "cache-"+computerKey+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("forgotten cache remains: %v", err)
	}
}

func TestPairingPinMismatchNeverShowsConfirmation(t *testing.T) {
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	desktop, _ := noise.DH25519.GenerateKeypair(rand.Reader)
	incorrect, _ := noise.DH25519.GenerateKeypair(rand.Reader)
	connected := make(chan struct{}, 1)
	gate, err := gateway.New(ctx, gateway.Config{PrivateKey: base64.RawURLEncoding.EncodeToString(desktop.Private)}, func(event gateway.Event) error {
		if event.Type == "paired" {
			t.Error("mobile disclosed its pairing identity to the wrong computer")
		}
		if event.Type == "feishu" && event.State == "connected" {
			select {
			case connected <- struct{}{}:
			default:
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	config := startTestRelay(t, newLocalNetwork(t, 60102), 60102, gate)
	select {
	case <-connected:
	case <-ctx.Done():
		t.Fatal("computer did not enroll with the unified service")
	}
	secret := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{0x33}, 32))
	gate.Apply(gateway.Command{Type: "pairing", Pairing: &gateway.Pairing{ID: "pin", PSK: secret, ExpiresAt: time.Now().Add(time.Minute).UnixMilli()}})
	data, _ := json.Marshal(pairingCode{Computer: Computer{Bridges: config.PhoneURLs(), Key: base64.RawURLEncoding.EncodeToString(incorrect.Public)}, Version: 1, ID: "pin", PSK: secret})
	service := &RemoteService{platform: newTestPlatform(t), emit: func(name string, _ any) {
		if name == mobileEvent+"pairing" {
			t.Error("wrong computer produced a pairing code")
		}
	}}
	if _, err := service.Pair(ctx, pairPrefix+base64.RawURLEncoding.EncodeToString(data)); !errors.Is(err, connectionError{"identity mismatch"}) {
		t.Fatalf("wrong desktop key was not rejected: %v", err)
	}
}
