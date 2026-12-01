package mcp

import (
	"context"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"helico/internal/protocol"
)

func guardDSHBuiltinTool(options BuiltinOptions, handler sdk.ToolHandler) sdk.ToolHandler {
	if options.DSHStage == "" {
		return handler
	}
	return func(ctx context.Context, call *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		if call.Params.Name == "browser_tabs" {
			action := decodeMessage(call.Params.Arguments).text("action")
			if action == "" || action == "list" {
				return handler(ctx, call)
			}
		}
		err := authorizeDSHMCP(ctx, options, protocol.DSHMCPCall{
			Server: "helico", Tool: call.Params.Name, Arguments: call.Params.Arguments,
		})
		if err != nil {
			return dshInteractionError(ctx, err)
		}
		return handler(ctx, call)
	}
}
