package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"helico/internal/protocol"
)

type ImportItem struct {
	Source string `json:"source"`
	Name   string `json:"name"`
	As     string `json:"as"`
}

type ImportCandidate struct {
	Source        string    `json:"source"`
	Name          string    `json:"name"`
	SuggestedName *string   `json:"suggestedName"`
	Transport     Transport `json:"transport"`
	Problem       *string   `json:"problem"`
}

type nativeMCP struct {
	candidate ImportCandidate
	secrets   map[string]string
}

const environmentTokenImport = "令牌从环境变量读取，请在 helico 里手动添加"

type nativeEntry struct {
	Type              string
	Command           string
	Arguments         []string `json:"args"`
	Cwd               *string
	Env               map[string]string
	URL               string
	HTTPURL           string
	ServerURL         string
	Headers           map[string]string
	Disabled          bool
	Enabled           *bool
	BearerTokenEnvVar string
	envKeys           []string
	headerKeys        []string
}

func envOr(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

func readNativeConfig(path string) (message, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 4*1024*1024))
	return decodeMessage(data), err
}

// JSON configuration shown by clients follows JSON.parse and Object.keys order.
func nativeObjectKeys(raw json.RawMessage) []string {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil
	}
	var indexes []uint64
	var names []string
	seen := make(map[string]bool)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil
		}
		name, ok := token.(string)
		var value json.RawMessage
		if !ok || decoder.Decode(&value) != nil {
			return nil
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		if index, err := strconv.ParseUint(name, 10, 32); err == nil && index < 1<<32-1 && strconv.FormatUint(index, 10) == name {
			indexes = append(indexes, index)
		} else {
			names = append(names, name)
		}
	}
	slices.Sort(indexes)
	keys := make([]string, 0, len(indexes)+len(names))
	for _, index := range indexes {
		keys = append(keys, strconv.FormatUint(index, 10))
	}
	return append(keys, names...)
}

func jsonNativeMCP(source, path string, nested bool) []nativeMCP {
	root, _ := readNativeConfig(path)
	raw := root["mcpServers"]
	if nested {
		raw = decodeMessage(root["mcp"])["servers"]
	}
	servers := decodeMessage(raw)
	result := []nativeMCP{}
	for _, name := range nativeObjectKeys(raw) {
		fields := decodeMessage(servers[name])
		var config nativeEntry
		if fields == nil || json.Unmarshal(servers[name], &config) != nil {
			result = append(result, unsupportedNativeMCP(source, name, "读不懂这一项"))
			continue
		}
		if config.Disabled || config.Enabled != nil && !*config.Enabled {
			continue
		}
		config.envKeys = nativeObjectKeys(fields["env"])
		config.headerKeys = nativeObjectKeys(fields["headers"])
		result = append(result, importNativeEntry(source, name, config))
	}
	return result
}

func unsupportedNativeMCP(source, name, problem string) nativeMCP {
	return nativeMCP{candidate: ImportCandidate{Source: source, Name: name, Transport: Transport{Type: "stdio"}, Problem: &problem}}
}

func importNativeEntry(source, name string, entry nativeEntry) nativeMCP {
	if entry.BearerTokenEnvVar != "" {
		return unsupportedNativeMCP(source, name, environmentTokenImport)
	}
	if entry.Type == "sse" {
		return unsupportedNativeMCP(source, name, "不支持 SSE 传输")
	}
	var transport Transport
	var secrets map[string]string
	var pattern *regexp.Regexp
	if entry.Command != "" {
		secrets, pattern = entry.Env, envName
		transport = Transport{Type: "stdio", Command: entry.Command, Args: list(entry.Arguments), Cwd: entry.Cwd,
			EnvKeys: entry.envKeys}
	} else {
		address := entry.HTTPURL
		if address == "" {
			address = entry.URL
		}
		if address == "" {
			address = entry.ServerURL
		}
		if address == "" {
			return unsupportedNativeMCP(source, name, "既没有命令也没有地址")
		}
		secrets, pattern = entry.Headers, headerName
		transport = Transport{Type: "http", URL: address, HeaderKeys: entry.headerKeys}
	}
	if len(secrets) != 0 && len(transport.EnvKeys) == 0 && len(transport.HeaderKeys) == 0 {
		keys := slices.Sorted(maps.Keys(secrets))
		if transport.Type == "stdio" {
			transport.EnvKeys = keys
		} else {
			transport.HeaderKeys = keys
		}
	}
	found := nativeMCP{candidate: ImportCandidate{Source: source, Name: name, Transport: transport}, secrets: secrets}
	for key := range secrets {
		if !pattern.MatchString(key) {
			problem := key + " 不是有效的凭据键"
			found.candidate.Problem = &problem
			break
		}
	}
	return found
}

func readCodexMCP(ctx context.Context, home string) []nativeMCP {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd, err := Command(ctx, "", home, CommandConfig{Command: "codex", Args: []string{"mcp", "list", "--json"}, Cwd: home})
	if err != nil {
		return nil
	}
	scope, err := prepareProcess(cmd)
	if err != nil {
		return nil
	}
	defer scope.close()
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return nil
	}
	if err := scope.started(); err != nil {
		scope.kill()
		_ = cmd.Wait()
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(bufio.NewReader(stdout), 4*1024*1024+1))
	if len(data) > 4*1024*1024 {
		scope.kill()
	}
	if waitErr := cmd.Wait(); err != nil || waitErr != nil || len(data) > 4*1024*1024 {
		return nil
	}
	var entries []struct {
		Name      string
		Enabled   *bool
		Transport json.RawMessage
	}
	if json.Unmarshal(data, &entries) != nil {
		return nil
	}
	codexHome := envOr("CODEX_HOME", filepath.Join(home, ".codex"))
	result := []nativeMCP{}
	for _, entry := range entries {
		if entry.Name == "" || entry.Enabled != nil && !*entry.Enabled {
			continue
		}
		var config struct {
			nativeEntry
			HTTPHeaders   map[string]string `json:"http_headers"`
			EnvHeaders    map[string]string `json:"env_http_headers"`
			BearerFromEnv string            `json:"bearer_token_env_var"`
		}
		if json.Unmarshal(entry.Transport, &config) != nil || config.Type != "stdio" && config.Type != "streamable_http" {
			result = append(result, unsupportedNativeMCP("codex", entry.Name, "读不懂这一项"))
			continue
		}
		fields := decodeMessage(entry.Transport)
		if config.Type == "stdio" {
			if _, injected := config.Env["CODEX_HOME"]; injected || config.Cwd != nil && strings.HasPrefix(*config.Cwd, codexHome) {
				continue
			}
			config.envKeys = nativeObjectKeys(fields["env"])
		} else {
			if config.BearerFromEnv != "" || len(config.EnvHeaders) > 0 {
				result = append(result, unsupportedNativeMCP("codex", entry.Name, environmentTokenImport))
				continue
			}
			config.Headers = config.HTTPHeaders
			config.headerKeys = nativeObjectKeys(fields["http_headers"])
		}
		result = append(result, importNativeEntry("codex", entry.Name, config.nativeEntry))
	}
	return result
}

func discoverMCP(ctx context.Context, home string) []nativeMCP {
	codex := make(chan []nativeMCP, 1)
	go func() { codex <- readCodexMCP(ctx, home) }()
	claude := jsonNativeMCP("claude", filepath.Join(envOr("CLAUDE_CONFIG_DIR", home), ".claude.json"), false)
	var found []nativeMCP
	for _, source := range []struct{ name, path string }{
		{"cursor", filepath.Join(home, ".cursor", "mcp.json")},
		{"antigravity", filepath.Join(envOr("GEMINI_HOME", filepath.Join(home, ".gemini")), "config", "mcp_config.json")},
		{"zcode", envOr("ZCODE_CLI_SETTINGS_FILE", filepath.Join(home, ".zcode", "cli", "config.json"))},
		{"kimi", filepath.Join(envOr("KIMI_CODE_HOME", filepath.Join(home, ".kimi-code")), "mcp.json")},
		{"gemini", filepath.Join(envOr("GEMINI_CLI_HOME", home), ".gemini", "settings.json")},
	} {
		found = append(found, jsonNativeMCP(source.name, source.path, source.name == "zcode")...)
	}
	codebuddy := envOr("CODEBUDDY_CONFIG_DIR", filepath.Join(home, ".codebuddy"))
	for _, path := range []string{filepath.Join(codebuddy, ".mcp.json"), filepath.Join(codebuddy, "mcp.json"), filepath.Join(home, ".codebuddy.json")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			found = append(found, jsonNativeMCP("codebuddy", path, false)...)
			break
		}
	}
	return append(append(claude, <-codex...), found...)
}

var unsuitableName = regexp.MustCompile(`[^a-z0-9_-]+`)

func importName(name string) string {
	slug := strings.TrimLeft(unsuitableName.ReplaceAllString(strings.ToLower(name), "-"), "-_")
	return strings.TrimRight(slug[:min(len(slug), 32)], "-_")
}

func (config *Configuration) Importable(ctx context.Context, home string) ([]ImportCandidate, error) {
	servers, err := config.List()
	if err != nil {
		return nil, err
	}
	result := []ImportCandidate{}
	for _, found := range discoverMCP(ctx, home) {
		candidate := found.candidate
		slug := importName(candidate.Name)
		if ValidServerName(slug) {
			if !slices.ContainsFunc(servers, func(server Server) bool { return server.Name == slug }) {
				candidate.SuggestedName = &slug
			}
		} else if candidate.Problem == nil {
			problem := "名字里没有能用的字母或数字"
			candidate.Problem = &problem
		}
		result = append(result, candidate)
	}
	return result, nil
}

func (config *Configuration) Import(ctx context.Context, home string, items []ImportItem, agents []string) ([]Server, error) {
	found := discoverMCP(ctx, home)
	result := make([]Server, 0, len(items))
	for _, item := range items {
		index := slices.IndexFunc(found, func(each nativeMCP) bool {
			return each.candidate.Name == item.Name && each.candidate.Source == item.Source
		})
		if index < 0 {
			return nil, protocol.Reject("mcp-import-gone", item.Name+" 已经不在 "+item.Source+" 的配置里了")
		}
		server := found[index]
		if server.candidate.Problem != nil {
			return nil, protocol.Reject("mcp-import-unsupported", item.Name+" 不能导入")
		}
		enabled := true
		input := ServerInput{Name: item.As, Enabled: &enabled, Agents: agents}
		transport := server.candidate.Transport
		input.Transport.Type, input.Transport.Command, input.Transport.Args, input.Transport.Cwd, input.Transport.URL =
			transport.Type, transport.Command, transport.Args, transport.Cwd, transport.URL
		keys := transport.HeaderKeys
		if transport.Type == "stdio" {
			keys = transport.EnvKeys
		}
		secrets := make([]SecretInput, 0, len(keys))
		for _, key := range keys {
			value := server.secrets[key]
			secrets = append(secrets, SecretInput{Key: key, Value: &value})
		}
		if transport.Type == "stdio" {
			input.Transport.Env = secrets
		} else {
			input.Transport.Headers = secrets
		}
		created, err := config.Save(ctx, input)
		if err != nil {
			return nil, err
		}
		result = append(result, created)
	}
	return result, nil
}
