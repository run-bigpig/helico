package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"helico/internal/privatejson"
)

const cacheLimit = 4 * 1024 * 1024

type Settings struct {
	Lock bool `json:"lock"`
}

type storedState struct {
	PrivateKey string              `json:"privateKey"`
	Computers  map[string]Computer `json:"computers"`
	Settings   Settings            `json:"settings"`
	Migration  string              `json:"migration,omitempty"`
}

type legacyStore struct {
	PhoneKey  string `json:"phoneKey"`
	Computers string `json:"computers"`
	Settings  string `json:"settings"`
	Failed    bool   `json:"failed"`
}

type devicePlatform interface {
	platformName() string
	storage() (string, []byte, error)
	legacy() (legacyStore, error)
	legacyCache(string) (json.RawMessage, error)
	removeLegacyCache(string) error
	authenticate(context.Context) (bool, error)
	scan(context.Context) (string, error)
	image(context.Context, bool) (*Image, error)
	saveImage(context.Context, Image) error
}

type encryptedStorage struct {
	root  string
	vault cipher.AEAD
}

func openStorage(platform devicePlatform) (encryptedStorage, storedState, error) {
	var storage encryptedStorage
	var state storedState
	root, key, err := platform.storage()
	if err != nil {
		return storage, state, err
	}
	defer clear(key)
	if !filepath.IsAbs(root) || len(key) != 32 {
		return storage, state, errors.New("invalid protected mobile storage")
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return storage, state, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return storage, state, err
	}
	storage.root = root
	storage.vault, err = cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return storage, state, err
	}
	if err := storage.read("state", cacheLimit, &state); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return storage, state, err
		}
		if _, err := decodeKey(state.PrivateKey); err != nil || state.Computers == nil {
			return storage, state, errors.New("invalid saved mobile state")
		}
		return storage, state, nil
	}
	legacy, err := platform.legacy()
	if err != nil {
		return storage, state, err
	}
	state.Computers = make(map[string]Computer)
	if legacy.Settings != "" && json.Unmarshal([]byte(legacy.Settings), &state.Settings) != nil {
		state.Settings.Lock = true
		legacy.Failed = true
	}
	if legacy.PhoneKey != "" || legacy.Computers != "" || legacy.Failed {
		state.Migration = "repair-required"
		if privateKey, err := decodeKey(legacy.PhoneKey); err == nil && !legacy.Failed {
			state.PrivateKey = legacy.PhoneKey
			key, _ := ecdh.X25519().NewPrivateKey(privateKey)
			var computers []Computer
			if legacy.Computers == "" || json.Unmarshal([]byte(legacy.Computers), &computers) == nil {
				state.Migration = "imported"
				for _, computer := range computers {
					if _, err := decodeKey(computer.Key); err != nil || computer.DeviceID != deviceID(key.PublicKey().Bytes()) ||
						(computer.Access != "view" && computer.Access != "operate") {
						state.Migration = "repair-required"
						continue
					}
					normalizeComputer(&computer)
					state.Computers[computer.Key] = computer
				}
			}
		}
	}
	if state.PrivateKey == "" {
		key, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			return storage, state, err
		}
		state.PrivateKey = base64.RawURLEncoding.EncodeToString(key.Bytes())
	}
	return storage, state, storage.write("state", state)
}

func (storage encryptedStorage) read(name string, limit int, output any) error {
	file, err := os.Open(filepath.Join(storage.root, name+".json"))
	if err != nil {
		return err
	}
	defer file.Close()
	encodedLimit := int64(base64.StdEncoding.EncodedLen(limit+storage.vault.Overhead()) + 4)
	raw, err := io.ReadAll(io.LimitReader(file, encodedLimit+1))
	if err != nil {
		return err
	}
	var encrypted []byte
	if int64(len(raw)) > encodedLimit || json.Unmarshal(raw, &encrypted) != nil {
		return errors.New("invalid encrypted mobile file")
	}
	plain, err := storage.vault.Open(nil, nil, encrypted, []byte(name))
	if err != nil {
		return errors.New("could not unlock encrypted mobile file")
	}
	defer clear(plain)
	return json.Unmarshal(plain, output)
}

func (storage encryptedStorage) write(name string, value any) error {
	plain, err := json.Marshal(value)
	if err != nil {
		return err
	}
	defer clear(plain)
	if len(plain) > cacheLimit {
		return errors.New("mobile data exceeds the storage limit")
	}
	return privatejson.Write(filepath.Join(storage.root, name+".json"), storage.vault.Seal(nil, nil, plain, []byte(name)))
}

func (storage encryptedStorage) remove(name string) error {
	err := os.Remove(filepath.Join(storage.root, name+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func normalizeComputer(computer *Computer) {
	computer.Bridges = computer.urls()
}
