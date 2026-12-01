package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"helico/internal/protocol"
)

func RunDSHInteraction(ctx context.Context, options BuiltinOptions) error {
	server := sdk.NewServer(&sdk.Implementation{Name: "helico-interaction", Version: "0.0.0"}, nil)
	addBuiltinReadiness(server, options)
	registerDSHQuestion(server, options)
	if options.PlanOnly || options.DSHWrite {
		registerDSHPlanReview(server, options)
	}
	if options.DSHWrite {
		registerDSHFileTools(server, options)
	}
	jobs := newDSHJobs(ctx)
	jobs.notify = func(ctx context.Context, notice protocol.DSHJobNotice) {
		for ctx.Err() == nil {
			attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
			var acknowledged bool
			err := callDSHCore(attempt, options, "dshTools.jobFinished", notice, &acknowledged)
			cancel()
			var rejected *protocol.RPCError
			if err == nil || errors.As(err, &rejected) && rejected.Code != -32603 {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}
	defer jobs.close()
	if registerDSHCommandTools(server, options, jobs) {
		registerDSHJobTools(server, options, jobs)
	}
	return server.Run(ctx, &sdk.StdioTransport{MaxLineLength: maxMessage})
}

func registerDSHQuestion(server *sdk.Server, options BuiltinOptions) {
	text := map[string]string{"type": "string"}
	questionSchema := toolSchema(map[string]any{
		"id": text, "question": text, "header": text, "multi_select": map[string]string{"type": "boolean"},
		"options": map[string]any{"type": "array", "items": toolSchema(map[string]any{"label": text, "description": text}, "label")},
	}, "id", "question")
	server.AddTool(&sdk.Tool{
		Name: "ask_user_question", Description: "Ask the user for a choice or written answer before continuing. Use a stable ID for each question.",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: new(false), OpenWorldHint: new(false)},
		InputSchema: toolSchema(map[string]any{"questions": map[string]any{
			"type": "array", "items": questionSchema, "minItems": 1, "maxItems": 10,
		}}, "questions"),
	}, func(ctx context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		var input struct {
			Questions []struct {
				protocol.DSHQuestion
				Multiple bool `json:"multi_select"`
			} `json:"questions"`
		}
		if json.Unmarshal(request.Params.Arguments, &input) != nil {
			return toolText("Invalid questions.", true), nil
		}
		questions := make([]protocol.DSHQuestion, 0, len(input.Questions))
		for _, input := range input.Questions {
			question := input.DSHQuestion
			question.MultiSelect = input.Multiple
			questions = append(questions, question)
		}
		result, err := awaitDSHInteraction(ctx, options, "dshTools.question", protocol.DSHInteraction{Questions: questions})
		if err != nil {
			return dshInteractionError(ctx, err)
		}
		if result.Outcome == "answered" {
			return toolText(dshQuestionAnswers(questions, result.Answers), false), nil
		}
		return toolText("The question was cancelled.", true), nil
	})
}

func registerDSHPlanReview(server *sdk.Server, options BuiltinOptions) {
	server.AddTool(&sdk.Tool{
		Name: "exit_plan_mode", Description: "Present the complete Markdown plan to the user for review. Start the plan with a heading. Wait for the review before doing any implementation.",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: new(false), OpenWorldHint: new(false)},
		InputSchema: toolSchema(map[string]any{"plan": map[string]string{"type": "string"}}, "plan"),
	}, func(ctx context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		var input struct{ Plan string }
		if json.Unmarshal(request.Params.Arguments, &input) != nil {
			return toolText("Invalid plan.", true), nil
		}
		result, err := awaitDSHInteraction(ctx, options, "dshTools.reviewPlan", protocol.DSHInteraction{Plan: input.Plan})
		if err != nil {
			return dshInteractionError(ctx, err)
		}
		if result.Outcome == "denied" || result.Outcome == "allowed" {
			return toolText(result.Message, false), nil
		}
		return toolText("The plan review was cancelled.", true), nil
	})
}

func dshInteractionError(ctx context.Context, err error) (*sdk.CallToolResult, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return toolText(err.Error(), true), nil
}

func awaitDSHInteraction(ctx context.Context, options BuiltinOptions, method string, payload protocol.DSHInteraction) (protocol.DSHInteractionResult, error) {
	if payload.RequestID == "" {
		payload.RequestID = uuid.NewString()
	}
	defer func() {
		if ctx.Err() != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			_, _ = callDSHInteraction(cleanup, options, method, protocol.DSHInteraction{RequestID: payload.RequestID, Cancel: true})
		}
	}()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
		result, err := callDSHInteraction(attempt, options, method, payload)
		cancel()
		if err != nil {
			var rejected *protocol.RPCError
			if errors.As(err, &rejected) && rejected.Code != -32603 {
				return result, errors.New(rejected.Message)
			}
		} else {
			switch result.Outcome {
			case "answered", "cancelled", "allowed", "denied":
				return result, nil
			case "pending":
				payload.Questions, payload.Plan, payload.File, payload.Command = nil, "", nil, nil
			default:
				return result, errors.New("Invalid response to the DSH interaction.")
			}
		}
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-ticker.C:
		}
	}
}

func dshQuestionAnswers(questions []protocol.DSHQuestion, values map[string][]string) string {
	type answer struct {
		ID       string   `json:"id"`
		Selected []string `json:"selected"`
		Custom   string   `json:"custom,omitempty"`
	}
	answers := make([]answer, 0, len(questions))
	for _, question := range questions {
		known := make(map[string]bool, len(question.Options))
		for _, option := range question.Options {
			known[option.Label] = true
		}
		value := answer{ID: question.ID, Selected: []string{}}
		var custom []string
		for _, selected := range values[question.ID] {
			if known[selected] {
				value.Selected = append(value.Selected, selected)
			} else {
				custom = append(custom, selected)
			}
		}
		value.Custom = strings.Join(custom, "\n")
		answers = append(answers, value)
	}
	data, _ := json.Marshal(map[string][]answer{"answers": answers})
	return string(data)
}

func callDSHInteraction(ctx context.Context, options BuiltinOptions, method string, payload protocol.DSHInteraction) (protocol.DSHInteractionResult, error) {
	var result protocol.DSHInteractionResult
	err := callDSHCore(ctx, options, method, payload, &result)
	return result, err
}

func callDSHCore(ctx context.Context, options BuiltinOptions, method string, payload, result any) error {
	return callScopedCore(ctx, options.Home, options.Conversation, "dsh-tools", options.DSHStage, method, payload, result)
}

func callScopedCore(ctx context.Context, home, conversation, kind, stage, method string, payload, result any) error {
	params, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if len(params) > protocol.MaxCoreFrame-1024 {
		return &protocol.RPCError{Code: -32602, Message: "The tool input exceeds the core message limit."}
	}
	conn, err := dialBuiltinCore(ctx, home)
	if err != nil {
		return err
	}
	defer conn.CloseNow()
	var hello struct{ ProtocolVersion int }
	if err := callBuiltinCore(ctx, conn, 1, "system.hello", map[string]any{
		"protocolVersion": protocol.Version,
		"client":          map[string]string{"kind": kind, "conversationId": conversation, "stageId": stage},
	}, &hello); err != nil {
		return err
	}
	if hello.ProtocolVersion != protocol.Version {
		return &protocol.RPCError{Code: -32000, Message: "helico core protocol version mismatch"}
	}
	return callBuiltinCore(ctx, conn, 2, method, json.RawMessage(params), result)
}
