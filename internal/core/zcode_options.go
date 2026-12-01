package core

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/daemon"
	"helico/internal/protocol"
)

var zcodeModes = map[string]string{
	"ask": "build", "acceptEdits": "edit", "plan": "plan", "auto": "guarded", "readOnly": "build", "bypass": "yolo",
}

var zcodeEditTools = []string{"Write", "Edit", "MultiEdit", "NotebookEdit"}

func zcodePermissionMode(mode string, planning bool) string {
	if planning || mode == "plan" {
		return "plan"
	}
	if mode == "build" {
		return "ask"
	}
	for permission, native := range zcodeModes {
		if native == mode {
			return permission
		}
	}
	return ""
}

func (c *chatDriver) projectedZCodePermission() string {
	config := c.zcode.state.Config
	if config == nil {
		return ""
	}
	if c.zcode.readOnly && config.Mode == "build" {
		return "readOnly"
	}
	return zcodePermissionMode(config.Mode, config.PlanEnabled)
}

func (c *chatDriver) zcodeModelConfig(modelID, effort string) (map[string]string, error) {
	provider, model, found := strings.Cut(modelID, "/")
	if !found || provider == "" || model == "" {
		return nil, protocol.Reject("chat-option-invalid", "请选择带提供商标识的 ZCode 模型")
	}
	for _, offered := range c.zcode.models {
		if offered.ID != modelID {
			continue
		}
		if effort == "" {
			effort = c.effort
			if len(offered.Efforts) != 0 && !slices.Contains(offered.Efforts, effort) {
				effort = offered.Efforts[0]
			}
			if effort == "" {
				effort = "disabled"
			}
		} else if !slices.Contains(offered.Efforts, effort) {
			break
		}
		return map[string]string{"provider": provider, "model": model, "thought": effort}, nil
	}
	return nil, protocol.Reject("chat-option-invalid", "ZCode 未提供选定的模型或推理档位")
}

func (s *Server) chooseLiveZCodeOption(parent context.Context, conn *daemon.Client, stage *chatSession, option, value string) error {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	stage.mu.Lock()
	if err := validateLiveChatOption(stage, option, value); err != nil {
		stage.mu.Unlock()
		return err
	}
	if stage.activity() != "idle" {
		stage.mu.Unlock()
		return protocol.Reject("chat-busy", "请在回合结束后切换模式或模型")
	}
	modelID, effort := stage.chat.model, value
	if option == "model" {
		modelID, effort = value, ""
	}
	var config map[string]string
	if option != "permissionMode" {
		var err error
		config, err = stage.chat.zcodeModelConfig(modelID, effort)
		if err != nil {
			stage.mu.Unlock()
			return err
		}
	}
	stage.optionChanging = true
	stage.mu.Unlock()

	var err error
	if option == "permissionMode" {
		err = s.switchZCodeMode(ctx, conn, stage, value)
	} else {
		err = s.switchZCodeModel(ctx, conn, stage, config)
	}
	stage.mu.Lock()
	defer stage.mu.Unlock()
	stage.optionChanging = false
	if err == nil {
		now := time.Now().UnixMilli()
		if option == "permissionMode" {
			err = s.saveLiveChatOptions(ctx, stage, chatRecord{Dir: "option", At: now, Option: option, Value: value})
		} else {
			err = s.saveLiveChatOptions(ctx, stage,
				chatRecord{Dir: "option", At: now, Option: "model", Value: modelID},
				chatRecord{Dir: "option", At: now, Option: "effort", Value: config["thought"]},
			)
		}
	}
	queueErr := s.pumpChatQueue(parent, conn, stage)
	if err != nil {
		return err
	}
	return queueErr
}

func (s *Server) switchZCodeModel(ctx context.Context, conn *daemon.Client, stage *chatSession, config map[string]string) error {
	modelID, effort := config["provider"]+"/"+config["model"], config["thought"]
	return s.switchZCodeConfig(ctx, conn, stage, "switchModelConfig", config, func(c *chatDriver) bool {
		return c.model == modelID && c.effort == effort
	})
}

func (s *Server) switchZCodeMode(ctx context.Context, conn *daemon.Client, stage *chatSession, mode string) error {
	native := zcodeModes[mode]
	if native == "" {
		return protocol.Reject("chat-option-invalid", "ZCode 不支持 "+mode)
	}
	if mode == "plan" {
		// This version's switchCollaborationMode preserves the plan flag.
		// sendText applies the flag when it starts the next turn.
		return nil
	}
	return s.switchZCodeConfig(ctx, conn, stage, "switchCollaborationMode", map[string]string{"mode": native}, func(c *chatDriver) bool {
		return c.zcode.state.Config != nil && c.zcode.state.Config.Mode == native
	})
}

func (s *Server) switchZCodeConfig(ctx context.Context, conn *daemon.Client, stage *chatSession, command string,
	config map[string]string, matches func(*chatDriver) bool) error {
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	var revision *int64
	var ackStatus string
	for {
		stage.mu.Lock()
		published, current := stage.chat.zcode.state.Revision, matches(stage.chat)
		session := stage.chat.zcode.session
		stage.mu.Unlock()
		if current {
			return nil
		}
		if published == nil {
			return protocol.Reject("chat-option-invalid", "ZCode 尚未发布会话版本")
		}
		if revision == nil || *published > *revision {
			revision = published
			frame := zcodeVersionedCommand("zcode-config-"+uuid.NewString(), &session, command, config, revision)
			reply, err := s.callCodex(ctx, conn, stage, frame)
			if err != nil {
				return err
			}
			var ack struct{ Status, Message, ReasonCode string }
			_ = json.Unmarshal(reply.Result, &ack)
			ackStatus = ack.Status
			if ackStatus == "accepted" || ackStatus == "noop" || ackStatus == "duplicate" {
				break
			}
			if ackStatus != "stale" && ack.ReasonCode != "proto.staleRevision" && ack.Message != "proto.staleRevision" {
				message := ack.Message
				if message == "" {
					message = ack.ReasonCode
				}
				if message == "" {
					message = "ZCode 未接受配置变更"
				}
				return protocol.Reject("chat-option-invalid", protocol.ClipText(message, 2000))
			}
			// A tool update can advance the native revision while a plan approval is pending.
		}
		select {
		case <-ctx.Done():
			return protocol.Reject("chat-option-invalid", "ZCode 未确认配置变更")
		case <-stage.done:
			return protocol.Reject("chat-not-running", "chat-not-running")
		case <-poll.C:
		}
	}
	for {
		stage.mu.Lock()
		published := stage.chat.zcode.state.Revision
		confirmed := matches(stage.chat)
		stage.mu.Unlock()
		if confirmed && (ackStatus != "accepted" || published != nil && *published > *revision) {
			return nil
		}
		select {
		case <-ctx.Done():
			return protocol.Reject("chat-option-invalid", "ZCode 未确认配置变更")
		case <-stage.done:
			return protocol.Reject("chat-not-running", "chat-not-running")
		case <-poll.C:
		}
	}
}
