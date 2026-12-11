//go:build (android || ios) && cgo

package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/google/uuid"
)

type mobilePlatform struct{}

type nativeReply struct {
	Value json.RawMessage `json:"value"`
	Error string          `json:"error"`
}

var mobileEvents struct {
	sync.Mutex
	pending map[string]chan nativeReply
}

var nativeEvents = make(chan struct{ name, data string }, 32)

func nativeResult(id, payload string) {
	var reply nativeReply
	if json.Unmarshal([]byte(payload), &reply) != nil {
		reply.Error = "invalid native response"
	}
	mobileEvents.Lock()
	if result := mobileEvents.pending[id]; result != nil {
		delete(mobileEvents.pending, id)
		result <- reply
	}
	mobileEvents.Unlock()
}

func nativeEvent(name, data string) {
	nativeEvents <- struct{ name, data string }{name, data}
}

func receiveNativeEvents(service *RemoteService) {
	for event := range nativeEvents {
		switch event.name {
		case "foreground":
			service.lifecycle(false)
		case "background":
			service.lifecycle(true)
		case "link":
			service.acceptLink(event.data)
		case "back":
			service.event("back", struct{}{})
		}
	}
}

func requestNative(ctx context.Context, command string, payload any, output any) error {
	input, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	id := uuid.NewString()
	result := make(chan nativeReply, 1)
	mobileEvents.Lock()
	if mobileEvents.pending == nil {
		mobileEvents.pending = make(map[string]chan nativeReply)
	}
	mobileEvents.pending[id] = result
	mobileEvents.Unlock()
	defer func() {
		mobileEvents.Lock()
		delete(mobileEvents.pending, id)
		mobileEvents.Unlock()
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	if !callPlatform(id, command, string(input)) {
		return errors.New("native operation is unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	select {
	case reply := <-result:
		if reply.Error != "" {
			return errors.New(reply.Error)
		}
		if output != nil {
			return json.Unmarshal(reply.Value, output)
		}
		return nil
	case <-ctx.Done():
		callPlatform(id, "cancel", "null")
		return ctx.Err()
	}
}

type secureVault interface {
	SecureGet(string) (string, bool, error)
	SecureSet(string, string) error
}

func (mobilePlatform) platformName() string { return runtime.GOOS }

func (mobilePlatform) storage() (string, []byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var root string
	if err := requestNative(ctx, "storage", nil, &root); err != nil || root == "" {
		return "", nil, errors.New("protected storage path is unavailable")
	}
	const keyName = "dev.helico.mobile.storage.v1"
	secure := platformVault()
	encoded, exists, err := secure.SecureGet(keyName)
	if err != nil {
		return "", nil, err
	}
	if !exists {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return "", nil, err
		}
		defer clear(key)
		encoded = base64.RawURLEncoding.EncodeToString(key)
		if err := secure.SecureSet(keyName, encoded); err != nil {
			return "", nil, err
		}
		stored, found, err := secure.SecureGet(keyName)
		if err != nil || !found || stored != encoded {
			return "", nil, errors.New("could not save protected storage key")
		}
	}
	key, err := decodeKey(encoded)
	return root, key, err
}

func (mobilePlatform) legacy() (legacyStore, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var legacy legacyStore
	err := requestNative(ctx, "legacy", nil, &legacy)
	return legacy, err
}

func legacyPath(key string) string {
	if _, err := decodeKey(key); err != nil {
		return ""
	}
	root := platformDocuments()
	if !filepath.IsAbs(root) {
		return ""
	}
	return filepath.Join(root, "cache-"+key+".json")
}

func (mobilePlatform) legacyCache(key string) (json.RawMessage, error) {
	path := legacyPath(key)
	if path == "" {
		return nil, nil
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, cacheLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > cacheLimit || !json.Valid(data) {
		return nil, errors.New("legacy cache is invalid")
	}
	var old struct {
		Conversations []json.RawMessage `json:"conversations"`
		Chats         map[string]struct {
			Items []json.RawMessage `json:"items"`
		} `json:"chats"`
	}
	if err := json.Unmarshal(data, &old); err != nil {
		return nil, err
	}
	return data, nil
}

func (mobilePlatform) removeLegacyCache(key string) error {
	path := legacyPath(key)
	if path == "" {
		return nil
	}
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (mobilePlatform) authenticate(ctx context.Context) (bool, error) {
	var confirmed bool
	err := requestNative(ctx, "authenticate", nil, &confirmed)
	return confirmed, err
}

func (mobilePlatform) scan(ctx context.Context) (string, error) {
	var link string
	err := requestNative(ctx, "scan", nil, &link)
	return link, err
}

func (mobilePlatform) image(ctx context.Context, camera bool) (*Image, error) {
	var image *Image
	command := "pick"
	if camera {
		command = "photo"
	}
	err := requestNative(ctx, command, nil, &image)
	return image, err
}

func (mobilePlatform) saveImage(ctx context.Context, image Image) error {
	return requestNative(ctx, "save", image, nil)
}
