package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"helico/internal/gateway"
)

const mobileEvent = "helico:mobile:"

var deviceID = gateway.DeviceID

var (
	errLocked   = errors.New("app is locked")
	errInactive = errors.New("app is in the background")
	errStale    = errors.New("connection-closed")
)

type Bootstrap struct {
	Computers      []Computer `json:"computers"`
	Settings       Settings   `json:"settings"`
	Locked         bool       `json:"locked"`
	AndroidUpdates bool       `json:"androidUpdates"`
	PendingLink    string     `json:"pendingLink,omitempty"`
	Migration      string     `json:"migration,omitempty"`
}

type Connection struct {
	ConnectionID string   `json:"connectionId"`
	Computer     Computer `json:"computer"`
	Welcome      Welcome  `json:"welcome"`
}

type RPCReply struct {
	Result json.RawMessage `json:"result,omitempty"`
	Error  *RPCError       `json:"error,omitempty"`
}

type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type Image struct {
	Name     string `json:"name"`
	MIMEType string `json:"mimeType"`
	Data     string `json:"data"`
}

type RemoteService struct {
	mu                 sync.Mutex
	platform           devicePlatform
	emit               func(string, any)
	storage            encryptedStorage
	state              storedState
	initialized        bool
	locked             bool
	background         bool
	epoch              uint64
	connecting         string
	connectingComputer string
	submitPairCode     func(string) error
	cancel             context.CancelFunc
	active             *activeConnection
	pendingLink        string
	updater            androidUpdater
}

type activeConnection struct {
	id, key string
	link    *mobileLink
	ctx     context.Context
	stop    context.CancelFunc
	pending map[uint64]chan RPCReply
	next    uint64
}

func (service *RemoteService) Initialize() (Bootstrap, error) {
	service.mu.Lock()
	defer service.mu.Unlock()
	if err := service.initialize(); err != nil {
		return Bootstrap{}, err
	}
	computers := []Computer{}
	if !service.locked && !service.background {
		computers = slices.Collect(maps.Values(service.state.Computers))
		slices.SortFunc(computers, func(first, second Computer) int {
			if first.LastOnlineAt != second.LastOnlineAt {
				if first.LastOnlineAt > second.LastOnlineAt {
					return -1
				}
				return 1
			}
			return strings.Compare(first.Key, second.Key)
		})
	}
	_, androidUpdates := service.platform.(androidUpdatePlatform)
	bootstrap := Bootstrap{Computers: computers, Settings: service.state.Settings, Locked: service.locked,
		Migration: service.state.Migration, AndroidUpdates: androidUpdates}
	if !service.locked && !service.background {
		bootstrap.PendingLink = service.pendingLink
		service.pendingLink = ""
	}
	return bootstrap, nil
}

func (service *RemoteService) initialize() error {
	if service.initialized {
		return nil
	}
	storage, state, err := openStorage(service.platform)
	if err != nil {
		return errors.New("could not open protected mobile storage")
	}
	service.storage, service.state = storage, state
	service.locked, service.initialized = state.Settings.Lock, true
	return nil
}

func (service *RemoteService) available() error {
	if err := service.initialize(); err != nil {
		return err
	}
	if service.locked {
		return errLocked
	}
	if service.background {
		return errInactive
	}
	return nil
}

func (service *RemoteService) Connect(ctx context.Context, computerKey string) (Connection, error) {
	service.mu.Lock()
	if err := service.available(); err != nil {
		service.mu.Unlock()
		return Connection{}, err
	}
	computer, ok := service.state.Computers[computerKey]
	if !ok {
		service.mu.Unlock()
		return Connection{}, errors.New("unknown computer")
	}
	return service.connect(ctx, computer, nil)
}

func (service *RemoteService) Pair(ctx context.Context, link string) (Connection, error) {
	pairing, err := decodePairingLink(link)
	if err != nil {
		return Connection{}, err
	}
	service.mu.Lock()
	if err := service.available(); err != nil {
		service.mu.Unlock()
		return Connection{}, err
	}
	pairing.Computer.DeviceID = ""
	pairing.Computer.Access = ""
	pairing.Computer.PairedAt = time.Now().UnixMilli()
	return service.connect(ctx, pairing.Computer, &pairing)
}

func (service *RemoteService) connect(ctx context.Context, computer Computer, pairing *pairingCode) (Connection, error) {
	service.disconnect("replaced")
	urls := computer.urls()
	if len(urls) == 0 {
		service.mu.Unlock()
		return Connection{}, connectionError{"https-service-required"}
	}
	id := uuid.NewString()
	attempt, cancel := context.WithCancel(ctx)
	service.cancel, service.connecting, service.connectingComputer = cancel, id, computer.Key
	privateKey := service.state.PrivateKey
	service.mu.Unlock()
	defer cancel()
	defer func() {
		service.mu.Lock()
		defer service.mu.Unlock()
		if service.connecting == id {
			service.cancel, service.connecting, service.connectingComputer = nil, "", ""
			service.submitPairCode = nil
		}
	}()
	key, err := gateway.PrivateKey(privateKey)
	if err != nil {
		return Connection{}, errors.New("could not load mobile identity")
	}
	computerKey, err := decodeKey(computer.Key)
	if err != nil {
		return Connection{}, err
	}
	platform := service.platform.platformName()
	name := "Helico"
	switch platform {
	case "ios":
		name += " for iOS"
	case "android":
		name += " for Android"
	}
	link, welcome, err := dialMobile(attempt, urls, computerKey, key, gateway.Hello{Name: name, Platform: platform, App: "Helico"}, pairing, func(state string, attemptsLeft int, submit func(string) error) {
		service.mu.Lock()
		defer service.mu.Unlock()
		if service.connecting == id {
			service.submitPairCode = submit
			service.event("pairing", map[string]any{"state": state, "attemptsLeft": attemptsLeft, "computer": computer.Name})
		}
	})
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.connecting != id || attempt.Err() != nil {
		if link != nil {
			_ = link.socket.CloseNow()
		}
		return Connection{}, context.Canceled
	}
	if err != nil {
		if pairing == nil && errors.Is(err, connectionError{"revoked"}) {
			if forgetErr := service.forget(computer.Key); forgetErr != nil {
				return Connection{}, errors.Join(err, forgetErr)
			}
		}
		return Connection{}, err
	}
	computer.Name = welcome.Computer
	computer.Access, computer.DeviceID = welcome.Access, welcome.DeviceID
	computer.LastOnlineAt = time.Now().UnixMilli()
	if welcome.Bridges != nil {
		computer.Bridges = welcome.Bridges
	}
	normalizeComputer(&computer)
	state := service.state
	state.Computers = maps.Clone(state.Computers)
	state.Computers[computer.Key] = computer
	if err := service.storage.write("state", state); err != nil {
		_ = link.socket.CloseNow()
		return Connection{}, errors.New("could not save paired computer")
	}
	service.state = state
	activeCtx, stop := context.WithCancel(context.Background())
	active := &activeConnection{id: id, key: computer.Key, link: link, ctx: activeCtx, stop: stop, pending: make(map[uint64]chan RPCReply)}
	service.active = active
	go service.receive(active)
	go service.heartbeat(active)
	return Connection{ConnectionID: id, Computer: computer, Welcome: welcome}, nil
}

func (service *RemoteService) SubmitPairingCode(code string) error {
	if !pairingDigits.MatchString(code) {
		return errors.New("pairing code must be six digits")
	}
	service.mu.Lock()
	if err := service.available(); err != nil {
		service.mu.Unlock()
		return err
	}
	submit := service.submitPairCode
	service.submitPairCode = nil
	service.mu.Unlock()
	if submit == nil {
		return errors.New("pairing code is no longer requested")
	}
	return submit(code)
}

func (service *RemoteService) Request(ctx context.Context, connectionID, method string, params json.RawMessage) (RPCReply, error) {
	if len(method) == 0 || len(method) > 150 || len(params) > frameLimit-1024 {
		return RPCReply{}, errors.New("invalid mobile RPC request")
	}
	if len(params) == 0 || bytes.Equal(params, []byte("null")) {
		params = json.RawMessage(`{}`)
	}
	service.mu.Lock()
	if err := service.available(); err != nil {
		service.mu.Unlock()
		return RPCReply{}, err
	}
	active := service.active
	if active == nil || active.id != connectionID {
		service.mu.Unlock()
		return RPCReply{}, errStale
	}
	if len(active.pending) >= 128 {
		service.mu.Unlock()
		return RPCReply{}, errors.New("too many pending mobile requests")
	}
	active.next++
	id := active.next
	result := make(chan RPCReply, 1)
	active.pending[id] = result
	service.mu.Unlock()
	defer func() {
		service.mu.Lock()
		delete(active.pending, id)
		service.mu.Unlock()
	}()
	frame, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil || len(frame) > frameLimit {
		return RPCReply{}, errors.New("invalid mobile RPC parameters")
	}
	writeCtx, done := context.WithTimeout(active.ctx, 30*time.Second)
	defer done()
	if err := ctx.Err(); err != nil {
		return RPCReply{}, err
	}
	if err := active.link.write(writeCtx, frame); err != nil {
		service.end(active, "lost")
		return RPCReply{}, errStale
	}
	wait, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	select {
	case reply := <-result:
		service.mu.Lock()
		defer service.mu.Unlock()
		if service.active != active || service.locked || service.background {
			return RPCReply{}, errStale
		}
		return reply, nil
	case <-active.ctx.Done():
		return RPCReply{}, errStale
	case <-wait.Done():
		return RPCReply{}, wait.Err()
	}
}

func (service *RemoteService) receive(active *activeConnection) {
	reason := "lost"
	defer func() { service.end(active, reason) }()
	for {
		data, err := active.link.read(active.ctx)
		if err != nil {
			return
		}
		var frame struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      uint64          `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
			Mobile  *controlFrame   `json:"mobile"`
			RPCReply
		}
		if err := json.Unmarshal(data, &frame); err != nil {
			reason = "protocol"
			return
		}
		if frame.Mobile != nil {
			if frame.Mobile.Type != "closing" {
				reason = "protocol"
			} else {
				reason = closingReason(frame.Mobile.Reason)
			}
			return
		}
		if frame.JSONRPC != "2.0" || (frame.ID == 0 && frame.Method == "") || (frame.ID != 0 && (frame.Error == nil) == (frame.Result == nil)) {
			reason = "protocol"
			return
		}
		service.mu.Lock()
		if service.active != active {
			service.mu.Unlock()
			return
		}
		if frame.ID == 0 {
			service.event("notification", map[string]any{"connectionId": active.id, "computerKey": active.key, "method": frame.Method, "params": frame.Params})
		} else if awaiting, ok := active.pending[frame.ID]; ok {
			delete(active.pending, frame.ID)
			awaiting <- frame.RPCReply
		}
		service.mu.Unlock()
	}
}

func (service *RemoteService) heartbeat(active *activeConnection) {
	tick := time.NewTicker(20 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-active.ctx.Done():
			return
		case <-tick.C:
			ctx, cancel := context.WithTimeout(active.ctx, 8*time.Second)
			err := active.link.socket.Ping(ctx)
			cancel()
			if err != nil {
				service.end(active, "lost")
				return
			}
		}
	}
}

func (service *RemoteService) end(active *activeConnection, reason string) {
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.active != active {
		return
	}
	if reason == "revoked" {
		_ = service.forget(active.key)
	}
	service.closeActive(reason)
}

func (service *RemoteService) Disconnect(connectionID string) {
	service.mu.Lock()
	defer service.mu.Unlock()
	if connectionID == "" {
		service.disconnect("disconnected")
	} else if service.active != nil && service.active.id == connectionID {
		service.closeActive("disconnected")
	}
}

func (service *RemoteService) disconnect(reason string) {
	if service.cancel != nil {
		service.cancel()
		service.cancel, service.connecting, service.connectingComputer = nil, "", ""
		service.submitPairCode = nil
	}
	service.closeActive(reason)
}

func (service *RemoteService) closeActive(reason string) {
	if active := service.active; active != nil {
		service.active = nil
		active.stop()
		_ = active.link.socket.CloseNow()
		service.event("disconnected", map[string]string{"connectionId": active.id, "computerKey": active.key, "reason": reason})
	}
}

func (service *RemoteService) event(name string, data any) {
	if service.emit != nil {
		service.emit(mobileEvent+name, data)
	}
}

func (service *RemoteService) Forget(computerKey string) error {
	service.mu.Lock()
	defer service.mu.Unlock()
	if err := service.available(); err != nil {
		return err
	}
	if _, err := decodeKey(computerKey); err != nil {
		return err
	}
	if service.connectingComputer == computerKey {
		service.cancel()
		service.cancel, service.connecting, service.connectingComputer = nil, "", ""
		service.submitPairCode = nil
	}
	if service.active != nil && service.active.key == computerKey {
		service.closeActive("forgotten")
	}
	return service.forget(computerKey)
}

func (service *RemoteService) forget(computerKey string) error {
	state := service.state
	state.Computers = maps.Clone(state.Computers)
	delete(state.Computers, computerKey)
	removeErr := errors.Join(service.storage.remove("cache-"+computerKey), service.platform.removeLegacyCache(computerKey))
	storeErr := service.storage.write("state", state)
	service.state = state
	return errors.Join(removeErr, storeErr)
}

func (service *RemoteService) ReadCache(computerKey string) (json.RawMessage, error) {
	service.mu.Lock()
	defer service.mu.Unlock()
	if err := service.available(); err != nil {
		return nil, err
	}
	if _, ok := service.state.Computers[computerKey]; !ok {
		return nil, nil
	}
	cacheName := "cache-" + computerKey
	var cache json.RawMessage
	if err := service.storage.read(cacheName, cacheLimit, &cache); !errors.Is(err, os.ErrNotExist) {
		return cache, err
	}
	legacy, err := service.platform.legacyCache(computerKey)
	if err != nil || legacy == nil {
		return nil, err
	}
	if err := service.storage.write(cacheName, legacy); err != nil {
		return nil, err
	}
	if err := service.platform.removeLegacyCache(computerKey); err != nil {
		return nil, err
	}
	return legacy, nil
}

func (service *RemoteService) WriteCache(computerKey string, data json.RawMessage) error {
	service.mu.Lock()
	defer service.mu.Unlock()
	if err := service.available(); err != nil {
		return err
	}
	if _, ok := service.state.Computers[computerKey]; !ok {
		return errors.New("unknown computer")
	}
	if len(data) > cacheLimit || !json.Valid(data) {
		return errors.New("invalid mobile cache")
	}
	if err := service.storage.write("cache-"+computerKey, data); err != nil {
		return err
	}
	return service.platform.removeLegacyCache(computerKey)
}

func (service *RemoteService) SetLock(ctx context.Context, enabled bool) (Settings, error) {
	service.mu.Lock()
	if err := service.available(); err != nil {
		service.mu.Unlock()
		return Settings{}, err
	}
	epoch := service.epoch
	service.mu.Unlock()
	allowed, err := service.platform.authenticate(ctx)
	if err != nil || !allowed {
		return Settings{}, errors.New("native authentication was not completed")
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.epoch != epoch || service.background || service.locked {
		return Settings{}, errInactive
	}
	state := service.state
	state.Settings.Lock = enabled
	if err := service.storage.write("state", state); err != nil {
		return Settings{}, err
	}
	service.state = state
	return service.state.Settings, nil
}

func (service *RemoteService) Unlock(ctx context.Context) (bool, error) {
	service.mu.Lock()
	if err := service.initialize(); err != nil {
		service.mu.Unlock()
		return false, err
	}
	if service.background {
		service.mu.Unlock()
		return false, errInactive
	}
	if !service.locked {
		service.mu.Unlock()
		return true, nil
	}
	epoch := service.epoch
	service.mu.Unlock()
	authorized, err := service.platform.authenticate(ctx)
	if err != nil || !authorized {
		return false, err
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.epoch != epoch || service.background || ctx.Err() != nil {
		return false, nil
	}
	service.locked = false
	return true, nil
}

func (service *RemoteService) lifecycle(background bool) {
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.background == background {
		return
	}
	service.background = background
	state := "foreground"
	if background {
		state = "background"
		service.epoch++
		service.locked = service.state.Settings.Lock
		service.disconnect("background")
	}
	service.event("lifecycle", map[string]any{"state": state, "locked": service.locked})
}

func (service *RemoteService) acceptLink(link string) {
	if _, err := decodePairingLink(link); err != nil {
		return
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	service.pendingLink = link
	service.event("link", struct{}{})
}

func (service *RemoteService) TakePendingLink() string {
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.available() != nil {
		return ""
	}
	link := service.pendingLink
	service.pendingLink = ""
	return link
}

func (service *RemoteService) ScanPairingLink(ctx context.Context) (string, error) {
	if err := service.requireAvailable(); err != nil {
		return "", err
	}
	link, err := service.platform.scan(ctx)
	if err != nil || link == "" {
		return "", err
	}
	if _, err := decodePairingLink(link); err != nil {
		return "", err
	}
	return link, service.requireAvailable()
}

func (service *RemoteService) requireAvailable() error {
	service.mu.Lock()
	defer service.mu.Unlock()
	return service.available()
}

func (service *RemoteService) PickImage(ctx context.Context) (*Image, error) {
	return service.acquireImage(ctx, false)
}

func (service *RemoteService) TakePhoto(ctx context.Context) (*Image, error) {
	return service.acquireImage(ctx, true)
}

func (service *RemoteService) acquireImage(ctx context.Context, camera bool) (*Image, error) {
	if err := service.requireAvailable(); err != nil {
		return nil, err
	}
	image, err := service.platform.image(ctx, camera)
	if err != nil || image == nil {
		return nil, err
	}
	if err := service.requireAvailable(); err != nil {
		return nil, err
	}
	if err := image.validate(); err != nil {
		return nil, err
	}
	return image, nil
}

func (service *RemoteService) SaveImage(ctx context.Context, name, mimeType, data string) error {
	if err := service.requireAvailable(); err != nil {
		return err
	}
	image := Image{Name: name, MIMEType: mimeType, Data: data}
	if err := image.validate(); err != nil {
		return err
	}
	return service.platform.saveImage(ctx, image)
}

func (image Image) validate() error {
	if image.Name == "" || len(image.Name) > 250 || strings.ContainsAny(image.Name, "/\\\x00\r\n") || image.Name == "." || image.Name == ".." {
		return errors.New("invalid image filename")
	}
	if len(image.Data) == 0 || len(image.Data) > base64.StdEncoding.EncodedLen(cacheLimit) {
		return errors.New("image exceeds the size limit")
	}
	data, err := base64.StdEncoding.Strict().DecodeString(image.Data)
	if err != nil || len(data) > cacheLimit {
		return errors.New("invalid image data")
	}
	var valid bool
	switch image.MIMEType {
	case "image/jpeg":
		valid = bytes.HasPrefix(data, []byte{0xff, 0xd8, 0xff})
	case "image/png":
		valid = bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n"))
	case "image/gif":
		valid = bytes.HasPrefix(data, []byte("GIF87a")) || bytes.HasPrefix(data, []byte("GIF89a"))
	case "image/webp":
		valid = len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP"))
	}
	if !valid {
		return fmt.Errorf("unsupported image type: %s", image.MIMEType)
	}
	return nil
}
