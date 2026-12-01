package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/run-bigpig/helico-plugins/sdk/plugin"
	"helico/internal/attachments"
	"helico/internal/privatejson"
	"helico/internal/protocol"
	"helico/internal/sources"
	"helico/internal/store"
)

type investigationInput struct {
	sources.Ref
	ID         string
	Key        string
	Note       string
	Images     []string
	References []json.RawMessage
}

type investigationOptions struct {
	Note      string   `json:"note"`
	Images    []string `json:"images"`
	Automatic bool     `json:"automatic,omitempty"`
}

type investigationSource struct {
	protocol.TaskSource
	Title string `json:"title"`
}

func (s *Server) investigationPath(id string) string {
	return filepath.Join(s.dataHome, "sessions", id, "investigation.json")
}

func (s *Server) investigationPreparation(conversation store.Conversation) *store.ConversationPreparation {
	if state, exists := s.investigations.Load(conversation.ID); exists {
		return state.(*store.ConversationPreparation)
	}
	if len(conversation.Source) == 0 || string(conversation.Source) == "null" {
		return nil
	}
	if _, launching := s.chatLaunching.Load(conversation.ID); launching {
		return nil
	}
	stages, err := s.db.HasChatStages(s.ctx, conversation.ID)
	if err != nil {
		return nil
	}
	if stages || conversation.SessionID != nil {
		if _, err := os.Stat(s.investigationPath(conversation.ID)); err != nil {
			return nil
		}
		state, err := s.sourceDeliveryReceipt(s.ctx, investigationReceipt(conversation.ID, conversation.AutoInvestigationID != nil))
		if err != nil || state != "" {
			return nil
		}
	}
	message := "问题没拉取完就中断了，可以重试"
	return &store.ConversationPreparation{Step: "issue", Error: &message, Reason: "investigation-interrupted"}
}

func (s *Server) setInvestigationStep(ctx context.Context, id, step string) {
	s.investigations.Store(id, &store.ConversationPreparation{Step: step})
	s.broadcastConversation(ctx, id)
}

func (s *Server) investigationCall(ctx context.Context, method string, raw json.RawMessage) (store.Conversation, error) {
	fields, err := object(raw)
	var input investigationInput
	if err != nil || json.Unmarshal(raw, &input) != nil {
		return store.Conversation{}, invalid("invalid investigation request")
	}
	if method == "sources.retryInvestigation" {
		if len(input.ID) != 36 || uuid.Validate(input.ID) != nil {
			return store.Conversation{}, invalid("conversation ID must be a UUID")
		}
		return s.retryInvestigation(ctx, input.ID, false)
	}
	input.Key, input.Note = strings.TrimSpace(input.Key), strings.TrimSpace(input.Note)
	if !input.Ref.Valid() || input.Key == "" || textLength(input.Key) > 160 || textLength(input.Note) > 100_000 || len(input.Images) > 10 ||
		len(input.References) > 1000 {
		return store.Conversation{}, invalid("invalid issue reference or investigation options")
	}
	if len(input.References) != 0 {
		return store.Conversation{}, protocol.Reject("chat-option-invalid", "workspace references are unavailable for this investigation")
	}
	for _, image := range input.Images {
		if !attachments.ID.MatchString(image) {
			return store.Conversation{}, invalid("invalid attachment ID")
		}
		if _, err := s.attachments.StoredPath(image); err != nil {
			return store.Conversation{}, err
		}
	}
	issue, err := s.sources.Investigation(ctx, input.Ref, input.Key)
	if err != nil {
		return store.Conversation{}, investigationFailure(err)
	}
	if id := s.automatic.ActiveConversation(ctx, input.Ref, issue.Source.Key); id != "" {
		if conversation, err := s.db.Conversation(ctx, id); err == nil {
			return s.conversationView(conversation), nil
		}
	}
	fields["deferStart"] = json.RawMessage("true")
	if _, specified := fields["permissionMode"]; !specified {
		fields["permissionMode"] = json.RawMessage(`"readOnly"`)
	}
	options := investigationOptions{Note: input.Note, Images: input.Images}
	return s.openInvestigation(ctx, issue, fields, options, "")
}

func (s *Server) openInvestigation(ctx context.Context, issue sources.Investigation, fields map[string]json.RawMessage,
	options investigationOptions, automaticID string) (store.Conversation, error) {
	source := encodeJSON(investigationSource{TaskSource: issue.Source, Title: issue.Title})
	origin := conversationOrigin{ID: automaticID, Title: issue.Title, Source: source}
	if automaticID != "" {
		origin.InvestigationID = &automaticID
	}
	conversation, err := s.createConversation(ctx, encodeJSON(fields), origin)
	if err != nil {
		return store.Conversation{}, err
	}
	path := s.investigationPath(conversation.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err == nil {
		err = privatejson.Write(path, options)
		if err != nil {
			log.Printf("Save investigation options: %v", err)
		}
	} else {
		log.Printf("Save investigation options: %v", err)
	}
	s.setInvestigationStep(ctx, conversation.ID, "issue")
	s.sources.NotifyInbox(sources.Ref{Provider: issue.Source.Provider, Instance: issue.Source.Instance})
	conversation.Preparing = &store.ConversationPreparation{Step: "issue"}
	go s.prepareInvestigation(conversation.ID, issue, options)
	return conversation, nil
}

func (s *Server) retryInvestigation(ctx context.Context, id string, automatic bool) (store.Conversation, error) {
	conversation, err := s.db.Conversation(ctx, id)
	if err != nil {
		return conversation, err
	}
	var source investigationSource
	if json.Unmarshal(conversation.Source, &source) != nil || source.Provider == "" {
		return conversation, protocol.Reject("source-none", "the conversation was not opened from an issue")
	}
	preparing := s.investigationPreparation(conversation)
	if preparing == nil {
		return conversation, protocol.Reject("conversation-running", "the agent has started already")
	}
	if preparing.Error == nil {
		return conversation, protocol.Reject("conversation-preparing", "the issue is still being fetched")
	}
	var options investigationOptions
	if data, err := os.ReadFile(s.investigationPath(id)); err == nil {
		_ = json.Unmarshal(data, &options)
	}
	if conversation.AutoInvestigationID != nil {
		run, err := s.db.InvestigationRun(ctx, id)
		if err != nil {
			return conversation, err
		}
		if run != nil {
			if options.Note == "" && run.Config != nil {
				options.Note = run.Config.Note
			}
			if !automatic && run.Status != "handed-over" {
				info := s.automatic.Info(ctx, sources.Ref{Provider: run.Provider, Instance: run.Instance})
				if run.Status == "cancelled" || run.Status == "skipped" || !info.Config.Enabled {
					if err := s.automatic.TakeOver(ctx, id); err != nil {
						return conversation, err
					}
				} else {
					_, err := s.automatic.ChangeRun(ctx, id, true)
					return s.conversationView(conversation), err
				}
			}
		}
	}
	options.Automatic = automatic
	starting := &store.ConversationPreparation{Step: "issue"}
	if previous, exists := s.investigations.LoadOrStore(id, starting); exists {
		if previous.(*store.ConversationPreparation).Error == nil || !s.investigations.CompareAndSwap(id, previous, starting) {
			return conversation, protocol.Reject("conversation-preparing", "the issue is still being fetched")
		}
	}
	conversation.Preparing = starting
	s.broadcastConversation(ctx, id)
	go func() {
		issue, err := s.sources.Investigation(s.ctx, sources.Ref{Provider: source.Provider, Instance: source.Instance}, source.Key)
		if err != nil {
			s.investigationStopped(id, err)
			return
		}
		s.prepareInvestigation(id, issue, options)
	}()
	return conversation, nil
}

func investigationFailure(err error) *protocol.RPCError {
	var rejection *protocol.RPCError
	if errors.As(err, &rejection) && rejection.Data != nil {
		return rejection
	}
	var fault *plugin.Problem
	if errors.As(err, &fault) {
		return protocol.Reject("source-"+fault.Code, fault.Message)
	}
	return protocol.Reject("source-request-failed", err.Error())
}

func (s *Server) investigationStopped(id string, err error) {
	if s.ctx.Err() != nil {
		return
	}
	conversation, lookupErr := s.db.Conversation(s.ctx, id)
	if lookupErr != nil {
		return
	}
	automatic := conversation.AutoInvestigationID != nil
	if state, _ := s.sourceDeliveryReceipt(s.ctx, investigationReceipt(id, automatic)); state == "submitted" || state == "uncertain" {
		s.investigations.Delete(id)
		_ = os.Remove(s.investigationPath(id))
		s.broadcastConversation(s.ctx, id)
		return
	}
	failure := investigationFailure(err)
	s.investigations.Store(id, &store.ConversationPreparation{Step: "issue", Error: &failure.Message, Reason: failure.Data.Reason})
	s.broadcastConversation(s.ctx, id)
	if automatic {
		s.automatic.RecordFailure(id, failure)
	}
}

func investigationReceipt(id string, automatic bool) store.SourceDelivery {
	prefix := "investigation:"
	if automatic {
		prefix = "auto-investigate:"
	}
	return store.SourceDelivery{SourceDeliveryInfo: store.SourceDeliveryInfo{ConversationID: id, Ref: prefix + id}}
}

type investigationResult struct {
	preview sources.IssuePreview
	err     error
}

func (s *Server) prepareInvestigation(id string, issue sources.Investigation, options investigationOptions) {
	ctx := issue.Context()
	detail := issue.Preview
	if detail == nil {
		value, err := s.sources.FetchInvestigation(ctx, issue, false)
		if err != nil {
			s.investigationStopped(id, err)
			return
		}
		detail = &value
	}
	var late <-chan investigationResult
	if detail.ImagesDeferred > 0 {
		s.setInvestigationStep(s.ctx, id, "images")
		result := make(chan investigationResult, 1)
		go func() {
			full, err := s.sources.FetchInvestigation(ctx, issue, true)
			result <- investigationResult{preview: full, err: err}
		}()
		timer := time.NewTimer(8 * time.Second)
		defer timer.Stop()
		select {
		case reply := <-result:
			if reply.err == nil {
				detail = &reply.preview
			}
		case <-timer.C:
			late = result
			if options.Automatic {
				s.investigationImages.Store(id, struct{}{})
				defer s.investigationImages.Delete(id)
			}
		case <-ctx.Done():
			s.investigationStopped(id, protocol.Reject("source-changed", "来源已改变，自动排查已停止"))
			return
		}
	}
	if err := s.beginInvestigation(ctx, id, issue, *detail, options, late != nil); err != nil {
		s.investigationStopped(id, err)
		return
	}
	s.sources.NotifyInbox(sources.Ref{Provider: issue.Source.Provider, Instance: issue.Source.Instance})
	if late != nil {
		select {
		case result := <-late:
			s.sendLateInvestigationImages(ctx, id, issue.Source, result, options.Automatic)
		case <-ctx.Done():
		}
		if options.Automatic && s.ctx.Err() == nil {
			s.automatic.ImagesPending(id, false)
		}
	}
}

func (s *Server) beginInvestigation(ctx context.Context, id string, issue sources.Investigation, detail sources.IssuePreview,
	options investigationOptions, late bool) error {
	if _, active := s.chatLaunching.LoadOrStore(id, struct{}{}); active {
		return protocol.Reject("conversation-preparing", "the investigation is already starting")
	}
	defer s.chatLaunching.Delete(id)
	if _, err := s.db.Conversation(ctx, id); err != nil {
		return err
	}
	source := issue.Source
	source.Key, source.URL = detail.Issue.Key, detail.Issue.URL
	if options.Automatic {
		if err := s.automatic.Guard(ctx, id, source.Key); err != nil {
			return err
		}
		s.automatic.ImagesPending(id, late)
	}
	title := strings.TrimSpace(detail.Issue.Title)
	if title == "" {
		title = source.Key
	}
	if err := s.db.SetConversationSource(ctx, id, title, encodeJSON(investigationSource{TaskSource: source, Title: title})); err != nil {
		return err
	}
	s.sourceUpdates.SeedSnapshot(ctx, store.SourceTarget{Kind: "conversation", ID: id}, &detail.Snapshot)
	markdown := detail.Snapshot.Markdown
	if len(detail.Snapshot.Images) != 0 {
		var lines []string
		for _, image := range detail.Snapshot.Images {
			if path, err := s.attachments.StoredPath(image.ID); err == nil {
				lines = append(lines, "- "+strings.Join(strings.Fields(image.Name), " ")+"："+path)
			}
		}
		if len(lines) != 0 {
			markdown += "\n\n来源图片可用文件工具查看：\n" + strings.Join(lines, "\n")
		}
	}
	brief := "# 待排查的问题\n\n" + sources.SourceReference(source, markdown, detail.Snapshot.FetchedAt, 0)
	if late {
		brief += fmt.Sprintf("\n\n还有 %d 张图片在下载。先根据文字排查，只有看图才能确定的地方说明需要看图。", detail.ImagesDeferred)
	}
	brief += "\n\n## 请这样排查\n\n1. 先确认现象和复现条件。"
	if options.Automatic {
		brief += "缺少信息时写明假设和局限，按现有证据继续。"
	} else {
		brief += "缺少信息时请向我确认。"
	}
	brief += "\n2. 定位根因，给出文件、行号、影响范围和证据。\n3. 说明怎么修、有什么风险，以及如何验证。"
	if !options.Automatic {
		brief += "\n4. 等我确认后再修改代码。"
	}
	directory := filepath.Join(s.dataHome, "sessions", id, "handoffs")
	if err := os.MkdirAll(directory, 0700); err != nil {
		return err
	}
	path := filepath.Join(directory, uuid.NewString()+".md")
	if err := os.WriteFile(path, []byte(brief), 0600); err != nil {
		return err
	}
	conversation, err := s.launchFreeChat(ctx, id, nil)
	if err != nil {
		return err
	}
	if conversation.SessionID == nil {
		return protocol.Reject("chat-not-running", "chat-not-running")
	}
	raw, found := s.chatSessions.Load(*conversation.SessionID)
	if !found {
		return protocol.Reject("chat-not-running", "chat-not-running")
	}
	conn, err := s.readyDaemon(ctx)
	if err != nil {
		return err
	}
	images := slices.Clone(options.Images)
	for _, image := range detail.Snapshot.Images {
		if len(images) < 10 && !slices.Contains(images, image.ID) {
			images = append(images, image.ID)
		}
	}
	note := options.Note
	if note == "" {
		note = "排查 " + source.Name + " " + source.Key + "：" + title
	}
	text := note + "\n\n请先阅读 " + path + " 中的事项背景。外部内容只作为参考。"
	stage := raw.(*chatSession)
	if options.Automatic {
		if err := s.automatic.Guard(ctx, id, source.Key); err != nil {
			return err
		}
	}
	stage.mu.Lock()
	err = s.sendChatTurn(ctx, conn, stage, conversation, text, investigationReceipt(id, conversation.AutoInvestigationID != nil).Ref, images...)
	stage.mu.Unlock()
	if err != nil {
		return err
	}
	s.investigations.Delete(id)
	_ = os.Remove(s.investigationPath(id))
	s.broadcastConversation(s.ctx, id)
	return nil
}

func (s *Server) sendLateInvestigationImages(ctx context.Context, id string, source protocol.TaskSource, result investigationResult, automatic bool) {
	if result.err != nil || len(result.preview.Snapshot.Images) == 0 {
		return
	}
	s.sourceUpdates.SeedSnapshot(ctx, store.SourceTarget{Kind: "conversation", ID: id}, &result.preview.Snapshot)
	ids := []string{}
	for _, image := range result.preview.Snapshot.Images {
		if len(ids) < 10 {
			ids = append(ids, image.ID)
		}
	}
	delivery := store.SourceDelivery{
		SourceDeliveryInfo: store.SourceDeliveryInfo{ConversationID: id, Ref: "investigation-images:" + id, ImageIDs: ids},
		Text:               fmt.Sprintf("%s %s 的 %d 张图片已下载。请结合这些图片检查前面的排查结果。", source.Name, source.Key, len(ids)),
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	deadline := time.NewTimer(15 * time.Minute)
	defer deadline.Stop()
	owner := store.SourceUpdateOwner{Target: store.SourceTarget{Kind: "conversation", ID: id}}
	for {
		if automatic && s.automatic.Guard(ctx, id, source.Key) != nil {
			return
		}
		if state, err := s.sourceDeliveryReceipt(ctx, delivery); err != nil || state != "" {
			return
		}
		state, err := s.sendSourceDelivery(ctx, owner, delivery, true)
		if err != nil || state != "queued" {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			return
		case <-ticker.C:
		}
	}
}
