package mcp

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"helico/internal/channels"
	"helico/internal/protocol"
)

func RunChannelTools(ctx context.Context, options BuiltinOptions) error {
	if len(options.Conversation) != 36 || uuid.Validate(options.Conversation) != nil {
		return errors.New("channel tools need a conversation UUID")
	}
	server := sdk.NewServer(&sdk.Implementation{Name: "helico", Version: "0.0.0"}, nil)
	addBuiltinReadiness(server, options)
	for _, tool := range channels.ChannelTools() {
		server.AddTool(&sdk.Tool{
			Name: tool.Name, Description: tool.Description, InputSchema: tool.Schema,
			Annotations: &sdk.ToolAnnotations{ReadOnlyHint: tool.ReadOnly},
		}, func(ctx context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			conn, err := dialBuiltinCore(ctx, options.Home)
			if err != nil {
				return toolText(err.Error(), true), nil
			}
			defer conn.CloseNow()
			var hello struct{ ProtocolVersion int }
			err = callBuiltinCore(ctx, conn, 1, "system.hello", map[string]any{
				"protocolVersion": protocol.Version,
				"client":          map[string]string{"kind": "channel-tools", "conversationId": options.Conversation},
			}, &hello)
			if err != nil || hello.ProtocolVersion != protocol.Version {
				return toolText("渠道工具无法建立受限连接。", true), nil
			}
			var reply channels.ToolResult
			err = callBuiltinCore(ctx, conn, 2, "channelTools.call", map[string]any{
				"conversationId": options.Conversation, "tool": tool.Name, "arguments": request.Params.Arguments,
			}, &reply)
			if err != nil {
				return toolText(err.Error(), true), nil
			}
			return toolText(reply.Text, reply.IsError), nil
		})
	}
	return server.Run(ctx, &sdk.StdioTransport{MaxLineLength: maxMessage})
}
