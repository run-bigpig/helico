package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"helico/internal/privatejson"
	"helico/internal/protocol"
	"helico/internal/store"
)

const (
	ServerNamePattern = `^[a-z0-9][a-z0-9_-]{0,31}$`
	EnvNamePattern    = `^[A-Za-z_][A-Za-z0-9_]{0,127}$`
	HeaderNamePattern = `^[A-Za-z0-9-]{1,128}$`
)

var serverName = regexp.MustCompile(ServerNamePattern)
var envName = regexp.MustCompile(EnvNamePattern)
var headerName = regexp.MustCompile(HeaderNamePattern)

var agentKinds = []string{"claude", "codex", "cursor", "opencode", "pi", "dsh", "antigravity", "zcode", "kimi", "gemini", "codebuddy", "codearts"}

type Transport struct {
	Type       string
	Command    string
	Args       []string
	Cwd        *string
	EnvKeys    []string
	URL        string
	HeaderKeys []string
}

func (transport Transport) MarshalJSON() ([]byte, error) {
	if transport.Type == "stdio" {
		return json.Marshal(map[string]any{"type": transport.Type, "command": transport.Command, "args": list(transport.Args), "cwd": transport.Cwd, "envKeys": list(transport.EnvKeys)})
	}
	return json.Marshal(map[string]any{"type": transport.Type, "url": transport.URL, "headerKeys": list(transport.HeaderKeys)})
}

func list[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

type Server struct {
	Name      string    `json:"name"`
	Enabled   bool      `json:"enabled"`
	Agents    []string  `json:"agents"`
	Transport Transport `json:"transport"`
	CreatedAt int64     `json:"createdAt"`
	UpdatedAt int64     `json:"updatedAt"`
}

type SecretInput struct {
	Key   string
	Value *string
}

type ServerInput struct {
	Name         string
	PreviousName *string
	Enabled      *bool
	Agents       []string
	Transport    struct {
		Type    string
		Command string
		Args    []string
		Cwd     *string
		Env     []SecretInput
		URL     string
		Headers []SecretInput
	}
}

type ResolvedServer struct {
	Name    string
	Type    string
	Command CommandConfig
	URL     string
	Headers map[string]string
}

type Configuration struct {
	path        string
	credentials *store.Credentials
	changed     func([]Server)
}

type savedConfiguration struct {
	Version int      `json:"version"`
	Servers []Server `json:"servers"`
}

func NewConfiguration(home string, credentials *store.Credentials, changed func([]Server)) *Configuration {
	return &Configuration{path: filepath.Join(home, "mcp-servers.json"), credentials: credentials, changed: changed}
}

func (config *Configuration) lock(ctx context.Context) (*flock.Flock, error) {
	lock := flock.New(config.path + ".lock")
	ok, err := lock.TryLockContext(ctx, 20*time.Millisecond)
	if err != nil || !ok {
		_ = lock.Close()
		return nil, errors.Join(errors.New("MCP configuration is busy"), err)
	}
	return lock, nil
}

func (config *Configuration) List() ([]Server, error) {
	body, err := os.ReadFile(config.path)
	if errors.Is(err, os.ErrNotExist) {
		return []Server{}, nil
	}
	if err != nil {
		return nil, err
	}
	var saved savedConfiguration
	if json.Unmarshal(body, &saved) != nil || saved.Version != 1 || saved.Servers == nil {
		return nil, errors.New("invalid MCP server registry")
	}
	for i := range saved.Servers {
		saved.Servers[i].Agents = list(saved.Servers[i].Agents)
	}
	return saved.Servers, nil
}

func ValidServerName(name string) bool {
	return name != "helico" && serverName.MatchString(name)
}

func requireServer(servers []Server, name string) (int, error) {
	i := slices.IndexFunc(servers, func(server Server) bool { return server.Name == name })
	if i < 0 {
		return i, protocol.Reject("mcp-unknown", "没有这个 MCP 服务器")
	}
	return i, nil
}

func (config *Configuration) Resolve(ctx context.Context, name string) (ResolvedServer, error) {
	if !ValidServerName(name) {
		return ResolvedServer{}, protocol.Reject("mcp-unknown", "没有这个 MCP 服务器")
	}
	lock, err := config.lock(ctx)
	if err != nil {
		return ResolvedServer{}, err
	}
	defer lock.Close()
	servers, err := config.List()
	if err != nil {
		return ResolvedServer{}, err
	}
	i, err := requireServer(servers, name)
	if err != nil {
		return ResolvedServer{}, err
	}
	creds, err := config.credentials.Get("mcp", name)
	if err != nil {
		return ResolvedServer{}, err
	}
	pick := func(keys []string, prefix string) map[string]string {
		values := make(map[string]string, len(keys))
		if creds != nil {
			for _, key := range keys {
				if value, found := creds.Payload[prefix+key]; found {
					values[key] = value
				}
			}
		}
		return values
	}
	transport := servers[i].Transport
	result := ResolvedServer{Name: name, Type: transport.Type}
	switch transport.Type {
	case "stdio":
		if transport.Command == "" {
			return ResolvedServer{}, errors.New("MCP server has no command")
		}
		result.Command = CommandConfig{Command: transport.Command, Args: transport.Args, Env: pick(transport.EnvKeys, "env:")}
		if transport.Cwd != nil {
			result.Command.Cwd = *transport.Cwd
		}
	case "http":
		result.URL, err = secureEndpoint(transport.URL)
		if err != nil {
			return ResolvedServer{}, err
		}
		result.Headers = pick(transport.HeaderKeys, "header:")
	default:
		return ResolvedServer{}, errors.New("invalid MCP transport")
	}
	return result, nil
}

func (config *Configuration) Save(ctx context.Context, input ServerInput) (Server, error) {
	if !ValidServerName(input.Name) || input.Enabled == nil || input.Agents == nil ||
		input.PreviousName != nil && !ValidServerName(*input.PreviousName) {
		return Server{}, protocol.Reject("invalid-params", "invalid MCP server")
	}
	agents := []string{}
	for _, agent := range input.Agents {
		if !slices.Contains(agentKinds, agent) {
			return Server{}, protocol.Reject("invalid-params", "unknown MCP agent")
		}
		if !slices.Contains(agents, agent) {
			agents = append(agents, agent)
		}
	}
	lock, err := config.lock(ctx)
	if err != nil {
		return Server{}, err
	}
	defer lock.Close()
	servers, err := config.List()
	if err != nil {
		return Server{}, err
	}
	at := len(servers)
	now := time.Now().UnixMilli()
	created := now
	var previous *store.CredentialRecord
	if input.PreviousName != nil {
		at, err = requireServer(servers, *input.PreviousName)
		if err != nil {
			return Server{}, err
		}
		created = servers[at].CreatedAt
		previous, err = config.credentials.Get("mcp", *input.PreviousName)
		if err != nil {
			return Server{}, err
		}
	}
	for i, server := range servers {
		if i != at && server.Name == input.Name {
			return Server{}, protocol.Reject("mcp-name-taken", "已经有同名的 MCP 服务器")
		}
	}
	transport, secrets, err := makeTransport(input, previous)
	if err != nil {
		return Server{}, err
	}
	server := Server{Name: input.Name, Enabled: *input.Enabled, Agents: agents, Transport: transport, CreatedAt: created, UpdatedAt: now}
	if at == len(servers) {
		servers = append(servers, server)
	} else {
		servers[at] = server
	}
	original, err := config.credentials.Get("mcp", input.Name)
	if err != nil {
		return Server{}, err
	}
	var replacement *store.CredentialRecord
	if len(secrets) > 0 {
		replacement = &store.CredentialRecord{Credential: store.Credential{Kind: "mcp", Payload: secrets}, UpdatedAt: now}
	}
	if err := config.credentials.Set("mcp", input.Name, replacement); err != nil {
		return Server{}, err
	}
	if err := config.write(servers); err != nil {
		return Server{}, errors.Join(err, config.credentials.Set("mcp", input.Name, original))
	}
	if input.PreviousName != nil && *input.PreviousName != input.Name {
		return server, config.credentials.Set("mcp", *input.PreviousName, nil)
	}
	return server, nil
}

func makeTransport(input ServerInput, previous *store.CredentialRecord) (Transport, map[string]string, error) {
	given := input.Transport
	transport := Transport{Type: given.Type}
	secrets := map[string]string{}
	take := func(prefix string, keys []SecretInput, valid *regexp.Regexp) ([]string, error) {
		seen := make(map[string]bool, len(keys))
		names := make([]string, 0, len(keys))
		if keys == nil || len(keys) > 64 {
			return nil, protocol.Reject("invalid-params", "invalid MCP credential keys")
		}
		for _, entry := range keys {
			if !valid.MatchString(entry.Key) {
				return nil, protocol.Reject("invalid-params", "invalid MCP credential key")
			}
			uniquenessKey := entry.Key
			if prefix == "header:" || runtime.GOOS == "windows" && prefix == "env:" {
				uniquenessKey = strings.ToLower(uniquenessKey)
			}
			if seen[uniquenessKey] {
				return nil, protocol.Reject("mcp-duplicate-key", "同一个键填了两次")
			}
			seen[uniquenessKey] = true
			key := prefix + entry.Key
			value := entry.Value
			if value == nil && previous != nil {
				if saved, ok := previous.Payload[key]; ok {
					value = &saved
				}
			}
			if value == nil {
				return nil, protocol.Reject("mcp-secret-missing", entry.Key+" 还没有填值")
			}
			if protocol.ClipText(*value, 16384) != *value || strings.ContainsRune(*value, 0) ||
				prefix == "header:" && strings.ContainsAny(*value, "\r\n") {
				return nil, protocol.Reject("invalid-params", "invalid MCP credential value")
			}
			secrets[key] = *value
			names = append(names, entry.Key)
		}
		return names, nil
	}
	var err error
	switch given.Type {
	case "stdio":
		transport.Command = strings.TrimSpace(given.Command)
		if transport.Command == "" || protocol.ClipText(transport.Command, 4096) != transport.Command ||
			strings.ContainsRune(transport.Command, 0) || given.Args == nil || len(given.Args) > 64 {
			return transport, nil, protocol.Reject("invalid-params", "invalid MCP command")
		}
		for _, arg := range given.Args {
			if protocol.ClipText(arg, 4096) != arg || strings.ContainsRune(arg, 0) {
				return transport, nil, protocol.Reject("invalid-params", "invalid MCP command argument")
			}
		}
		transport.Args = given.Args
		if given.Cwd != nil {
			cwd := strings.TrimSpace(*given.Cwd)
			if cwd != "" {
				if !filepath.IsAbs(cwd) || protocol.ClipText(cwd, 4096) != cwd || strings.ContainsRune(cwd, 0) {
					return transport, nil, protocol.Reject("mcp-relative-cwd", "工作目录要写绝对路径")
				}
				transport.Cwd = &cwd
			}
		}
		transport.EnvKeys, err = take("env:", given.Env, envName)
	case "http":
		transport.URL, err = secureEndpoint(strings.TrimSpace(given.URL))
		if err == nil {
			transport.HeaderKeys, err = take("header:", given.Headers, headerName)
		}
	default:
		err = protocol.Reject("invalid-params", "invalid MCP transport")
	}
	return transport, secrets, err
}

func secureEndpoint(raw string) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" || protocol.ClipText(raw, 2048) != raw {
		return "", protocol.Reject("invalid-params", "invalid MCP endpoint")
	}
	host := parsed.Hostname()
	if parsed.Scheme != "https" && !(parsed.Scheme == "http" && (host == "localhost" || host == "127.0.0.1" || host == "::1")) {
		return "", protocol.Reject("mcp-insecure-url", "远程服务器只接受 https://，http:// 只能连本机")
	}
	if parsed.Path == "" {
		parsed.Path = "/"
	}
	return parsed.String(), nil
}

func (config *Configuration) SetEnabled(ctx context.Context, name string, enabled bool) (Server, error) {
	lock, err := config.lock(ctx)
	if err != nil {
		return Server{}, err
	}
	defer lock.Close()
	servers, err := config.List()
	if err != nil {
		return Server{}, err
	}
	i, err := requireServer(servers, name)
	if err != nil {
		return Server{}, err
	}
	servers[i].Enabled, servers[i].UpdatedAt = enabled, time.Now().UnixMilli()
	return servers[i], config.write(servers)
}

func (config *Configuration) Remove(ctx context.Context, name string) error {
	lock, err := config.lock(ctx)
	if err != nil {
		return err
	}
	defer lock.Close()
	servers, err := config.List()
	if err != nil {
		return err
	}
	i, err := requireServer(servers, name)
	if err != nil {
		return err
	}
	if err := config.write(slices.Delete(servers, i, i+1)); err != nil {
		return err
	}
	return config.credentials.Set("mcp", name, nil)
}

func (config *Configuration) write(servers []Server) error {
	if err := privatejson.Write(config.path, savedConfiguration{Version: 1, Servers: servers}); err != nil {
		return err
	}
	if config.changed != nil {
		config.changed(servers)
	}
	return nil
}
