// Package codex adapts the Codex App Server.
package codex

import (
	"encoding/json"
	"regexp"
	"strings"

	"helico/internal/agents/jsonrpc"
)

// Initialize builds the App Server handshake request.
func Initialize() jsonrpc.Frame {
	return jsonrpc.Request("helico-init", "initialize", map[string]any{
		"clientInfo":   map[string]string{"name": "helico", "title": "helico", "version": "0.1.0"},
		"capabilities": map[string]bool{"experimentalApi": true, "requestAttestation": false},
	})
}

// ThreadOptions selects how the App Server opens a thread.
type ThreadOptions struct {
	CWD, ApprovalPolicy, Sandbox string
	Model, Resume, FromTurn      *string
	ChannelInstructions          string
	Instructions                 []string
	Config                       map[string]any
}

// ThreadRequest builds a start, resume, or fork request from the selected thread.
func ThreadRequest(id string, options ThreadOptions) jsonrpc.Frame {
	params := map[string]any{"cwd": options.CWD, "approvalPolicy": options.ApprovalPolicy, "sandbox": options.Sandbox}
	if options.Model != nil {
		params["model"] = options.Model
	}
	if len(options.Config) != 0 {
		params["config"] = options.Config
	}
	method := "thread/start"
	if options.Resume != nil {
		method = "thread/resume"
		params["threadId"], params["excludeTurns"] = *options.Resume, true
		if options.FromTurn != nil {
			method = "thread/fork"
			params["lastTurnId"] = *options.FromTurn
		}
	}
	if options.ChannelInstructions != "" {
		params["approvalPolicy"], params["sandbox"] = "never", "read-only"
		params["baseInstructions"], params["developerInstructions"] = options.ChannelInstructions, ""
		if options.Resume == nil {
			params["environments"] = []any{}
		}
	} else if len(options.Instructions) > 0 {
		params["developerInstructions"] = strings.Join(options.Instructions, "\n\n")
	}
	return jsonrpc.Request(id, method, params)
}

// Event contains the App Server fields consumed by Helico.
type Event struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
	ItemID   string `json:"itemId"`
	MCPConfirmation
	Delta     string
	Command   string
	Reason    *string
	RequestID json.RawMessage
	Thread    struct{ ID string }
	Turn      struct {
		ID         string
		Status     string
		Error      *jsonrpc.Error
		DurationMs *int64
	}
	Item struct {
		ID               string
		Type             string
		Text             string
		Command          string
		Status           string
		AggregatedOutput *string
		ExitCode         *int
		ProcessID        string
		Changes          []FileChange
		MCPCall
	}
	AvailableDecisions []json.RawMessage
	Error              *jsonrpc.Error
	WillRetry          bool
}

// MCPCall carries the page tool and its result in item/started and item/completed.
type MCPCall struct {
	Server, Tool string
	Arguments    json.RawMessage
	Result       struct {
		Content           json.RawMessage
		StructuredContent json.RawMessage
	}
	Error *struct{ Message string }
}

type MCPConfirmation struct {
	ServerName, Mode, Message string
	Meta                      struct {
		Kind    string          `json:"codex_approval_kind"`
		Tool    string          `json:"tool_name"`
		Params  json.RawMessage `json:"tool_params"`
		Persist []string
	} `json:"_meta"`
	RequestedSchema struct {
		Type       string
		Properties map[string]json.RawMessage
		Required   []string
	}
}

func (request MCPConfirmation) IsToolApproval() bool {
	return request.Meta.Kind == "mcp_tool_call" && request.ServerName != "" && request.Meta.Tool != "" &&
		(request.Mode == "form" || request.Mode == "openai/form" || request.Mode == "openaiForm") &&
		request.RequestedSchema.Type == "object" && len(request.RequestedSchema.Properties) == 0 && len(request.RequestedSchema.Required) == 0
}

type MCPApprovalReply struct {
	Action  string            `json:"action"`
	Content map[string]any    `json:"content"`
	Meta    map[string]string `json:"_meta"`
}

func MCPApprovalResponse(decision string) MCPApprovalReply {
	if decision != "allow" && decision != "allowForSession" {
		return MCPApprovalReply{Action: "decline"}
	}
	reply := MCPApprovalReply{Action: "accept", Content: map[string]any{}}
	if decision == "allowForSession" {
		reply.Meta = map[string]string{"persist": "session"}
	}
	return reply
}

// DecodeEvent decodes App Server parameters or a turn response.
func DecodeEvent(raw json.RawMessage) (Event, error) {
	var event Event
	err := json.Unmarshal(raw, &event)
	return event, err
}

func (event Event) RetryingResponseStream() bool {
	if !event.WillRetry || event.Error == nil {
		return false
	}
	var info struct {
		ResponseStreamDisconnected *struct{} `json:"responseStreamDisconnected"`
	}
	return json.Unmarshal(event.Error.Info, &info) == nil && info.ResponseStreamDisconnected != nil
}

// FileChange describes one path reported in a file-change event.
type FileChange struct {
	Path string
	Kind struct{ Type string }
	Diff string
}

// TurnParams contains the input and policy fields used to replay a turn.
type TurnParams struct {
	Input             []struct{ Type, Text string }
	ApprovalPolicy    string
	SandboxPolicy     struct{ Type string }
	CollaborationMode *struct{ Mode string }
}

// Text joins the text items sent at the start of a turn.
func (p TurnParams) Text() string {
	parts := make([]string, 0, len(p.Input))
	for _, input := range p.Input {
		if input.Type == "text" {
			parts = append(parts, input.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// ToolStatus maps a command or file-change status to a conversation item status.
func ToolStatus(complete bool, status string, code *int) string {
	switch {
	case !complete || status == "inProgress":
		return "running"
	case status == "declined":
		return "denied"
	case status == "failed" || code != nil && *code != 0:
		return "failed"
	default:
		return "done"
	}
}

var wrappedPosixCommand = regexp.MustCompile(`^(?:[^ ]*/)?(?:sh|bash|zsh|fish|dash|ksh) -l?c '([^']*)'$`)

// DisplayCommand returns the command shown for a simple shell wrapper.
func DisplayCommand(command string) string {
	if parts := wrappedPosixCommand.FindStringSubmatch(command); len(parts) > 0 {
		return parts[1]
	}
	return command
}

var patchHeader = regexp.MustCompile(`(?m)^(?:@@|---|\+\+\+)`)

// Patch returns the change kind and a unified patch or line-prefixed content.
func (change FileChange) Patch() (kind, patch string) {
	kind, patch = change.Kind.Type, change.Diff
	if kind != "add" && kind != "delete" {
		kind = "update"
	} else if patch != "" && !patchHeader.MatchString(patch) {
		sign := "+"
		if kind == "delete" {
			sign = "-"
		}
		patch = sign + strings.ReplaceAll(strings.TrimSuffix(patch, "\n"), "\n", "\n"+sign)
	}
	return kind, patch
}
