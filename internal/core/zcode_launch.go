package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/agents/acp"
	"helico/internal/agents/cli"
	"helico/internal/agents/jsonrpc"
	"helico/internal/daemon"
	"helico/internal/fileops"
	"helico/internal/protocol"
	"helico/internal/store"
)

func zcodeLaunch(launch store.ChatLaunch, options taskChatOptions, allowBypass bool) (string, []string, error) {
	if launch.PlanOnly && options.PermissionMode != "plan" || launch.WorkspaceReadOnly && options.PermissionMode != "readOnly" ||
		len(launch.References) != 0 || zcodeModes[options.PermissionMode] == "" ||
		options.PermissionMode == "bypass" && !allowBypass {
		return "", nil, protocol.Reject("zcode-permissions-unavailable", "ZCode 当前需要可写工作区及受支持的权限模式")
	}
	paths := filepath.SplitList(os.Getenv("PATH"))
	program, args := zcodeCommand(cli.Find("zcode", paths), paths)
	if program == "" {
		return "", nil, protocol.Reject("zcode-cli-missing", "未找到 ZCode CLI，请安装后重新检测")
	}
	return program, append(args, "app-server", "--stdio"), nil
}

func (s *Server) initializeZCode(ctx context.Context, conn *daemon.Client, stage *chatSession, launch store.ChatLaunch,
	options taskChatOptions, resume *string) error {
	configured, err := s.agentMCPServers(ctx, launch, options)
	if err != nil {
		return err
	}
	servers := make([]acp.MCPServer, 0, len(configured))
	for _, server := range configured {
		servers = append(servers, acp.MCPServer{Name: server.Name, Command: server.Command, Args: server.Args, Env: []acp.MCPEnvVar{}})
	}
	extra := slices.DeleteFunc(slices.Clone(launch.Projects), func(dir string) bool { return dir == "" || fileops.SameDirectory(dir, launch.CWD) })
	if base := options.knowledge; base != nil && base.Write &&
		!slices.ContainsFunc(extra, func(dir string) bool { return fileops.SameDirectory(dir, base.Path) }) {
		extra = append(extra, base.Path)
	}
	workspace := zcodeWorkspace(launch.CWD)
	params := map[string]any{"workspace": workspace, "mcpServers": servers, "additionalDirectories": extra}
	if launch.WorkspaceReadOnly {
		params["toolDenylist"] = zcodeEditTools
	}
	var opening jsonrpc.Frame
	if resume == nil {
		params["mode"], params["persistence"] = zcodeModes[options.PermissionMode], "deferred"
		// Without an explicit effort, let ZCode select the provider's default model
		// and native reasoning level. The catalog then drives any model change.
		if wanted := derefText(options.Model); wanted != "" && (options.provider == nil || options.Effort != nil) {
			provider, model, found := strings.Cut(wanted, "/")
			if !found || provider == "" || model == "" {
				return protocol.Reject("chat-option-invalid", "请选择带提供商标识的 ZCode 模型")
			}
			selection := map[string]any{"providerId": provider, "modelId": model}
			if options.Effort != nil {
				selection["options"] = map[string]string{"reasoningLevel": *options.Effort}
			}
			params["model"] = selection
		}
		if options.Effort != nil {
			params["thoughtLevel"] = *options.Effort
		}
		opening = jsonrpc.Request("zcode-create", "session/create", params)
	} else {
		params["sessionId"] = *resume
		opening = jsonrpc.Request("zcode-resume", "session/resume", params)
	}
	stage.mu.Lock()
	stage.chat.zcode.directories = extra
	stage.mu.Unlock()
	if _, err := s.callCodex(ctx, conn, stage, opening); err != nil {
		message := strings.ToLower(err.Error())
		if resume != nil && (strings.Contains(message, "not found") || strings.Contains(message, "not persisted") || strings.Contains(message, "no such session")) {
			return errNativeChatSessionMissing
		}
		return err
	}
	stage.mu.Lock()
	session := stage.chat.zcode.session
	optionsRead := stage.chat.zcode.read
	stage.mu.Unlock()
	if session == "" || resume != nil && session != *resume {
		return errors.New("ZCode did not return the requested session")
	}
	if _, err := s.callCodex(ctx, conn, stage, jsonrpc.Request("zcode-subscribe", "v4/conversation/subscribe", map[string]any{
		"topic": "conversation/" + session, "connectionId": "helico", "clientMode": "desktop-continuous", "workspace": workspace,
	})); err != nil {
		return err
	}
	if !optionsRead {
		if _, err := s.callCodex(ctx, conn, stage, jsonrpc.Request("zcode-read", "session/read", map[string]string{"sessionId": session})); err != nil {
			return err
		}
	}
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	for {
		stage.mu.Lock()
		ready, mode, model, effort := stage.chat.ready(), stage.chat.permission, stage.chat.model, stage.chat.effort
		stage.mu.Unlock()
		if ready {
			if mode != options.PermissionMode {
				if err := s.switchZCodeMode(ctx, conn, stage, options.PermissionMode); err != nil {
					return err
				}
			}
			if model == "" {
				return protocol.Reject("chat-option-invalid", "ZCode 没有确认选定的模型或推理档位")
			}
			if options.Model != nil && model != *options.Model || options.Effort != nil && effort != *options.Effort {
				if options.Model != nil {
					model = *options.Model
				}
				stage.mu.Lock()
				config, err := stage.chat.zcodeModelConfig(model, derefText(options.Effort))
				stage.mu.Unlock()
				if err != nil {
					return err
				}
				if err := s.switchZCodeModel(ctx, conn, stage, config); err != nil {
					return err
				}
			}
			stage.mu.Lock()
			defer stage.mu.Unlock()
			if stage.chat.permission != options.PermissionMode {
				return s.saveLiveChatOptions(ctx, stage, chatRecord{Dir: "option", At: time.Now().UnixMilli(),
					Option: "permissionMode", Value: options.PermissionMode})
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-stage.done:
			return errors.New("ZCode exited before publishing its session state")
		case <-poll.C:
		}
	}
}

func (s *Server) sendZCodeMessage(ctx context.Context, conn *daemon.Client, stage *chatSession, text, ref string,
	images []string, references []json.RawMessage) error {
	if ref == "" {
		ref = uuid.NewString()
	}
	id := "zcode-send-" + uuid.NewString()
	plan := stage.chat.permission == "plan"
	if len(images) == 0 {
		params := map[string]any{"text": text, "planEnabled": plan}
		if plan {
			params["mode"] = "build"
		}
		if stage.chat.zcode.readOnly {
			params["mode"], params["toolDisallowlist"] = "build", zcodeEditTools
		}
		command := zcodeCommandParams(&stage.chat.zcode.session, "sendText", params)
		logged := encodeJSON(jsonrpc.Request(id, "v4/command", command))
		var wire json.RawMessage
		if prompt := stage.chat.withResumeHistory(stage.chat.withKnowledgeNote(text)); prompt != text {
			params["text"] = prompt
			wire = encodeJSON(jsonrpc.Request(id, "v4/command", command))
		}
		return s.sendChatFrame(ctx, conn, stage, logged, wire, ref, nil, references)
	}
	if config := stage.chat.zcode.state.Config; config == nil || config.PlanEnabled != plan {
		return protocol.Reject("chat-images-unsupported", "ZCode 请先发送文本以应用新的规划模式")
	}
	if !slices.ContainsFunc(stage.chat.zcode.models, func(model chatModel) bool {
		return model.ID == stage.chat.model && model.ImageInput
	}) {
		return protocol.Reject("chat-images-unsupported", "当前 ZCode 模型不支持图片输入")
	}
	imageInfo := make([]chatImage, 0, len(images))
	attachments := make([]map[string]string, 0, len(images))
	for _, image := range images {
		path, err := s.attachments.StoredPath(image)
		if err != nil {
			return err
		}
		info, err := s.attachments.Stat(image)
		if err != nil {
			return err
		}
		attachments = append(attachments, map[string]string{
			"kind": "image", "localPath": path, "filename": filepath.Base(path), "mimeType": info.MIME,
		})
		imageInfo = append(imageInfo, chatImage{ID: image, Width: info.Width, Height: info.Height})
	}
	params := map[string]any{"sessionId": stage.chat.zcode.session, "content": text}
	logged := jsonrpc.Request(id, "session/send", params)
	params["content"] = stage.chat.withResumeHistory(stage.chat.withKnowledgeNote(text))
	params["attachments"] = attachments
	if stage.chat.zcode.readOnly {
		params["toolDenylist"] = zcodeEditTools
	}
	wire := jsonrpc.Request(id, "session/send", params)
	return s.sendChatFrame(ctx, conn, stage, encodeJSON(logged), encodeJSON(wire), ref, imageInfo, references)
}
