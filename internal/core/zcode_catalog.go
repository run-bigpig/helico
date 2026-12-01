package core

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/agents/cli"
	"helico/internal/agents/jsonrpc"
)

func zcodeCommand(launcher string, paths []string) (string, []string) {
	return cli.ExternalNode(launcher, paths, filepath.Join("zcode-app-cli", "bin", "zcode.js"))
}

func zcodeSignedIn(home string) bool {
	dir := filepath.Join(home, ".zcode", "v2")
	providers := strings.TrimSpace(os.Getenv("ZCODE_PERSONAL_PROVIDER_CONFIG_FILE"))
	if providers == "" {
		providers = filepath.Join(dir, "provider_config.json")
	}
	for _, path := range []string{providers, filepath.Join(dir, "credentials.json")} {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return true
		}
	}
	return false
}

func (s *Server) readZCodeCatalog(ctx context.Context) *chatCatalog {
	paths := filepath.SplitList(os.Getenv("PATH"))
	program, args := zcodeCommand(cli.Find("zcode", paths), paths)
	if program == "" {
		return nil
	}
	dir := filepath.Join(s.dataHome, "sessions", "zcode-catalog")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil
	}
	return withCatalogProbe(ctx, dir, program, append(args, "app-server", "--stdio"), nil, 45*time.Second,
		func(writer *json.Encoder, reader *bufio.Scanner) *chatCatalog {
			// session/read in CLI 3.16.2 returns only the selected model.
			create := jsonrpc.Request("zcode-create", "session/create", map[string]any{
				"workspace": zcodeWorkspace(dir), "mode": "build", "persistence": "deferred",
			})
			return zcodeReadModels(zcodeCatalogCall(writer, reader, create))
		})
}

func zcodeWorkspace(dir string) map[string]string {
	return map[string]string{"workspaceKey": dir, "workspacePath": dir}
}

func zcodeCommandFrame(id string, sessionID *string, method string, payload any) jsonrpc.Frame {
	return zcodeVersionedCommand(id, sessionID, method, payload, nil)
}

func zcodeVersionedCommand(id string, sessionID *string, method string, payload any, revision *int64) jsonrpc.Frame {
	params := zcodeCommandParams(sessionID, method, payload)
	if revision != nil {
		params["baseRevision"] = *revision
	}
	return jsonrpc.Request(id, "v4/command", params)
}

func zcodeCommandParams(sessionID *string, method string, payload any) map[string]any {
	params := map[string]any{
		"commandId": uuid.NewString(), "clientId": "helico", "sessionId": sessionID,
		"type": method, "payload": payload, "issuedAt": time.Now().UnixMilli(),
	}
	return params
}

func zcodeCatalogCall(writer *json.Encoder, reader *bufio.Scanner, request jsonrpc.Frame) json.RawMessage {
	if writer.Encode(request) != nil {
		return nil
	}
	for reader.Scan() {
		var frame jsonrpc.Frame
		if json.Unmarshal(reader.Bytes(), &frame) != nil || frame.ID == nil {
			continue
		}
		if frame.Method == "" {
			if string(frame.ID) == string(request.ID) {
				return frame.Result
			}
			continue
		}
		reply := jsonrpc.Frame{ID: frame.ID}
		if frame.Method == "session/requestRuntimePreferences" {
			reply.Result = zcodeRuntimePreferences(nil)
		} else {
			reply.Error = &jsonrpc.Error{Code: -32601, Message: "helico does not handle " + frame.Method}
		}
		if writer.Encode(reply) != nil {
			return nil
		}
	}
	return nil
}

func zcodeRuntimePreferences(directories []string) json.RawMessage {
	if directories == nil {
		directories = []string{}
	}
	return encodeJSON(map[string]any{
		"additionalDirectories": directories, "toolSearchMode": "off", "memoryEnabled": false,
		"nativeSearchEnhancementsEnabled": false, "askUserQuestionAutoResolutionEnabled": false,
	})
}

type zcodeModelRef struct{ ProviderID, ModelID string }

func zcodeReadModels(raw json.RawMessage) *chatCatalog {
	var result struct {
		Settings struct {
			Model struct {
				Current   zcodeModelRef
				Available []struct {
					Ref                  zcodeModelRef
					Label, ProviderLabel string
					Reasoning            struct {
						Levels       []struct{ Value string }
						DefaultLevel string
					}
					Properties struct {
						InputFormat struct{ SupportsImage bool }
					}
				}
			}
		}
	}
	if json.Unmarshal(raw, &result) != nil {
		return nil
	}
	settings := result.Settings.Model
	models := make([]chatModel, 0, len(settings.Available))
	for _, entry := range settings.Available {
		if entry.Ref.ModelID == "" || entry.Ref.ProviderID == "" {
			continue
		}
		label := entry.Label
		if label == "" {
			label = entry.Ref.ModelID
		}
		if entry.ProviderLabel != "" {
			label = entry.ProviderLabel + " · " + label
		}
		model := chatModel{ID: entry.Ref.ProviderID + "/" + entry.Ref.ModelID, Label: label, Efforts: []string{},
			IsDefault: entry.Ref == settings.Current, AutoMode: true, DefaultEffort: entry.Reasoning.DefaultLevel,
			ImageInput: entry.Properties.InputFormat.SupportsImage}
		for _, level := range entry.Reasoning.Levels {
			if level.Value != "" {
				model.Efforts = append(model.Efforts, level.Value)
			}
		}
		models = append(models, model)
	}
	if len(models) == 0 {
		return nil
	}
	return &chatCatalog{Models: models}
}
