package mcp

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"helico/internal/protocol"
)

type ProbeTool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type ProbeResult struct {
	OK     bool        `json:"ok"`
	Tools  []ProbeTool `json:"tools"`
	Error  *string     `json:"error"`
	Stderr *string     `json:"stderr"`
	At     int64       `json:"at"`
}

type tailOutput struct {
	mu   sync.Mutex
	data string
}

func (output *tailOutput) Write(data []byte) (int, error) {
	output.mu.Lock()
	defer output.mu.Unlock()
	output.data += string(data)
	if len(output.data) > 2000 {
		output.data = output.data[len(output.data)-2000:]
	}
	return len(data), nil
}

func (output *tailOutput) text() string {
	output.mu.Lock()
	defer output.mu.Unlock()
	return strings.TrimSpace(strings.ToValidUTF8(output.data, "�"))
}

type commandTransport struct {
	*sdk.CommandTransport
	scope *processScope
}

func (transport commandTransport) Connect(ctx context.Context) (sdk.Connection, error) {
	connection, err := transport.CommandTransport.Connect(ctx)
	if err != nil {
		return nil, err
	}
	if err := transport.scope.started(); err != nil {
		transport.scope.kill()
		_ = connection.Close()
		return nil, err
	}
	return connection, nil
}

func Probe(ctx context.Context, installDir, dataHome string, server ResolvedServer) ProbeResult {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	output := &tailOutput{}
	tools, err := probeTransport(ctx, installDir, dataHome, server, output)
	result := ProbeResult{OK: err == nil, Tools: list(tools), At: time.Now().UnixMilli()}
	if log := redactProbeText(output.text(), server); log != "" {
		result.Stderr = &log
	}
	if err != nil {
		message := redactProbeText(err.Error(), server)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			message = "60 秒内没有回应"
		}
		result.Error = &message
	}
	return result
}

func probeTransport(ctx context.Context, installDir, dataHome string, server ResolvedServer, output *tailOutput) ([]ProbeTool, error) {
	var transport sdk.Transport
	switch server.Type {
	case "stdio":
		config := server.Command
		if config.Cwd == "" {
			config.Cwd, _ = os.UserHomeDir()
		}
		cmd, err := Command(ctx, installDir, dataHome, config)
		if err != nil {
			return nil, err
		}
		cmd.Stderr = output
		scope, err := prepareProcess(cmd)
		if err != nil {
			return nil, err
		}
		defer scope.close()
		transport = commandTransport{&sdk.CommandTransport{Command: cmd, TerminateDuration: time.Second}, scope}
	case "http":
		client, err := mcpHTTPClient(server)
		if err != nil {
			return nil, err
		}
		transport = &sdk.StreamableClientTransport{Endpoint: server.URL, HTTPClient: client, DisableStandaloneSSE: true, MaxRetries: -1}
	default:
		return nil, errors.New("unknown MCP transport")
	}
	client := sdk.NewClient(&sdk.Implementation{Name: "helico", Version: "1"}, nil)
	session, err := client.Connect(ctx, transport, &sdk.ClientSessionOptions{ProtocolVersion: "2025-06-18"})
	if err != nil {
		return nil, err
	}
	defer session.Close()
	tools := []ProbeTool{}
	var cursor string
	for page := 0; page < 20; page++ {
		result, err := session.ListTools(ctx, &sdk.ListToolsParams{Cursor: cursor})
		if err != nil {
			return nil, err
		}
		for _, tool := range result.Tools {
			if tool != nil {
				tools = append(tools, ProbeTool{Name: tool.Name, Description: protocol.ClipText(tool.Description, 500)})
			}
		}
		if result.NextCursor == "" {
			break
		}
		cursor = result.NextCursor
	}
	return tools, nil
}

func redactProbeText(text string, server ResolvedServer) string {
	for _, secrets := range []map[string]string{server.Command.Env, server.Headers} {
		for _, value := range secrets {
			if value != "" {
				text = strings.ReplaceAll(text, value, "[redacted]")
			}
		}
	}
	return text
}
