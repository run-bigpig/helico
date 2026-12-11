package remoteaccess

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"

	"helico/internal/gateway"
	"helico/internal/privatejson"
)

type Config struct {
	Origin, AppID, AppSecret, TenantKey, EnrollmentToken, DataDir, WebDir string
	APIBaseURL                                                            string
	HTTPClient                                                            *http.Client
	AllowHTTP                                                             bool
	TrustedTLSProxy                                                       bool
}

type feishuAccount struct {
	Key       string `json:"key"`
	AppID     string `json:"appId"`
	TenantKey string `json:"tenantKey"`
	OpenID    string `json:"openId"`
	Name      string `json:"name"`
}

type binding struct {
	NotificationsMuted bool `json:"notificationsMuted,omitempty"`
	gateway.FeishuBinding
	ID          string        `json:"id"`
	ComputerID  string        `json:"computerId"`
	ComputerKey string        `json:"computerKey"`
	Name        string        `json:"name"`
	Account     feishuAccount `json:"account"`
}

type Service struct {
	config  Config
	bridge  *gateway.Bridge
	handler http.Handler
	mux     *http.ServeMux
	file    string
	notify  func(context.Context, string, gateway.FeishuNotification) error

	mu       sync.Mutex
	bindings map[string]map[string]binding
}

func New(ctx context.Context, config Config) (*Service, error) {
	if !gateway.ValidRemoteOrigin(config.Origin) || len(config.EnrollmentToken) < 32 || config.DataDir == "" || config.WebDir == "" {
		return nil, errors.New("remote access requires an HTTPS origin, enrollment token, data and web directories")
	}
	if config.botConfigured() && (config.AppID == "" || config.AppSecret == "" || config.TenantKey == "") {
		return nil, errors.New("Feishu bot requires app credentials and tenant")
	}
	if config.APIBaseURL == "" {
		config.APIBaseURL = "https://open.feishu.cn"
	}
	if endpoint, err := url.Parse(config.APIBaseURL); err != nil || endpoint.Hostname() == "" || endpoint.User != nil ||
		(endpoint.Scheme != "https" && config.HTTPClient == nil) || endpoint.Path != "" || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return nil, errors.New("invalid Feishu API origin")
	}
	if info, err := os.Stat(filepath.Join(config.WebDir, "index.html")); err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("remote web directory must contain index.html")
	}
	if err := os.MkdirAll(config.DataDir, 0700); err != nil {
		return nil, err
	}
	service := &Service{config: config, file: filepath.Join(config.DataDir, "feishu-bindings.json"),
		bindings: make(map[string]map[string]binding)}
	data, err := os.ReadFile(service.file)
	if err == nil {
		if err := json.Unmarshal(data, &service.bindings); err != nil || service.bindings == nil {
			return nil, errors.New("invalid Feishu binding registry")
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	service.bridge, err = gateway.NewBridge(ctx, config.DataDir, gateway.BridgeSecurity{
		EnrollmentToken: config.EnrollmentToken, PhoneOrigin: config.Origin, Ready: service.snapshot, Command: service.command,
	})
	if err != nil {
		return nil, err
	}
	service.mux = http.NewServeMux()
	service.routes()
	service.handler = http.FileServerFS(os.DirFS(config.WebDir))
	return service, nil
}

func (service *Service) validBinding(bound binding) bool {
	return bound.ID != "" && (!service.config.botConfigured() ||
		bound.Account.AppID == service.config.AppID && bound.Account.TenantKey == service.config.TenantKey)
}

func (service *Service) snapshot(computerID string) []gateway.FeishuBinding {
	service.mu.Lock()
	defer service.mu.Unlock()
	return service.snapshotLocked(computerID)
}

func (service *Service) snapshotLocked(computerID string) []gateway.FeishuBinding {
	result := []gateway.FeishuBinding{}
	for _, bound := range service.bindings[computerID] {
		if service.validBinding(bound) {
			result = append(result, bound.FeishuBinding)
		}
	}
	return result
}

func (service *Service) updateLocked(computerID string, updated map[string]binding) error {
	before := service.bindings[computerID]
	if len(updated) == 0 {
		delete(service.bindings, computerID)
	} else {
		service.bindings[computerID] = updated
	}
	if err := privatejson.Write(service.file, service.bindings); err != nil {
		if before == nil {
			delete(service.bindings, computerID)
		} else {
			service.bindings[computerID] = before
		}
		return err
	}
	return nil
}
