package remoteaccess

import (
	"context"
	"maps"

	"helico/internal/gateway"
)

func (service *Service) command(ctx context.Context, computerID string, command gateway.BridgeCommand) gateway.BridgeResult {
	if ctx.Err() != nil {
		return gateway.BridgeResult{Error: "control connection closed"}
	}
	if command.Type == "notify" {
		if command.Event == nil || service.notify == nil {
			return gateway.BridgeResult{Error: "notifications unavailable"}
		}
		if err := service.notify(ctx, computerID, *command.Event); err != nil {
			return gateway.BridgeResult{Error: "could not enqueue notification"}
		}
		return gateway.BridgeResult{}
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	if ctx.Err() != nil {
		return gateway.BridgeResult{Error: "control connection closed"}
	}
	switch command.Type {
	case "sync", "revoke":
		return service.syncLocked(computerID, command)
	default:
		return gateway.BridgeResult{Error: "unknown control command"}
	}
}

func (service *Service) syncLocked(computerID string, command gateway.BridgeCommand) gateway.BridgeResult {
	updated := maps.Clone(service.bindings[computerID])
	changed := false
	devices := make(map[string]gateway.Device, len(command.Devices))
	for _, device := range command.Devices {
		if device.FeishuAccountKey != "" && (device.Access == "view" || device.Access == "operate") {
			devices[device.ID] = device
		}
	}
	for key, bound := range updated {
		if command.Type == "revoke" {
			if command.Device != nil && command.Device.PublicKey == bound.PublicKey && command.Device.ID == bound.DeviceID {
				delete(updated, key)
				changed = true
			}
			continue
		}
		device := devices[bound.DeviceID]
		if device.PublicKey != bound.PublicKey || device.FeishuAccountKey != key || !service.validBinding(bound) {
			delete(updated, key)
			changed = true
		} else if device.Access != bound.Access {
			bound.Access = device.Access
			updated[key] = bound
			changed = true
		}
	}
	if !changed {
		if command.Type == "revoke" {
			service.bridge.PublishFeishuBindings(computerID)
		}
		return gateway.BridgeResult{}
	}
	if err := service.updateLocked(computerID, updated); err != nil {
		return gateway.BridgeResult{Error: "could not store binding changes"}
	}
	service.bridge.PublishFeishuBindings(computerID)
	return gateway.BridgeResult{}
}
