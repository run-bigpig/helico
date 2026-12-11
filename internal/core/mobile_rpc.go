package core

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf16"

	"helico/internal/gateway"
	"helico/internal/protocol"
	"helico/internal/store"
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
	service.mu.Lock()
	defer service.mu.Unlock()
	switch method {
	case "mobile.status":
		return service.statusLocked()
	case "mobile.setEnabled", "mobile.setPushUrl":
		settings := service.settings
		switch method {
		case "mobile.setEnabled":
			var enabled *bool
			if json.Unmarshal(fields["enabled"], &enabled) != nil || enabled == nil {
				return nil, invalid("enabled must be a boolean")
			}
			if *enabled && service.remote == nil {
				return nil, protocol.Reject("mobile-service-unset", "configure the HTTPS remote service first")
			}
			settings.Enabled = *enabled
			settings.RemoteAccessOptIn = *enabled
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

		}
		if err := s.db.SaveMobileSettings(s.ctx, settings); err != nil {
			return nil, err
		}
		service.settings = settings
		if method == "mobile.setEnabled" {
			if settings.Enabled {
				if service.state == "failed" {
					service.stopLocked()
				}
				service.launchLocked()
			} else {
				service.stopLocked()
			}
		}
	case "mobile.beginPairing":
		return service.beginPairingLocked()
	case "mobile.setFeishu":
		var input struct{ URL, EnrollmentToken string }
		if json.Unmarshal(params, &input) != nil || input.URL == "" {
			return nil, invalid("an HTTPS remote service URL is required")
		}
		if err := service.setRemoteLocked(input.URL, input.EnrollmentToken); err != nil {
			return nil, err
		}
	case "mobile.removeFeishu":
		if err := service.removeRemoteLocked(); err != nil {
			return nil, err
		}
	case "mobile.cancelPairing":
		service.closePairingLocked("cancelled")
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
		device, err := s.db.MobileDevice(s.ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, unknownMobileDevice(id)
		}
		if err != nil {
			return nil, err
		}
		if method == "mobile.setAccess" {
			if device.FeishuAccountKey != "" {
				return nil, invalid("notification recipients do not have remote access permissions")
			}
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
			service.invalidateMobileDeviceLocked(id)
		}
		if method == "mobile.revoke" {
			command := gateway.Command{Type: "revoke", DeviceID: id}
			if device.FeishuAccountKey != "" {
				command.Type, command.PublicKey = "feishuRevoke", device.PublicKey
			}
			service.sendLocked(command)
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

type mobileIdentity struct {
	DeviceID string `json:"deviceId"`
}

func (service *mobileService) mobileGrantLocked(ctx context.Context, client *client, identity mobileIdentity) (store.MobileDevice, error) {
	if ctx.Err() != nil || client.mobileBlocked.Load() || !service.settings.Enabled || service.endpoint == nil || client.gatewayEndpoint != service.endpoint {
		return store.MobileDevice{}, protocol.Reject("mobile-not-allowed", "the remote access connection is closed")
	}
	device, err := service.server.db.MobileDevice(ctx, identity.DeviceID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && device.FeishuAccountKey != "" {
		return store.MobileDevice{}, unknownMobileDevice(identity.DeviceID)
	}
	return device, err
}

func (s *Server) authorizeMobile(ctx context.Context, client *client, raw json.RawMessage) error {
	client.mobileMu.Lock()
	defer client.mobileMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	var request struct {
		Kind string `json:"kind"`
		mobileIdentity
	}
	if json.Unmarshal(raw, &request) != nil || request.Kind != "mobile" || request.DeviceID == "" {
		return invalid("a phone device id is required")
	}
	service := s.mobile.Load()
	if client.mobileID.Load() != nil {
		return protocol.Reject("mobile-not-allowed", "the phone connection already has an identity")
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	if _, err := service.mobileGrantLocked(ctx, client, request.mobileIdentity); err != nil {
		return err
	}
	client.mobileID.Store(&request.mobileIdentity)
	service.updateOnlineLocked(ctx, request.DeviceID, 1)
	return nil
}

func (s *Server) checkMobileCall(ctx context.Context, c *client, method string, params json.RawMessage) error {
	identity := c.mobileID.Load()
	if identity == nil {
		if method == "system.hello" {
			return nil
		}
		return protocol.Reject("mobile-not-allowed", "the phone connection has no identity")
	}
	service := s.mobile.Load()
	service.mu.Lock()
	device, err := service.mobileGrantLocked(ctx, c, *identity)
	service.mu.Unlock()
	if err != nil {
		return err
	}
	if !mobileMayCall(method, device.Access) {
		return protocol.Reject("mobile-not-allowed", method+" is not available on this phone")
	}
	return s.checkMobileObjects(ctx, c, method, params)
}

func (s *Server) checkMobileObjects(ctx context.Context, client *client, method string, params json.RawMessage) error {
	if len(params) == 0 || bytes.Equal(params, []byte("null")) {
		params = json.RawMessage("{}")
	}
	fields, err := object(params)
	if err != nil {
		return invalid("invalid remote request")
	}
	keys := make(map[string]struct{}, len(fields))
	for key := range fields {
		folded := strings.ToLower(key)
		if _, found := keys[folded]; found {
			return invalid("remote request contains ambiguous parameters")
		}
		keys[folded] = struct{}{}
	}
	var input struct {
		ID           string
		Before       string
		StageID      string
		RequestID    string
		DependsOn    []string
		Repos        []string
		ProjectPaths []string
		SquadID      string
		ProfileID    string
		HelperOf     string
		Path         string
		UploadID     string
		Images       json.RawMessage
		References   []json.RawMessage
	}
	if json.Unmarshal(params, &input) != nil {
		return invalid("invalid remote request")
	}
	switch method {
	case "conversations.get", "conversations.watchChat", "conversations.chatItems", "conversations.chatImage", "conversations.messages", "conversations.configuration",
		"conversations.respond", "conversations.send", "conversations.cancelQueued", "conversations.sendQueued", "conversations.retryTurn",
		"conversations.interrupt", "conversations.continue", "conversations.setOption", "conversations.handoff":
		conversation, err := s.db.Conversation(ctx, input.ID)
		if err != nil {
			return err
		}
		if !mobileVisibleConversation(conversation) {
			return protocol.Reject("conversation-not-found", "conversation is unavailable to remote access")
		}
		if method == "conversations.respond" {
			if err := s.checkMobileRequest(conversation, input.RequestID); err != nil {
				return err
			}
		}
		if input.Before != "" || input.StageID != "" {
			stages, err := s.db.Stages(ctx, conversation.ID)
			if err != nil {
				return err
			}
			for _, id := range []string{input.Before, input.StageID} {
				if id != "" && !slices.ContainsFunc(stages, func(stage store.ConversationStage) bool { return stage.ID == id }) {
					return protocol.Reject("mobile-not-allowed", "the stage does not belong to the conversation")
				}
			}
		}
	case "tasks.start", "tasks.move", "tasks.cancel", "tasks.get", "tasks.startOptions":
		return s.checkMobileTask(ctx, input.ID)
	case "attachments.stat", "attachments.read":
		return client.checkMobileAttachment(input.ID)
	case "attachments.append", "attachments.commit":
		if _, found := client.mobileUploads.Load(input.UploadID); !found {
			return protocol.Reject("attachment-upload-not-found", "no such upload in progress")
		}
	}
	if len(input.Images) > 0 {
		var images []string
		if method == "tasks.create" {
			var refs []map[string]json.RawMessage
			if json.Unmarshal(fields["images"], &refs) != nil {
				return invalid("invalid task images")
			}
			for _, ref := range refs {
				var id string
				if json.Unmarshal(ref["id"], &id) != nil {
					return invalid("invalid task image id")
				}
				images = append(images, id)
			}
		} else if json.Unmarshal(input.Images, &images) != nil {
			return invalid("invalid chat images")
		}
		for _, id := range images {
			if err := client.checkMobileAttachment(id); err != nil {
				return err
			}
		}
	}
	if len(input.References) > 0 {
		return protocol.Reject("mobile-not-allowed", "file and agent references must be added on the computer")
	}
	var paths []string
	switch method {
	case "projects.branches":
		paths = []string{input.Path}
	case "tasks.create":
		if input.SquadID != "" {
			return protocol.Reject("mobile-not-allowed", "squads are set up on the computer")
		}
		paths = input.Repos
		for _, id := range input.DependsOn {
			if err := s.checkMobileTask(ctx, strings.TrimSpace(id)); err != nil {
				return err
			}
		}
	case "conversations.create":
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

func (s *Server) checkMobileRequest(conversation store.Conversation, requestID string) error {
	if requestID == "" || textLength(requestID) > 200 {
		return invalid("requestId must contain 1–200 characters")
	}
	if conversation.SessionID != nil {
		if value, found := s.chatSessions.Load(*conversation.SessionID); found {
			stage := value.(*chatSession)
			stage.mu.Lock()
			_, pending := stage.chat.pending[requestID]
			stage.mu.Unlock()
			if pending {
				return nil
			}
		}
	}
	return protocol.Reject("chat-request-gone", "this request is no longer waiting for an answer")
}

func (s *Server) checkMobileTask(ctx context.Context, id string) error {
	task, err := s.db.Task(ctx, id)
	if err != nil {
		return err
	}
	if task.ID != id || !mobileVisibleTask(task) {
		return protocol.Reject("task-not-found", "task is unavailable to remote access")
	}
	return nil
}

func mobileVisibleTask(task protocol.Task) bool { return string(task.ChannelSource) == "null" }

func mobileVisibleConversation(conversation store.Conversation) bool {
	return string(conversation.Channel) == "null"
}

func mobileMayCall(method, access string) bool {
	switch method {
	case "conversations.list", "conversations.get", "conversations.watchChat", "conversations.unwatchChat",
		"conversations.chatItems", "conversations.chatImage", "conversations.messages", "conversations.search", "conversations.chatCatalog", "conversations.configuration",
		"attachments.stat", "attachments.read", "tasks.list", "tasks.get", "usage.list", "projects.recent", "system.environment":
		return true
	case "conversations.respond", "conversations.send", "conversations.cancelQueued", "conversations.sendQueued", "conversations.retryTurn",
		"conversations.interrupt", "conversations.continue", "conversations.setOption", "conversations.handoff", "conversations.create",
		"projects.branches", "tasks.create", "tasks.start", "tasks.startOptions", "tasks.move", "tasks.cancel", "attachments.begin", "attachments.append", "attachments.commit":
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
