package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"helico/internal/privatejson"
)

type Credential struct {
	Kind    string            `json:"kind"`
	Payload map[string]string `json:"payload"`
}

type CredentialRecord struct {
	Credential
	Account   *string `json:"account"`
	UpdatedAt int64   `json:"updatedAt"`
}

type credentialFile struct {
	Version int                        `json:"version"`
	Records map[string]json.RawMessage `json:"records"`
}

type Credentials struct {
	path string
	mu   sync.Mutex
}

func NewCredentials(home string) *Credentials {
	return &Credentials{path: filepath.Join(home, "credentials.json")}
}

func (store *Credentials) read() (credentialFile, error) {
	file := credentialFile{Version: 1, Records: map[string]json.RawMessage{}}
	body, err := os.ReadFile(store.path)
	if errors.Is(err, os.ErrNotExist) {
		return file, nil
	}
	if err != nil {
		return file, err
	}
	if err := json.Unmarshal(body, &file); err != nil || file.Version != 1 || file.Records == nil {
		return file, errors.New("invalid credentials file")
	}
	return file, nil
}

func (store *Credentials) Get(provider, instance string) (*CredentialRecord, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	file, err := store.read()
	if err != nil {
		return nil, err
	}
	raw, found := file.Records[provider+"/"+instance]
	if !found {
		return nil, nil
	}
	var record CredentialRecord
	if err := json.Unmarshal(raw, &record); err != nil || record.Kind == "" || record.Payload == nil {
		return nil, errors.New("invalid credential record")
	}
	return &record, nil
}

func (store *Credentials) Set(provider, instance string, record *CredentialRecord) error {
	// helico stored managed Agent keys under agent-account/<agent>/<id>.
	isAgentAccount := provider == "agent-account" && strings.Count(instance, "/") == 1
	if provider == "" || instance == "" || strings.Contains(provider, "/") || strings.Contains(instance, "/") && !isAgentAccount {
		return errors.New("invalid credential reference")
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	file, err := store.read()
	if err != nil {
		return err
	}
	key := provider + "/" + instance
	if record == nil {
		if _, found := file.Records[key]; !found {
			return nil
		}
		delete(file.Records, key)
	} else {
		if record.Kind == "" || len(record.Kind) > 32 || record.Payload == nil {
			return errors.New("invalid credential record")
		}
		file.Records[key], err = json.Marshal(record)
		if err != nil {
			return err
		}
	}
	return privatejson.Write(store.path, file)
}
