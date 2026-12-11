package core

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"helico/internal/gateway"
	"helico/internal/privatejson"
	"helico/internal/protocol"
)

type mobileRemoteStatus struct {
	URL      string  `json:"url"`
	State    string  `json:"state"`
	Error    *string `json:"error"`
	Enrolled bool    `json:"enrolled"`
}

type mobileRemoteConfig struct {
	gateway.RemoteConfig
	Enrolled bool `json:"enrolled,omitempty"`
	Removing bool `json:"removing,omitempty"`
}

func (service *mobileService) remoteConfigPath() string {
	// The existing file contains the computer registration and its reconnect credential.
	return filepath.Join(service.server.dataHome, "mobile", "feishu.json")
}

var remoteServiceHostname = regexp.MustCompile(`(?i)^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

func remoteServiceHostValid(host string) bool {
	if address, err := netip.ParseAddr(host); err == nil {
		return address.Zone() == ""
	}
	return len(host) <= 253 && remoteServiceHostname.MatchString(host)
}

func mobileRemoteOrigin(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "https" || !remoteServiceHostValid(parsed.Hostname()) || parsed.User != nil ||
		parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || strings.Contains(raw, "#") ||
		parsed.Path != "" && parsed.Path != "/" || parsed.RawPath != "" || len(raw) > 500 {
		return "", invalid("enter an HTTPS service origin without a path, credentials, or query")
	}
	parsed.Host = strings.ToLower(parsed.Host)
	parsed.Path = ""
	if port := parsed.Port(); port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil || number == 0 {
			return "", invalid("invalid HTTPS service port")
		}
		if number == 443 {
			parsed.Host = strings.TrimSuffix(parsed.Host, ":"+port)
		}
	} else if strings.HasSuffix(parsed.Host, ":") {
		return "", invalid("invalid HTTPS service port")
	}
	return parsed.String(), nil
}

func (service *mobileService) loadRemoteConfig() {
	var config mobileRemoteConfig
	data, err := os.ReadFile(service.remoteConfigPath())
	if err == nil && json.Unmarshal(data, &config) == nil && config.ID != "" && len(config.Secret) >= 32 {
		if _, err := mobileRemoteOrigin(config.URL); err == nil {
			service.remote = &config.RemoteConfig
			service.remoteEnrolled, service.remoteRemoving = config.Enrolled, config.Removing
		}
	}
}

func (service *mobileService) setRemoteLocked(raw, token string) error {
	if service.remoteRemoving {
		return protocol.Reject("mobile-feishu-removing", "wait for the service to remove Feishu bindings")
	}
	origin, err := mobileRemoteOrigin(raw)
	if err != nil {
		return err
	}
	if len(token) > 500 || strings.ContainsAny(token, "\r\n\t ") {
		return invalid("invalid enrollment token")
	}
	first := service.remote == nil
	config := gateway.RemoteConfig{URL: origin, EnrollmentToken: token}
	if service.remote != nil && service.remote.URL == origin {
		config = *service.remote
		if token == "" {
			return nil
		}
		config.EnrollmentToken = token
	} else {
		config.ID = base64.RawURLEncoding.EncodeToString(randBytes(16))
		config.Secret = base64.RawURLEncoding.EncodeToString(randBytes(32))
		if service.remote != nil {
			return protocol.Reject("mobile-feishu-configured", "remove the existing remote service before changing its origin")
		}
		if token == "" {
			return invalid("an enrollment token is required for first registration")
		}
		if err := service.server.db.RemoveFeishuDevices(service.server.ctx); err != nil {
			return err
		}
	}
	path := service.remoteConfigPath()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if err := privatejson.Write(path, mobileRemoteConfig{RemoteConfig: config, Enrolled: service.remoteEnrolled}); err != nil {
		return err
	}
	if first {
		settings := service.settings
		settings.Enabled, settings.RemoteAccessOptIn = true, true
		if err := service.server.db.SaveMobileSettings(service.server.ctx, settings); err != nil {
			return errors.Join(err, os.Remove(path))
		}
		service.settings = settings
	}
	service.stopLocked()
	service.remote = &config
	service.launchLocked()
	return nil
}

func (service *mobileService) removeRemoteLocked() error {
	if service.remote == nil {
		return nil
	}
	if service.remoteEnrolled {
		if err := privatejson.Write(service.remoteConfigPath(), mobileRemoteConfig{RemoteConfig: *service.remote, Enrolled: true, Removing: true}); err != nil {
			return err
		}
		service.remoteRemoving = true
	}
	devices, err := service.server.db.MobileDevices(service.server.ctx)
	if err != nil {
		return err
	}
	service.closePairingLocked("cancelled")
	if err := service.server.db.RemoveFeishuDevices(service.server.ctx); err != nil {
		return err
	}
	hadGrants := false
	for _, device := range devices {
		if device.FeishuAccountKey != "" {
			hadGrants = true
			service.sendLocked(gateway.Command{Type: "feishuRevoke", DeviceID: device.ID, PublicKey: device.PublicKey})
		}
	}
	service.refreshMobileDevicesLocked()
	if !service.remoteEnrolled || !hadGrants && service.remoteState == "connected" && service.feishuRecipientCount == 0 {
		return service.finishRemoteRemovalLocked()
	}
	return nil
}

func (service *mobileService) finishRemoteRemovalLocked() error {
	if err := service.server.db.RemoveFeishuDevices(service.server.ctx); err != nil {
		return err
	}
	if err := os.Remove(service.remoteConfigPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	service.remote = nil
	service.remoteEnrolled, service.remoteRemoving = false, false
	service.remoteState, service.remoteError, service.feishuRecipientCount = "off", nil, 0
	service.alerts = nil
	service.stopLocked()
	return nil
}

func (service *mobileService) remoteEventLocked(event gateway.Event) {
	if service.remote == nil {
		return
	}
	switch event.Type {
	case "feishu":
		service.remoteState, service.remoteError = event.State, nil
		if event.State != "connected" {
			if service.pairing != nil {
				service.closePairingLocked("connection-lost")
			}
		}
		if event.State == "failed" {
			switch event.Message {
			case "enrollment-rejected", "wrong-service":
				service.remoteError = &event.Message
			default:
				service.remoteError = new("connection-failed")
			}
		}
		if event.State == "connected" && (!service.remoteEnrolled || service.remote.EnrollmentToken != "") {
			config := *service.remote
			config.EnrollmentToken = ""
			if err := privatejson.Write(service.remoteConfigPath(), mobileRemoteConfig{RemoteConfig: config, Enrolled: true, Removing: service.remoteRemoving}); err != nil {
				log.Printf("Clear remote service enrollment token: %v", err)
				service.remoteState = "failed"
				service.remoteError = new("connection-failed")
				return
			} else {
				service.remote = &config
				service.remoteEnrolled = true
			}
		}
		if event.State == "connected" && !service.remoteRemoving {
			for _, alert := range service.alerts {
				if time.Since(alert.OccurredAt) < 15*time.Minute {
					service.sendLocked(gateway.Command{Type: "feishuNotify", FeishuNotification: &alert})
				}
			}
			service.alerts = nil
		}
	case "feishuBindings":
		service.feishuRecipientCount = len(event.FeishuBindings)
		if service.remoteRemoving {
			if len(event.FeishuBindings) == 0 {
				if err := service.finishRemoteRemovalLocked(); err != nil {
					log.Printf("Remove remote service configuration: %v", err)
				}
			} else {
				for _, binding := range event.FeishuBindings {
					service.sendLocked(gateway.Command{Type: "feishuRevoke", DeviceID: binding.DeviceID, PublicKey: binding.PublicKey})
				}
			}
			return
		}
		if err := service.syncFeishuBindingsLocked(event.FeishuBindings); err != nil {
			log.Printf("Synchronize Feishu bindings: %v", err)
			service.stopLocked()
			service.retryLocked()
		}
	}
}

func (service *mobileService) syncFeishuBindingsLocked(bindings []gateway.FeishuBinding) error {
	ctx := service.server.ctx
	devices, err := service.server.db.MobileDevices(ctx)
	if err != nil {
		return err
	}
	byDevice := make(map[string]gateway.FeishuBinding, len(bindings))
	for _, binding := range bindings {
		byDevice[binding.DeviceID] = binding
	}
	for _, device := range devices {
		if device.FeishuAccountKey == "" {
			continue
		}
		binding := byDevice[device.ID]
		if binding.AccountKey != device.FeishuAccountKey || binding.PublicKey != device.PublicKey {
			if _, err := service.server.db.RevokeMobileDevice(ctx, device.ID); err != nil {
				return err
			}
			continue
		}
		delete(byDevice, device.ID)
	}
	for _, binding := range byDevice {
		service.sendLocked(gateway.Command{Type: "feishuRevoke", DeviceID: binding.DeviceID, PublicKey: binding.PublicKey})
	}
	service.refreshMobileDevicesLocked()
	return nil
}
