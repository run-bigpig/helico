package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	"helico/internal/mcp"
)

func (s *Server) mcpCall(ctx context.Context, method string, params json.RawMessage) (any, error) {
	config := s.mcpServers
	if method == "mcpServers.list" || method == "mcpServers.importable" {
		if err := validateEmptyObjectParams(params); err != nil {
			return nil, err
		}
		if method == "mcpServers.list" {
			return config.List()
		}
		return config.Importable(ctx, s.home)
	}
	var issues taskParamIssues
	fields := issues.params(params)
	if fields == nil {
		return nil, issues.err()
	}
	switch method {
	case "mcpServers.probe":
		name := issues.mcpName(fields["name"], []any{"name"})
		if err := issues.err(); err != nil {
			return nil, err
		}
		server, err := config.Resolve(ctx, name)
		if err != nil {
			return nil, err
		}
		binary, err := os.Executable()
		if err != nil {
			return nil, err
		}
		return mcp.Probe(ctx, filepath.Dir(binary), s.dataHome, server), nil
	}
	s.mcpWrites.Lock()
	defer s.mcpWrites.Unlock()
	switch method {
	case "mcpServers.save":
		input, err := parseMCPServerInput(fields)
		if err != nil {
			return nil, err
		}
		return config.Save(ctx, input)
	case "mcpServers.setEnabled":
		name := issues.mcpName(fields["name"], []any{"name"})
		enabled := issues.boolean(fields["enabled"], []any{"enabled"})
		if err := issues.err(); err != nil {
			return nil, err
		}
		return config.SetEnabled(ctx, name, *enabled)
	case "mcpServers.remove":
		name := issues.mcpName(fields["name"], []any{"name"})
		if err := issues.err(); err != nil {
			return nil, err
		}
		return terminalOK, config.Remove(ctx, name)
	case "mcpServers.import":
		items, agents, err := parseMCPImport(fields)
		if err != nil {
			return nil, err
		}
		return config.Import(ctx, s.home, items, agents)
	}
	return nil, nil
}
