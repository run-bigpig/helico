package core

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"helico/internal/agents/acp"
	"helico/internal/agents/jsonrpc"
	"helico/internal/protocol"
)

const dshCompatibleVersion = "0.2.2-rc.3"

func (s *Server) readDSHCatalog(ctx context.Context) *chatCatalog {
	command, err := requireDSH(ctx)
	defer func() {
		if ctx.Err() != nil {
			return
		}
		var rejected *protocol.RPCError
		if errors.As(err, &rejected) && rejected.Data != nil {
			s.dshCatalogProblem.Store(&chatCatalogProblem{Reason: rejected.Data.Reason, Message: rejected.Message})
		} else {
			s.dshCatalogProblem.Store(nil)
		}
	}()
	if err != nil {
		return nil
	}
	sessions := filepath.Join(s.dataHome, "sessions")
	if err := os.MkdirAll(sessions, 0700); err != nil {
		return nil
	}
	dir, err := os.MkdirTemp(sessions, "dsh-catalog-")
	if err != nil {
		return nil
	}
	defer os.RemoveAll(dir)
	patch := filepath.Join(dir, "catalog.yml")
	// JSON is a YAML subset. The disposable session uses a private transcript
	// directory and no projection writes. The CLI still reads its own providers.
	overlay := []map[string]any{
		{"id": "session-persistence-jsonl", "config": map[string]string{"root": filepath.Join(dir, "transcripts")}},
		{"id": "session-projection-cache", "disabled": true},
		{"id": "permission", "config": map[string]any{"defaultPreset": "read-only", "presets": map[string]any{
			"read-only": map[string]string{"sandbox": "read-only", "approval": "never"},
		}}},
	}
	if err := os.WriteFile(patch, encodeJSON(overlay), 0600); err != nil {
		return nil
	}
	args := append(command.args, "--profile", "acp", "--patch", patch)
	return withCatalogProbe(ctx, dir, command.program, args, nil, 45*time.Second,
		func(writer *json.Encoder, reader *bufio.Scanner) *chatCatalog {
			return readDSHCatalogFromProbe(dir, writer, reader)
		})
}

func readDSHCatalogFromProbe(dir string, writer *json.Encoder, reader *bufio.Scanner) *chatCatalog {
	call := acpCatalogCaller(writer, reader)
	if _, err := acp.ReadCapabilities(call("dsh-catalog-init", "initialize", acp.Initialize("1"))); err != nil {
		return nil
	}
	opened := call("dsh-catalog-session", "session/new", acp.SessionParams{CWD: dir, MCPServers: []acp.MCPServer{}})
	session, err := acp.ReadSession(opened)
	if err != nil || session.ID == "" {
		return nil
	}
	defer call("dsh-catalog-close", "session/close", map[string]string{"sessionId": session.ID})
	models := []chatModel{}
	for _, selector := range session.Config {
		if selector.Category != "model" {
			continue
		}
		for _, value := range selector.Values {
			model := chatModel{ID: value.Value, Label: value.Name, Description: value.Description,
				IsDefault: value.Value == selector.CurrentValue, Efforts: []string{}}
			config := session.Config
			if !model.IsDefault {
				changed := call("dsh-catalog-model", "session/set_config_option", map[string]string{
					"sessionId": session.ID, "configId": selector.ID, "value": model.ID,
				})
				updated, err := acp.ReadSession(changed)
				if err != nil {
					continue
				}
				config = updated.Config
			}
			for _, option := range config {
				if option.ID != "reasoning_effort" {
					continue
				}
				for _, effort := range option.Values {
					model.Efforts = append(model.Efforts, effort.Value)
				}
			}
			models = append(models, model)
		}
	}
	if len(models) == 0 {
		return nil
	}
	return &chatCatalog{Models: models}
}

func acpCatalogCaller(writer *json.Encoder, reader *bufio.Scanner) func(string, string, any) json.RawMessage {
	return func(id, method string, params any) json.RawMessage {
		if writer.Encode(acpRequest(id, method, params)) != nil {
			return nil
		}
		for reader.Scan() {
			var frame jsonrpc.Frame
			if json.Unmarshal(reader.Bytes(), &frame) == nil && frame.Method == "" && jsonrpc.ID(frame.ID) == id {
				if frame.Error != nil {
					return nil
				}
				return frame.Result
			}
		}
		return nil
	}
}
