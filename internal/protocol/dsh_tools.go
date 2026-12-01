package protocol

import (
	"encoding/json"
	"strings"
)

type DSHQuestion struct {
	ID          string              `json:"id"`
	Header      string              `json:"header"`
	Question    string              `json:"question"`
	Options     []DSHQuestionOption `json:"options"`
	MultiSelect bool                `json:"multiSelect"`
}

type DSHQuestionOption struct {
	ID          string  `json:"id,omitempty"`
	Label       string  `json:"label"`
	Description *string `json:"description"`
}

type DSHInteraction struct {
	RequestID string         `json:"requestId"`
	Questions []DSHQuestion  `json:"questions,omitempty"`
	Plan      string         `json:"plan,omitempty"`
	File      *DSHFileChange `json:"file,omitempty"`
	MCP       *DSHMCPCall    `json:"mcp,omitempty"`
	Command   *DSHCommand    `json:"command,omitempty"`
	Cancel    bool           `json:"cancel,omitempty"`
}

type DSHMCPCall struct {
	Server    string          `json:"server"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

type DSHInteractionResult struct {
	Outcome string              `json:"outcome"`
	Answers map[string][]string `json:"answers,omitempty"`
	Message string              `json:"message,omitempty"`
}

type DSHFileChange struct {
	Path               string  `json:"file_path"`
	Content            *string `json:"content"`
	OldText            *string `json:"old_string"`
	NewText            *string `json:"new_string"`
	ReplaceAll         bool    `json:"replace_all,omitempty"`
	SandboxPermissions string  `json:"sandbox_permissions,omitempty"`
	Justification      string  `json:"justification,omitempty"`
	ApprovalID         string  `json:"approvalId,omitempty"`
}

type DSHFileResult struct {
	Path     string `json:"path"`
	Replaced int    `json:"replaced,omitempty"`
}

type DSHCommand struct {
	Shell              string `json:"shell"`
	Command            string `json:"command"`
	Description        string `json:"description"`
	Workdir            string `json:"workdir,omitempty"`
	TimeoutMS          int    `json:"timeoutMs,omitempty"`
	RunInBackground    bool   `json:"run_in_background,omitempty"`
	SandboxPermissions string `json:"sandbox_permissions,omitempty"`
	Justification      string `json:"justification,omitempty"`
	ApprovalID         string `json:"approvalId,omitempty"`
}

type DSHCommandScope struct {
	Mode    string `json:"mode"`
	Workdir string `json:"workdir"`
	Root    string `json:"root,omitempty"`
}

type DSHJobNotice struct {
	ID     string  `json:"id"`
	Shell  string  `json:"shell"`
	Label  string  `json:"label"`
	Status string  `json:"status"`
	Detail string  `json:"detail,omitempty"`
	Output *string `json:"output,omitempty"`
}

const DSHJobInlineNoticeLimit = 2048

func (notice DSHJobNotice) Text() string {
	status := notice.Status
	if notice.Detail != "" {
		status += ", " + notice.Detail
	}
	head := "background job " + notice.ID + " (" + notice.Shell + ": " + notice.Label + ") finished [status: " + status + "]."
	if notice.Output == nil {
		return head + " Read its output with job_output."
	}
	if *notice.Output == "" {
		return head + " No new output."
	}
	return head + " Output:\n" + strings.TrimSuffix(*notice.Output, "\n")
}
