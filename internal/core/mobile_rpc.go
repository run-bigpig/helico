package core

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf16"

	"helico/internal/gateway"
	"helico/internal/protocol"
)

func (s *Server) mobileCall(method string, params json.RawMessage) (any, error) {
	service := s.mobile.Load()
	if service == nil {
		return nil, protocol.Reject("mobile-unavailable", "phone access is unavailable")
	}
	if len(params) == 0 || bytes.Equal(params, []byte("null")) {
		params = json.RawMessage("{}")
	}
	fields, err := object(params)
	if err != nil {
		return nil, invalid("expected an object")
	}
	if method == "mobile.bridgeInstallScript" {
		return mobileBridgeInstall(filepath.Join(filepath.Dir(service.binary), "bridge"))
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	switch method {
	case "mobile.status":
		return service.statusLocked()
	case "mobile.setEnabled", "mobile.setPort", "mobile.setPushUrl", "mobile.setExtraHosts":
		settings := service.settings
		switch method {
		case "mobile.setEnabled":
			var enabled *bool
			if json.Unmarshal(fields["enabled"], &enabled) != nil || enabled == nil {
				return nil, invalid("enabled must be a boolean")
			}
			settings.Enabled = *enabled
		case "mobile.setPort":
			if json.Unmarshal(fields["port"], &settings.Port) != nil || settings.Port < 1024 || settings.Port > 65535 || bytes.Equal(fields["port"], []byte("null")) {
				return nil, invalid("port must be an integer from 1024 to 65535")
			}
		case "mobile.setPushUrl":
			var address *string
			if json.Unmarshal(fields["url"], &address) != nil {
				return nil, invalid("url must be an HTTP or HTTPS address or null")
			}
			if address != nil {
				*address = strings.TrimSpace(*address)
				if !mobilePushURLValid(*address) {
					return nil, invalid("url must be an HTTP or HTTPS address or null")
				}
			}
			settings.PushURL = address
		case "mobile.setExtraHosts":
			var hosts []string
			if json.Unmarshal(fields["hosts"], &hosts) != nil || hosts == nil || len(hosts) > 8 {
				return nil, invalid("hosts must contain at most eight addresses")
			}
			settings.ExtraHosts = []string{}
			for _, host := range hosts {
				host = strings.TrimSpace(host)
				if !mobileHostValid(host) {
					return nil, invalid("hosts must contain host names or IP addresses without ports")
				}
				if !slices.Contains(settings.ExtraHosts, host) {
					settings.ExtraHosts = append(settings.ExtraHosts, host)
				}
			}
		}
		if err := s.db.SaveMobileSettings(s.ctx, settings); err != nil {
			return nil, err
		}
		service.settings = settings
		switch method {
		case "mobile.setPort":
			service.stopLocked()
			service.launchLocked()
		case "mobile.setEnabled":
			if settings.Enabled {
				if service.state == "failed" {
					service.stopLocked()
				}
				service.launchLocked()
			} else {
				service.stopLocked()
			}
		case "mobile.setExtraHosts":
			service.sendLocked(gateway.Command{Type: "hosts", Hosts: service.addressesLocked()})
		}
	case "mobile.beginPairing":
		return service.beginPairingLocked()
	case "mobile.cancelPairing":
		service.closePairingLocked("cancelled")
	case "mobile.setBridge":
		var address string
		if json.Unmarshal(fields["address"], &address) != nil {
			return nil, invalid("a bridge address is required")
		}
		if err := service.setBridgeLocked(strings.TrimSpace(address)); err != nil {
			return nil, err
		}
	case "mobile.removeBridge":
		if err := service.removeBridgeLocked(); err != nil {
			return nil, err
		}
	case "mobile.relaySetup":
		if service.relay == nil {
			return nil, protocol.Reject("mobile-relay-unset", "set up the relay first")
		}
		return map[string]string{"serverScript": service.relay.ServerSetup(), "phoneConfig": service.relay.PhoneTunnel()}, nil
	case "mobile.setRelay":
		var config gateway.RelayConfig
		if json.Unmarshal(params, &config) != nil {
			return nil, invalid("invalid phone relay settings")
		}
		config.Server = strings.TrimSpace(config.Server)
		if !validMobileRelay(config) {
			return nil, invalid("a relay needs a host, UDP port and an optional positive bandwidth")
		}
		if err := service.setRelayLocked(config); err != nil {
			return nil, err
		}
	case "mobile.removeRelay":
		if err := service.removeRelayLocked(); err != nil {
			return nil, err
		}
	case "mobile.confirmPairing":
		var id string
		var access *string
		if !mobileRPCID(fields["pairingId"], &id) || json.Unmarshal(fields["access"], &access) != nil ||
			(access != nil && *access != "view" && *access != "operate") {
			return nil, invalid("pairingId and a valid access level are required")
		}
		if err := service.confirmLocked(id, access); err != nil {
			return nil, err
		}
	case "mobile.setAccess", "mobile.revoke":
		var id string
		if !mobileRPCID(fields["deviceId"], &id) {
			return nil, invalid("deviceId must be a nonempty string")
		}
		var changed bool
		if method == "mobile.setAccess" {
			var access string
			if json.Unmarshal(fields["access"], &access) != nil || (access != "view" && access != "operate") {
				return nil, invalid("access must be view or operate")
			}
			changed, err = s.db.SetMobileAccess(s.ctx, id, access)
		} else {
			changed, err = s.db.RevokeMobileDevice(s.ctx, id)
		}
		if err != nil {
			return nil, err
		}
		if !changed {
			return nil, unknownMobileDevice(id)
		}
		if method == "mobile.revoke" {
			service.sendLocked(gateway.Command{Type: "revoke", DeviceID: id})
		}
		devices, err := service.devicesLocked()
		if err != nil {
			return nil, err
		}
		service.sendLocked(gateway.Command{Type: "devices", Devices: devices})
	}
	return service.changedLocked()
}

func mobileRPCID(raw json.RawMessage, id *string) bool {
	return json.Unmarshal(raw, id) == nil && *id != "" && len(utf16.Encode([]rune(*id))) <= 100
}

func unknownMobileDevice(id string) *protocol.RPCError {
	return protocol.Reject("mobile-device-unknown", "no device "+id)
}

func (s *Server) authorizeMobile(ctx context.Context, client *client, raw json.RawMessage) error {
	client.mobileMu.Lock()
	defer client.mobileMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	var request struct {
		Kind     string `json:"kind"`
		DeviceID string `json:"deviceId"`
	}
	if json.Unmarshal(raw, &request) != nil || request.Kind != "mobile" || request.DeviceID == "" {
		return invalid("a phone device id is required")
	}
	service := s.mobile.Load()
	if _, err := s.db.MobileDevice(ctx, request.DeviceID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return unknownMobileDevice(request.DeviceID)
		}
		return err
	}
	if !client.mobileID.CompareAndSwap(nil, &request.DeviceID) {
		return protocol.Reject("mobile-not-allowed", "the phone connection already has an identity")
	}
	service.updateOnline(ctx, request.DeviceID, 1)
	return nil
}

func (s *Server) checkMobileCall(ctx context.Context, c *client, method string, params json.RawMessage) error {
	id := c.mobileID.Load()
	if id == nil {
		if method == "system.hello" {
			return nil
		}
		return protocol.Reject("mobile-not-allowed", "the phone connection has no identity")
	}
	device, err := s.db.MobileDevice(ctx, *id)
	if errors.Is(err, sql.ErrNoRows) {
		return unknownMobileDevice(*id)
	}
	if err != nil {
		return err
	}
	if !mobileMayCall(method, device.Access) {
		return protocol.Reject("mobile-not-allowed", method+" is not available on this phone")
	}
	if method != "tasks.create" && method != "conversations.create" {
		return nil
	}
	var input struct {
		Repos        []string
		ProjectPaths []string
		SquadID      string
		ProfileID    string
		HelperOf     string
	}
	if json.Unmarshal(params, &input) != nil {
		return invalid("invalid phone creation request")
	}
	paths := input.Repos
	if method == "tasks.create" {
		if input.SquadID != "" {
			return protocol.Reject("mobile-not-allowed", "squads are set up on the computer")
		}
	} else {
		paths = input.ProjectPaths
		if input.ProfileID != "" || input.HelperOf != "" {
			return protocol.Reject("mobile-project-not-recent", "pick a recent project")
		}
	}
	if len(paths) == 0 {
		return nil
	}
	recent, err := s.db.RecentProjects(ctx)
	if err != nil {
		return err
	}
	for _, path := range paths {
		if !slices.Contains(recent, strings.TrimSpace(path)) {
			return protocol.Reject("mobile-project-not-recent", "pick a recent project")
		}
	}
	return nil
}

func mobileMayCall(method, access string) bool {
	switch method {
	case "conversations.list", "conversations.get", "conversations.watchChat", "conversations.unwatchChat",
		"conversations.chatItems", "conversations.messages", "conversations.search", "conversations.chatCatalog", "conversations.configuration",
		"attachments.stat", "attachments.read", "tasks.list", "usage.list", "projects.recent", "system.environment":
		return true
	case "conversations.respond", "conversations.send", "conversations.cancelQueued", "conversations.sendQueued", "conversations.retryTurn",
		"conversations.interrupt", "conversations.continue", "conversations.setOption", "conversations.handoff", "conversations.create",
		"projects.branches", "tasks.create", "tasks.start", "tasks.move", "tasks.cancel", "attachments.begin", "attachments.append", "attachments.commit":
		return access == "operate"
	default:
		return false
	}
}

func mobileNotification(method string) bool {
	switch method {
	case "conversations.changed", "conversations.deleted", "conversations.chatItems", "conversations.chatDelta", "tasks.changed", "tasks.deleted", "usage.changed":
		return true
	default:
		return false
	}
}
