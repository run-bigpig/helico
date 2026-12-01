package core

import (
	"context"
	"log"
	"net/http"
	"strings"
	"time"

	"helico/internal/store"
)

type mobileConversationState struct {
	waiting   bool
	working   bool
	asking    bool
	crashed   bool
	requestID string
}

type mobilePushKey struct {
	conversation string
	alert        string
	request      string
}

func mobileConversation(conversation store.Conversation) mobileConversationState {
	state := mobileConversationState{crashed: conversation.SessionID == nil && conversation.LastExit != nil &&
		conversation.LastExit.Code != nil && *conversation.LastExit.Code != 0}
	if conversation.Chat == nil {
		return state
	}
	state.waiting = conversation.SessionID != nil && conversation.Chat.Turn == "awaiting"
	state.working = conversation.Chat.Turn == "running" || conversation.Chat.Turn == "awaiting"
	if request := conversation.Chat.Request; request != nil {
		state.requestID = request.ID
		state.asking = conversation.SessionID != nil && conversation.Chat.Turn == "idle" && request.Async
	}
	return state
}

func (service *mobileService) seedPush() {
	conversations, err := service.server.listConversations(service.server.ctx, store.ConversationFilter{
		IncludeTasks: true, IncludeSquads: true, IncludeDelegates: true,
	})
	if err != nil {
		return
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	for _, conversation := range conversations {
		if _, found := service.seen[conversation.ID]; found {
			continue
		}
		state := mobileConversation(conversation)
		service.seen[conversation.ID] = state
		if state.waiting {
			service.pushLocked(mobilePushKey{conversation.ID, "waiting", state.requestID})
		}
	}
}

func (service *mobileService) conversationChanged(ctx context.Context, conversation store.Conversation) {
	state := mobileConversation(conversation)
	service.mu.Lock()
	defer service.mu.Unlock()
	before, seen := service.seen[conversation.ID]
	service.seen[conversation.ID] = state
	if !seen || service.settings.PushURL == nil || conversation.HelperOf != nil || conversation.RoutineID != nil {
		return
	}
	waiting := state.waiting && !before.waiting
	if !waiting && (conversation.DiscussionID != nil || conversation.SquadRunID != nil || conversation.ParentConversationID != nil) {
		return
	}
	if conversation.TaskID != nil && !state.waiting && !state.asking {
		if task, err := service.server.db.Task(ctx, *conversation.TaskID); err == nil && task.SquadID != nil {
			return
		}
	}
	alert := ""
	switch {
	case state.crashed && !before.crashed:
		alert = "crashed"
	case waiting:
		alert = "waiting"
	case before.working && !state.working && state.asking:
		alert = "finishedAsking"
	case before.working && !state.working:
		alert = "finished"
	}
	if alert != "" {
		service.pushLocked(mobilePushKey{conversation.ID, alert, state.requestID})
	}
}

var mobilePushBodies = map[string]string{
	"waiting":        "有会话在等你确认或回答",
	"crashed":        "有会话的 Agent 意外退出了",
	"finishedAsking": "有会话本轮结束，并留了一个问题",
	"finished":       "有会话本轮结束了",
}

func (service *mobileService) pushLocked(key mobilePushKey) {
	if service.settings.PushURL == nil {
		return
	}
	now := time.Now()
	if last, found := service.pushed[key]; found && now.Sub(last) < 30*time.Second {
		return
	}
	service.pushed[key] = now
	if len(service.pushed) > 500 {
		oldest := key
		for candidate, sent := range service.pushed {
			if sent.Before(service.pushed[oldest]) {
				oldest = candidate
			}
		}
		delete(service.pushed, oldest)
	}
	go sendMobilePush(service.server.ctx, *service.settings.PushURL, mobilePushBodies[key.alert])
}

func sendMobilePush(ctx context.Context, address, message string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, strings.NewReader(message))
	if err != nil {
		log.Print("phone push address is invalid")
		return
	}
	request.Header.Set("Title", "helico")
	request.Header.Set("Tags", "helico")
	request.Header.Set("Content-Type", "text/plain;charset=UTF-8")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		if ctx.Err() == nil {
			log.Print("phone push request failed")
		}
		return
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		log.Printf("phone push returned HTTP %d", response.StatusCode)
	}
}
