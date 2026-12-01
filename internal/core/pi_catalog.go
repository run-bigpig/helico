package core

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"

	"helico/internal/agents/cli"
)

var minimumPi = semver.New(0, 99, 0, "", "")
var minimumPiBuiltinMCP = semver.New(1, 3, 0, "", "")
var piThinkingLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

func piCLI(launcher string, paths []string) (string, []string) {
	return cli.ExternalNode(launcher, paths, filepath.Join("@earendil-works", "pi-coding-agent", "dist", "bundle", "cli.js"))
}

func probePiVersion(ctx context.Context, program, home string, args []string) cli.Check {
	cli, printed := cli.RunVersion(ctx, program, home, map[string]string{"PI_SKIP_VERSION_CHECK": "1", "PI_OFFLINE": "1"}, 30*time.Second, args...)
	if version, err := semver.StrictNewVersion(strings.TrimSpace(printed)); err == nil {
		cli.Version = optionalText(version.String())
	}
	return cli
}

func piCompatible(version string) bool {
	return piAtLeast(version, minimumPi)
}

func piAtLeast(version string, minimum *semver.Version) bool {
	parsed, err := semver.StrictNewVersion(version)
	return err == nil && !parsed.LessThan(minimum)
}

func (s *Server) readPiCatalog(ctx context.Context) *chatCatalog {
	paths := filepath.SplitList(os.Getenv("PATH"))
	program, args := piCLI(cli.Find("pi", paths), paths)
	if program == "" || !piCompatible(derefText(probePiVersion(ctx, program, s.home, args).Version)) {
		return nil
	}
	dir := filepath.Join(s.dataHome, "sessions", "pi-catalog")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil
	}
	args = append(args, "--mode", "rpc", "--no-session", "--no-extensions", "--no-approve")
	return withCatalogProbe(ctx, dir, program, args, map[string]string{"PI_SKIP_VERSION_CHECK": "1"}, 30*time.Second,
		func(writer *json.Encoder, reader *bufio.Scanner) *chatCatalog {
			var state struct{ Model piCatalogModel }
			_ = json.Unmarshal(piCatalogCall(writer, reader, "pi-state", "get_state"), &state)
			return piReadModels(piCatalogCall(writer, reader, "pi-models", "get_available_models"), state.Model)
		})
}

func piCatalogCall(writer *json.Encoder, reader *bufio.Scanner, id, command string) json.RawMessage {
	if writer.Encode(map[string]string{"id": id, "type": command}) != nil {
		return nil
	}
	for reader.Scan() {
		var reply struct {
			Type, ID string
			Success  bool
			Data     json.RawMessage
		}
		if json.Unmarshal(reader.Bytes(), &reply) == nil && reply.Type == "response" && reply.ID == id {
			if reply.Success {
				return reply.Data
			}
			return nil
		}
	}
	return nil
}

type piCatalogModel struct {
	ID, Provider, Name string
	Input              []string
	Reasoning          bool
	ThinkingLevelMap   map[string]*string
}

func piModelID(model piCatalogModel) string {
	if model.ID == "" || model.Provider == "" {
		return ""
	}
	return model.Provider + "/" + model.ID
}

func piReadModels(raw json.RawMessage, selected piCatalogModel) *chatCatalog {
	var result struct{ Models []piCatalogModel }
	if json.Unmarshal(raw, &result) != nil {
		return nil
	}
	models := make([]chatModel, 0, len(result.Models))
	for _, entry := range result.Models {
		if entry.ID == "" || entry.Provider == "" || entry.Provider == "unknown" {
			continue
		}
		id := entry.Provider + "/" + entry.ID
		model := chatModel{ID: id, Label: entry.Name, Description: optionalText(entry.Provider), Efforts: []string{},
			IsDefault: entry.ID == selected.ID && entry.Provider == selected.Provider}
		if model.Label == "" {
			model.Label = id
		}
		if entry.Reasoning {
			for _, level := range piThinkingLevels {
				mapped, hasMapping := entry.ThinkingLevelMap[level]
				if hasMapping && mapped != nil || !hasMapping && level != "xhigh" && level != "max" {
					model.Efforts = append(model.Efforts, level)
				}
			}
		}
		models = append(models, model)
	}
	if len(models) == 0 {
		return nil
	}
	return &chatCatalog{Models: models}
}
