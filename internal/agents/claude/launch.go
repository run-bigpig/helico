package claude

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// SessionOptions selects the model and session for a Claude Code process.
type SessionOptions struct {
	Model, Effort, Resume *string
	Fork                  *Fork
}

// Fork identifies the message to resume from and the ID for the new session.
type Fork struct {
	At, SessionID string
}

// KnowledgeDirectory identifies an optional reference directory and its access mode.
type KnowledgeDirectory struct {
	Path  string
	Write bool
}

// LaunchOptions contains the policy and resources resolved for a Claude Code launch.
type LaunchOptions struct {
	SessionOptions
	Mode         string
	AllowBypass  bool
	PlanOnly     bool
	ReadOnly     bool
	CWD          string
	Projects     []string
	References   []string
	Readable     []string
	Knowledge    *KnowledgeDirectory
	Skills       string
	Instructions []string
	MCPConfig    json.RawMessage
	MCPReadTools []string
	Chrome       *bool
}

// StreamArgs returns the common bidirectional stream flags.
func StreamArgs() []string {
	return []string{
		"-p", "--verbose", "--output-format", "stream-json", "--input-format", "stream-json",
		"--include-partial-messages", "--permission-prompt-tool", "stdio",
	}
}

func (session SessionOptions) appendTo(args []string) []string {
	if session.Model != nil {
		args = append(args, "--model", *session.Model)
	}
	if session.Effort != nil {
		args = append(args, "--effort", *session.Effort)
	}
	if session.Resume == nil {
		return append(args, "--session-id", uuid.NewString())
	}
	args = append(args, "--resume", *session.Resume)
	if session.Fork != nil {
		args = append(args, "--resume-session-at", session.Fork.At, "--fork-session", "--session-id", session.Fork.SessionID)
	}
	return args
}

// ChannelArgs builds the restricted stream launch flags for a channel conversation.
func ChannelArgs(session SessionOptions, prompt string, allowed []string, config json.RawMessage) []string {
	args := append(StreamArgs(), "--permission-mode", "manual", "--restricted", "--tools", "",
		"--strict-mcp-config", "--setting-sources", "", "--disable-slash-commands", "--no-chrome")
	args = session.appendTo(args)
	return append(args, "--system-prompt", prompt, "--allowedTools", strings.Join(allowed, ","),
		"--mcp-config", string(config))
}

// Args builds launch arguments from the resolved workspace resources and approval policy.
func Args(options LaunchOptions) []string {
	mode := options.Mode
	if mode == "default" {
		mode = "manual"
	}
	args := append(StreamArgs(), "--permission-mode", mode)
	if options.AllowBypass && !options.PlanOnly && !options.ReadOnly {
		args = append(args, "--allow-dangerously-skip-permissions")
	}
	args = options.SessionOptions.appendTo(args)
	var reads, denials []string
	if options.PlanOnly || options.ReadOnly {
		reads = append(reads, "Bash(git log:*)", "Bash(git diff:*)", "Bash(git show:*)")
	}
	if options.ReadOnly {
		reads = append(reads, "Read", "Glob", "Grep")
	}
	for _, file := range options.Readable {
		if path, ok := RulePath(file); ok {
			reads = append(reads, "Read(/"+path+")")
		}
	}
	fenced := slices.Clone(options.References)
	if options.PlanOnly || options.ReadOnly {
		fenced = append(fenced, options.CWD)
		fenced = append(fenced, options.Projects...)
	}
	for _, dir := range options.References {
		if path, ok := RulePath(dir); ok {
			reads = append(reads, "Read(/"+strings.TrimRight(path, "/")+"/**)")
		}
	}
	if base := options.Knowledge; base != nil {
		if path, ok := RulePath(base.Path); ok {
			reads = append(reads, "Read(/"+strings.TrimRight(path, "/")+"/**)")
		}
		if base.Write {
			args = append(args, "--add-dir", base.Path)
		} else {
			fenced = append(fenced, base.Path)
		}
	}
	for _, dir := range fenced {
		if path, ok := RulePath(dir); ok {
			denials = append(denials, "Edit(/"+strings.TrimRight(path, "/")+"/**)")
		}
	}
	if len(options.Projects) > 1 {
		for _, dir := range options.Projects[1:] {
			args = append(args, "--add-dir", dir)
		}
	}
	if options.Skills != "" {
		args = append(args, "--plugin-dir", options.Skills)
	}
	if len(options.Instructions) > 0 {
		args = append(args, "--append-system-prompt", strings.Join(options.Instructions, "\n\n"))
	}
	if len(options.MCPConfig) > 0 {
		args = append(args, "--mcp-config", string(options.MCPConfig))
		reads = append(reads, options.MCPReadTools...)
	}
	if len(denials) > 0 {
		args = append(args, "--disallowedTools", strings.Join(denials, ","))
	}
	if len(reads) > 0 {
		args = append(args, "--allowedTools", strings.Join(reads, ","))
	}
	if options.Chrome != nil {
		if *options.Chrome {
			args = append(args, "--chrome")
		} else {
			args = append(args, "--no-chrome")
		}
	}
	return args
}

// RulePath normalizes a path for Claude's absolute-path tool rules.
func RulePath(dir string) (string, bool) {
	path := filepath.ToSlash(dir)
	if strings.ContainsAny(path, ",()*?[]") {
		return "", false
	}
	if len(path) >= 3 && path[1:3] == ":/" {
		path = "/" + strings.ToLower(path[:1]) + path[2:]
	}
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return "", false
	}
	return path, true
}

// BashSuggestions returns a permission suggestion for a recognized Git command.
func BashSuggestions(command string) []json.RawMessage {
	fields := strings.Fields(command)
	if len(fields) < 2 || fields[0] != "git" ||
		!slices.Contains([]string{"status", "log", "show", "diff", "fetch"}, fields[1]) ||
		strings.ContainsAny(command, "\r\n;&|<>`$(){}'\"\\") {
		return nil
	}
	return []json.RawMessage{encodeJSON(map[string]any{
		"type": "addRules", "behavior": "allow", "destination": "localSettings",
		"rules": []map[string]string{{"toolName": "Bash", "ruleContent": strings.Join(fields[:2], " ") + " *"}},
	})}
}
