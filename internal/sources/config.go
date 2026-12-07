package sources

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"helico/internal/privatejson"
	"helico/internal/protocol"
	"helico/internal/store"
)

const defaultInstance = "default"

type instanceConfig struct {
	Provider  string            `json:"provider"`
	Instance  string            `json:"instance"`
	ToolGrant *toolGrant        `json:"toolGrant,omitempty"`
	Enabled   bool              `json:"enabled"`
	Settings  map[string]string `json:"settings"`
}

type configFile struct {
	Version   int               `json:"version"`
	Instances []json.RawMessage `json:"instances"`
}

func readConfig(home string) (configFile, error) {
	config := configFile{Version: 1, Instances: []json.RawMessage{}}
	body, err := os.ReadFile(filepath.Join(home, "sources.json"))
	if errors.Is(err, os.ErrNotExist) {
		return config, nil
	}
	if err != nil {
		return config, err
	}
	if err := json.Unmarshal(body, &config); err != nil || config.Version != 1 || config.Instances == nil {
		return config, errors.New("invalid sources file")
	}
	return config, nil
}

func (config configFile) find(provider, instance string) (instanceConfig, bool) {
	for _, raw := range config.Instances {
		var entry instanceConfig
		if json.Unmarshal(raw, &entry) == nil && entry.Provider == provider && entry.Instance == instance && entry.Settings != nil {
			return entry, true
		}
	}
	return instanceConfig{}, false
}

func (config configFile) save(home string, entry instanceConfig) error {
	if !protocol.SourceID.MatchString(entry.Provider) || !protocol.SourceID.MatchString(entry.Instance) || entry.Settings == nil {
		return errors.New("invalid source instance")
	}
	config.Instances = slices.DeleteFunc(config.Instances, func(raw json.RawMessage) bool {
		var item struct{ Provider, Instance string }
		return json.Unmarshal(raw, &item) == nil && item.Provider == entry.Provider && item.Instance == entry.Instance
	})
	body, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	config.Instances = append(config.Instances, body)
	return privatejson.Write(filepath.Join(home, "sources.json"), config)
}

func ConfiguredSettings(home, provider string) ([]map[string]string, error) {
	config, err := readConfig(home)
	if err != nil {
		return nil, err
	}
	var settings []map[string]string
	for _, raw := range config.Instances {
		var entry instanceConfig
		if json.Unmarshal(raw, &entry) == nil && entry.Provider == provider && entry.Settings != nil {
			settings = append(settings, entry.Settings)
		}
	}
	return settings, nil
}

func MigrateLegacyJira(home string, credentials *store.Credentials) error {
	legacyFile := filepath.Join(home, "jira.json")
	body, err := os.ReadFile(legacyFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var old struct{ Site, Email, Token, JQL *string }
	if err := json.Unmarshal(body, &old); err != nil || old.Site == nil || old.Email == nil || old.Token == nil || old.JQL == nil {
		return errors.New("invalid legacy Jira configuration")
	}
	config, err := readConfig(home)
	if err != nil {
		return err
	}
	current, err := credentials.Get("jira", defaultInstance)
	if err != nil {
		return err
	}
	if _, found := config.find("jira", defaultInstance); !found {
		instance := instanceConfig{Provider: "jira", Instance: defaultInstance, Enabled: true,
			Settings: map[string]string{"site": *old.Site, "jql": *old.JQL}}
		if err := config.save(home, instance); err != nil {
			return err
		}
	}
	if current == nil {
		record := &store.CredentialRecord{Credential: store.Credential{Kind: "basic", Payload: map[string]string{"email": *old.Email, "token": *old.Token}},
			UpdatedAt: time.Now().UnixMilli()}
		if err := credentials.Set("jira", defaultInstance, record); err != nil {
			return err
		}
	}
	return os.Remove(legacyFile)
}
