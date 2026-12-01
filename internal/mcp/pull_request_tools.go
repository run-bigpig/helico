package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type builtinPullRequest struct {
	Number                    int
	URL, RepoPath, HeadBranch string
	Base                      string
	Status                    *struct {
		State, Mergeable string
		Draft            bool
		Checks           []struct{ Name, State, URL string }
		Reviews          []struct{ Author, State, Body string }
		Comments         []struct {
			Author, Path, Body string
			Line               int
		}
	}
	Problem *struct{ Message string }
}

func registerPullRequestTools(server *sdk.Server, options BuiltinOptions, taskID *string) {
	const statusTool = "helico_pull_request_status"
	server.AddTool(&sdk.Tool{
		Name: statusTool, Description: "查看这个任务在 GitHub 上的 pull request：编号、链接、状态、检查结果、评审意见和最近的评论。",
		InputSchema: toolSchema(map[string]any{}), Annotations: &sdk.ToolAnnotations{
			ReadOnlyHint: true, DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false),
		},
	}, func(ctx context.Context, _ *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		if taskID == nil {
			return toolText("这条会话不是任务，没有 PR。", false), nil
		}
		var links []builtinPullRequest
		fields := map[string]string{"taskId": *taskID}
		err := pullRequestCoreCall(ctx, options, "pullRequests.refresh", fields, &links)
		if err != nil {
			err = pullRequestCoreCall(ctx, options, "pullRequests.list", fields, &links)
		}
		if err != nil {
			return toolText("没能完成："+err.Error(), true), nil
		}
		if len(links) == 0 {
			return toolText("这个任务还没有 PR。", false), nil
		}
		description := make([]string, len(links))
		for index, link := range links {
			description[index] = link.describe()
		}
		return toolText(strings.Join(description, "\n\n"), false), nil
	})
	if options.PlanOnly {
		return
	}
	server.AddTool(&sdk.Tool{
		Name: "helico_pull_request_create",
		Description: "为这个任务的分支在 GitHub 上开 pull request。先提交全部改动，helico 会推送分支再创建。" +
			"base 省略时使用分支起点或仓库默认分支，draft 为 true 时开草稿。多个项目可用 repoPath 指定项目。" +
			"如果返回等待用户确认，请等用户同意后用同样的参数再调用一次。",
		InputSchema: toolSchema(map[string]any{
			"title":    map[string]any{"type": "string", "minLength": 1, "maxLength": 256},
			"body":     map[string]any{"type": "string", "maxLength": 65_536, "default": ""},
			"base":     map[string]any{"type": "string", "minLength": 1, "maxLength": 500},
			"repoPath": map[string]any{"type": "string", "minLength": 1},
			"draft":    map[string]any{"type": "boolean", "default": false},
		}, "title"),
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)},
	}, guardDSHBuiltinTool(options, func(ctx context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		fields := map[string]any{"body": "", "draft": false}
		if json.Unmarshal(request.Params.Arguments, &fields) != nil || fields == nil {
			return toolText("参数不对：请提供有效的 pull request 参数。", true), nil
		}
		fields["conversationId"] = options.Conversation
		var reply struct {
			Outcome string
			Link    *builtinPullRequest
		}
		if err := pullRequestCoreCall(ctx, options, "pullRequests.agentCreate", fields, &reply); err != nil {
			return toolText("没能完成："+err.Error(), true), nil
		}
		switch reply.Outcome {
		case "awaiting":
			return toolText("等待用户确认：已在对话里请用户确认这个 PR。先停下，等用户同意后再用同样的参数调用一次。", false), nil
		case "denied":
			return toolText("用户没有同意开这个 PR。", true), nil
		case "created":
			if link := reply.Link; link != nil {
				return toolText(fmt.Sprintf("已开 PR #%d：%s\n分支 %s → %s。用户会在任务上看到它。之后用 %s 看检查和评审。",
					link.Number, link.URL, link.HeadBranch, link.Base, statusTool), false), nil
			}
		}
		return toolText("helico core 返回了无效的 PR 结果。", true), nil
	}))
}

func pullRequestCoreCall(ctx context.Context, options BuiltinOptions, method string, fields, result any) error {
	return scopedBuiltinCoreCall(ctx, options, "pull-request-tools", method, fields, result)
}

func (link builtinPullRequest) describe() string {
	lines := []string{fmt.Sprintf("PR #%d：%s", link.Number, link.URL), "项目：" + link.RepoPath, "分支：" + link.HeadBranch + " → " + link.Base}
	if status := link.Status; status != nil {
		state := "开放"
		switch {
		case status.State == "merged":
			state = "已合并"
		case status.State == "closed":
			state = "已关闭"
		case status.Draft:
			state = "草稿"
		}
		if status.Mergeable == "conflicting" {
			state += "，与目标分支有冲突"
		}
		lines = append(lines, "状态："+state)
		for _, check := range status.Checks {
			text := check.Name + " " + check.State
			if check.URL != "" {
				text += "（" + check.URL + "）"
			}
			lines = append(lines, "检查："+text)
		}
		for _, review := range status.Reviews {
			if review.State == "changes_requested" {
				head, _, _ := strings.Cut(review.Body, "\n")
				lines = append(lines, "要求修改："+review.Author+"："+head)
			}
		}
		if count := len(status.Comments); count > 0 {
			lines = append(lines, fmt.Sprintf("评论 %d 条：", count))
			for _, comment := range status.Comments[max(0, count-5):] {
				label := comment.Author
				if comment.Path != "" {
					label += " 在 " + comment.Path
					if comment.Line != 0 {
						label += fmt.Sprintf(":%d", comment.Line)
					}
				}
				head, _, _ := strings.Cut(comment.Body, "\n")
				lines = append(lines, label+"："+head)
			}
		}
	} else {
		lines = append(lines, "状态：还没读到")
	}
	if link.Problem != nil {
		lines = append(lines, "上次读取失败："+link.Problem.Message)
	}
	return strings.Join(lines, "\n")
}
