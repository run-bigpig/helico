package core

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"
	"unicode"

	"helico/internal/agents/jsonrpc"
)

const (
	cursorFirstFrameNotice  = 30 * time.Second
	cursorFirstFrameTimeout = 60 * time.Second
	cursorStallPrefix       = "cursor-stalled:"
)

type chatRetryAction struct {
	Kind       string `json:"kind"`
	UserItemID string `json:"userItemId"`
	Stop       bool   `json:"stop,omitempty"`
}

type cursorTurnWatch struct {
	ref             string
	promptAt        int64
	firstAt, lastAt *int64
}

func retryAction(item chatItem) *chatRetryAction {
	if item["kind"] != "notice" || item["action"] == nil {
		return nil
	}
	action, typed := item["action"].(*chatRetryAction)
	if !typed {
		if json.Unmarshal(encodeJSON(item["action"]), &action) != nil {
			return nil
		}
	}
	if action == nil || action.Kind != "retryTurn" && action.Kind != "retryCursorTurn" {
		return nil
	}
	return action
}

func (c *chatDriver) applyChatNotice(record chatRecord) chatItem {
	if record.Action != nil && record.Action.Kind == "retryCursorTurn" {
		normalized := *record.Action
		normalized.Kind = "retryTurn"
		record.Action = &normalized
	}
	if c.agent == "cursor" && record.Level == "warning" && record.Action != nil && !record.Action.Stop {
		if watch := c.acp.cursorWatch; watch != nil && record.ID == cursorStallPrefix+watch.ref {
			c.acp.cursorTimedOut = true
		}
	}
	return c.put(record.ID, record.At, chatItem{
		"kind": "notice", "level": record.Level, "text": *record.Text, "action": record.Action,
	})
}

func cursorStallNote(watch *cursorTurnWatch, at int64, level, message string, offer bool, stop bool) chatRecord {
	record := chatRecord{Dir: "note", At: at, ID: cursorStallPrefix + watch.ref, Level: level, Text: &message}
	if offer {
		record.Action = &chatRetryAction{Kind: "retryTurn", UserItemID: "u:" + watch.ref, Stop: stop}
	}
	return record
}

func (c *chatDriver) observeCursorFrame(frame jsonrpc.Frame, at int64) []chatItem {
	watch := c.acp.cursorWatch
	id := jsonrpc.ID(frame.ID)
	isTurnFrame := frame.Method == "session/update" || frame.Method != "" && id != "" || id != "" && id == c.turnID
	if watch == nil || c.acp.cursorTimedOut || c.acp.cancelled || !isTurnFrame {
		return nil
	}
	watch.lastAt = &at
	if watch.firstAt != nil {
		return nil
	}
	watch.firstAt = &at
	if retryAction(c.items[cursorStallPrefix+watch.ref]) == nil {
		return nil
	}
	seconds := max(0, (at-watch.promptAt+500)/1000)
	note := cursorStallNote(watch, at, "info", fmt.Sprintf("Cursor 过了 %d 秒才开始回应。", seconds), false, false)
	return []chatItem{c.applyChatNotice(note)}
}

func (c *chatDriver) endCursorWatch(at int64) []chatItem {
	watch := c.acp.cursorWatch
	c.acp.cursorWatch = nil
	if watch == nil || watch.firstAt != nil || c.acp.cursorTimedOut {
		return nil
	}
	action := retryAction(c.items[cursorStallPrefix+watch.ref])
	if action == nil || !action.Stop {
		return nil
	}
	note := cursorStallNote(watch, at, "warning", "Cursor 一直没有回应，这一轮已停止。请确认已开始的操作，再手动重试。", true, false)
	return []chatItem{c.applyChatNotice(note)}
}

// Cursor sometimes finishes with end_turn after writing a transport error into the reply.
var cursorProviderLine = regexp.MustCompile(`(?:^|\n)[ \t]*Error: (?:RetriableError|ConnectError): \[([a-z_]+)\][^\n]*[ \t]*$`)

func (c *chatDriver) peelCursorProviderError(at int64) (chatItem, string, string) {
	match := cursorProviderLine.FindStringSubmatchIndex(c.assistant)
	if match == nil || c.turnRef == "" {
		return nil, "", ""
	}
	code := c.assistant[match[2]:match[3]]
	c.assistant = strings.TrimRightFunc(c.assistant[:match[0]], unicode.IsSpace)
	var updated chatItem
	for i := len(c.order) - 1; i >= 0; i-- {
		item := c.items[c.order[i]]
		if item["kind"] != "assistant" || !strings.HasPrefix(c.order[i], "assistant:"+c.turnRef+":") {
			continue
		}
		text, _ := item["text"].(string)
		if tail := cursorProviderLine.FindStringIndex(text); tail != nil {
			updated = c.put(c.order[i], at, chatItem{
				"kind": "assistant", "text": strings.TrimRightFunc(text[:tail[0]], unicode.IsSpace), "streaming": false,
			})
			break
		}
	}
	switch code {
	case "deadline_exceeded":
		return updated, "Cursor 连接超时，回复没有写完", "Cursor 连接超时，这条回复被中断了。再发一次刚才的话即可。它可能已经改了一部分文件，重发前可以先看一眼。"
	case "resource_exhausted":
		return updated, "Cursor 这一会儿忙不过来，或额度用完了", "Cursor 这一会儿忙不过来，或额度用完了。等一会儿再发一次刚才的话。"
	default:
		return updated, "Cursor 中途出错，回复没有完成", "Cursor 中途出错，这条回复没有完成。再发一次刚才的话即可。它可能已经改了一部分文件，重发前可以先看一眼。"
	}
}

// Call with stage.mu held. On core recovery the clock starts from the original durable prompt.
func (s *Server) armCursorDeadline(stage *chatSession) {
	if stage.chat.agent != "cursor" {
		return
	}
	var deadline int64
	watch := stage.chat.acp.cursorWatch
	if stage.source != nil && !stage.exited && !stage.stopping && s.ctx.Err() == nil {
		switch {
		case stage.chat.acp.cursorTimedOut || stage.chat.acp.cursorCancelAt != 0:
			deadline = 1
		case watch != nil && watch.firstAt == nil && !stage.chat.acp.cancelled:
			delay := cursorFirstFrameNotice
			if retryAction(stage.chat.items[cursorStallPrefix+watch.ref]) != nil {
				delay = cursorFirstFrameTimeout
			}
			deadline = watch.promptAt + delay.Milliseconds()
		}
	}
	s.setCursorDeadline(stage, watch, deadline)
}

func (s *Server) setCursorDeadline(stage *chatSession, watch *cursorTurnWatch, deadline int64) {
	if stage.cursorDeadlineAt == deadline && stage.cursorDeadlineWatch == watch {
		return
	}
	if stage.cursorDeadline != nil {
		stage.cursorDeadline.Stop()
		stage.cursorDeadline = nil
	}
	stage.cursorDeadlineAt, stage.cursorDeadlineWatch = deadline, watch
	if deadline != 0 {
		stage.cursorDeadline = time.AfterFunc(time.Until(time.UnixMilli(deadline)), func() {
			s.onCursorDeadline(stage, watch, deadline)
		})
	}
}

func (s *Server) onCursorDeadline(stage *chatSession, watch *cursorTurnWatch, deadline int64) {
	stage.mu.Lock()
	if stage.cursorDeadlineAt != deadline || stage.cursorDeadlineWatch != watch || stage.stopping || stage.exited || s.ctx.Err() != nil {
		stage.mu.Unlock()
		return
	}
	stage.cursorDeadline, stage.cursorDeadlineAt = nil, 0
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	now := time.Now().UnixMilli()
	watching := !stage.chat.acp.cursorTimedOut && stage.chat.acp.cursorCancelAt == 0 && watch != nil
	if watching && now < watch.promptAt+cursorFirstFrameTimeout.Milliseconds() {
		note := cursorStallNote(watch, now, "info", "Cursor 30 秒还没有回应，可能是它那边较慢。60 秒仍没有回应会自动停止，也可以现在停止并重试。", true, true)
		if err := s.appendCursorNote(ctx, stage, note); err != nil {
			log.Printf("Record Cursor wait: %v", err)
			if s.ctx.Err() == nil {
				s.setCursorDeadline(stage, watch, watch.promptAt+cursorFirstFrameTimeout.Milliseconds())
			}
		}
		stage.mu.Unlock()
		return
	}
	if watching {
		note := cursorStallNote(watch, now, "warning", "Cursor 60 秒没有回应，本轮正在停止。请确认已开始的操作，再手动重试。", true, false)
		if err := s.appendCursorNote(ctx, stage, note); err != nil {
			log.Printf("Record Cursor timeout: %v", err)
		}
	}
	conn := stage.source
	if err := s.cancelACPForStop(ctx, conn, stage); err != nil {
		log.Printf("Cancel stalled Cursor turn: %v", err)
	}
	stage.stopping = true
	s.armCursorDeadline(stage)
	stage.mu.Unlock()
	if err := s.awaitACPStop(stage); err != nil && s.ctx.Err() == nil {
		log.Printf("Stop stalled Cursor turn: %v", err)
	}
}

func (s *Server) appendCursorNote(ctx context.Context, stage *chatSession, note chatRecord) error {
	records := []chatRecord{note}
	if err := appendChatRecords(stage.logPath, records); err != nil {
		return err
	}
	return s.applyChatRecords(ctx, stage, records)
}

func (s *Server) recordCursorLifecycle(stage *chatSession, record chatRecord, previous *cursorTurnWatch, before cursorTurnWatch) {
	if !s.wire.enabled.Load() {
		return
	}
	after := stage.chat.acp.cursorWatch
	watch, phase := after, ""
	switch record.Dir {
	case "out":
		var frame jsonrpc.Frame
		_ = json.Unmarshal(record.Frame, &frame)
		switch frame.Method {
		case "session/prompt":
			phase = "prompt-sent"
		case "session/load", "session/resume":
			phase = "session-load-sent"
		case "session/new", "session/fork":
			phase = "session-new-sent"
		case "session/cancel":
			phase = "session-cancel-sent"
		}
	case "note":
		if after != nil && record.ID == cursorStallPrefix+after.ref && record.Action != nil {
			phase = "first-frame-timeout"
			if record.Action.Stop {
				phase = "first-frame-waiting"
			}
		}
	case "in", "exit":
		if previous != nil {
			watch = previous
			if before.firstAt == nil && watch.firstAt != nil {
				s.tapCursorLifecycle(stage, "first-frame", watch)
			} else if watch.lastAt != before.lastAt {
				s.tapCursorLifecycle(stage, "last-activity", watch)
			}
			if after == nil {
				if watch.lastAt == nil {
					watch.lastAt = &record.At
				}
				phase = "turn-ended"
			}
		}
	}
	if phase != "" {
		s.tapCursorLifecycle(stage, phase, watch)
	}
}

func (s *Server) tapCursorLifecycle(stage *chatSession, phase string, watch *cursorTurnWatch) {
	entry := map[string]any{"event": "cursor-lifecycle", "phase": phase, "sessionId": stage.sessionID}
	if watch != nil {
		entry["ref"], entry["promptSentAt"] = watch.ref, watch.promptAt
		entry["firstFrameAt"], entry["lastFrameAt"] = watch.firstAt, watch.lastAt
	}
	s.recordWire(stage.conversationID, stage.chat.stageID, wireInput{"note", string(encodeJSON(entry))})
}
