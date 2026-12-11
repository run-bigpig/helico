package feishubot

import (
	"encoding/json"
	"net/url"
	"strings"
	"unicode"
)

func (bot *Bot) card(event Event, computerName string) (string, error) {
	var title, color string
	button := "查看会话"
	query := url.Values{"computerId": {event.ComputerID}}
	switch event.Kind {
	case ApprovalRequired:
		title, color = "待审批", "orange"
		query.Set("conversationId", event.ConversationID)
		query.Set("requestId", event.RequestID)
	case AnswerRequired:
		title, color = "待回答", "blue"
		query.Set("conversationId", event.ConversationID)
		query.Set("requestId", event.RequestID)
	case TaskCompleted:
		title, color, button = "任务完成", "green", "查看任务"
		query.Set("taskId", event.TaskID)
	case ExecutionFailed:
		title, color = "执行失败", "red"
		if event.TaskID != "" {
			button = "查看任务"
			query.Set("taskId", event.TaskID)
		} else {
			query.Set("conversationId", event.ConversationID)
		}
	}
	target := bot.webURL
	target.RawQuery = query.Encode()

	nameRunes := []rune(strings.TrimSpace(strings.Map(func(char rune) rune {
		if unicode.IsControl(char) || unicode.Is(unicode.Cf, char) {
			return -1
		}
		return char
	}, computerName)))
	name := "电脑"
	if len(nameRunes) > 0 {
		name = string(nameRunes[:min(len(nameRunes), 80)])
	}
	plain := func(text string) map[string]string {
		return map[string]string{"tag": "plain_text", "content": text}
	}
	content, err := json.Marshal(map[string]any{
		"schema": "2.0",
		"header": map[string]any{
			"title": plain(title), "subtitle": plain(name), "template": color,
		},
		"body": map[string]any{
			"elements": []any{map[string]any{
				"tag": "button", "text": plain(button), "type": "primary",
				"behaviors": []any{map[string]string{"type": "open_url", "default_url": target.String()}},
			}},
		},
	})
	return string(content), err
}
