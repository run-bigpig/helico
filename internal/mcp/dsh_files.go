package mcp

import (
	"context"
	"encoding/json"
	"maps"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"helico/internal/protocol"
)

func registerDSHFileTools(server *sdk.Server, options BuiltinOptions) {
	text := map[string]string{"type": "string"}
	permissions := map[string]any{
		"sandbox_permissions": map[string]any{"type": "string", "enum": []string{"workspace-write", "danger-full-access"},
			"description": "Request explicit approval to go outside the conversation's projects in Default mode."},
		"justification": map[string]string{"type": "string", "description": "Explain why permissions need to be widened."},
	}
	write := map[string]any{"file_path": text, "content": text}
	edit := map[string]any{"file_path": text, "old_string": text, "new_string": text, "replace_all": map[string]string{"type": "boolean"}}
	maps.Copy(write, permissions)
	maps.Copy(edit, permissions)
	server.AddTool(&sdk.Tool{
		Name: "write", Description: "Create or replace a UTF-8 text file in the conversation's projects. Available after plan approval or in a writable mode.",
		InputSchema: toolSchema(write, "file_path", "content"),
	}, serveDSHFileChange(options))
	server.AddTool(&sdk.Tool{
		Name: "edit", Description: "Replace literal text in a project file. The search text must match exactly once unless replace_all is true.",
		InputSchema: toolSchema(edit, "file_path", "old_string", "new_string"),
	}, serveDSHFileChange(options))
}

func serveDSHFileChange(options BuiltinOptions) sdk.ToolHandler {
	return func(ctx context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		var input protocol.DSHFileChange
		if json.Unmarshal(request.Params.Arguments, &input) != nil {
			return toolText("Invalid file change.", true), nil
		}
		if input.SandboxPermissions == "danger-full-access" {
			id := uuid.NewString()
			approval, err := awaitDSHInteraction(ctx, options, "dshTools.approveFile", protocol.DSHInteraction{RequestID: id, File: &input})
			if err != nil {
				return dshInteractionError(ctx, err)
			}
			if approval.Outcome != "allowed" {
				return toolText("The file change was declined.", true), nil
			}
			input.ApprovalID = id
		}
		var result protocol.DSHFileResult
		if err := callDSHCore(ctx, options, "dshTools.changeFile", input, &result); err != nil {
			return dshInteractionError(ctx, err)
		}
		if input.Content != nil {
			return toolText("Wrote "+result.Path, false), nil
		}
		return toolText("Edited "+result.Path, false), nil
	}
}
