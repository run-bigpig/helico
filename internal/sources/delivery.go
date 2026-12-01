package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/run-bigpig/helico-plugins/sdk/plugin"
	pluginv1 "github.com/run-bigpig/helico-plugins/sdk/plugin/v1"
	"helico/internal/protocol"
	"helico/internal/store"
)

func (u *Updates) PrepareInitial(ctx context.Context, target store.SourceTarget, conversationID, text string, included, images []string) (*store.SourceDelivery, error) {
	u.deliveryMu.Lock()
	defer u.deliveryMu.Unlock()
	data, _, err := u.load(ctx, target)
	if err != nil {
		return nil, err
	}
	includedIDs := make(map[string]bool, len(included))
	for _, id := range included {
		includedIDs[id] = true
	}
	ids := []string{}
	for _, comment := range data.comments {
		if includedIDs[comment.ID] && !data.reserved[comment.ID] {
			ids = append(ids, comment.ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	id := uuid.NewString()
	delivery := store.SourceDelivery{
		SourceDeliveryInfo: store.SourceDeliveryInfo{
			ID: id, RequestID: uuid.NewString(), Target: target, Generation: data.owner.Generation,
			ConversationID: conversationID, Ref: "source-comments:" + id, CommentIDs: ids,
			ImageIDs: images, State: "prepared", CreatedAt: time.Now().UnixMilli(),
		},
		Text: text,
	}
	if err := u.db.SaveSourceDelivery(ctx, delivery); err != nil {
		return nil, err
	}
	u.signal()
	return &delivery, nil
}

func (u *Updates) FinishInitial(ctx context.Context, delivery store.SourceDelivery, failure error) error {
	u.deliveryMu.Lock()
	defer u.deliveryMu.Unlock()
	state := "submitted"
	if failure != nil {
		state = "failed"
		if receipt, err := u.receipt(ctx, delivery); err == nil && receipt != "" {
			state = receipt
		}
	}
	_, err := u.storeDelivery(ctx, delivery, state, failure)
	return err
}

func (u *Updates) Send(ctx context.Context, target store.SourceTarget, requestID string, through int64) (store.SourceDeliveryInfo, error) {
	u.deliveryMu.Lock()
	defer u.deliveryMu.Unlock()
	data, connection, err := u.load(ctx, target)
	if err != nil {
		return store.SourceDeliveryInfo{}, err
	}
	existing, err := u.db.SourceDeliveryRequest(ctx, requestID)
	if err != nil {
		return store.SourceDeliveryInfo{}, err
	}
	if existing != nil {
		if existing.Target != target {
			return store.SourceDeliveryInfo{}, protocol.Reject("invalid-params", "request ID belongs to another source target")
		}
		if existing.Generation != data.owner.Generation {
			return store.SourceDeliveryInfo{}, protocol.Reject("source-update-previous-attempt", "请使用当前任务的新评论批次")
		}
		if existing.State != "prepared" && existing.State != "failed" {
			return existing.SourceDeliveryInfo, nil
		}
		state, err := u.receipt(ctx, *existing)
		if err != nil {
			return store.SourceDeliveryInfo{}, err
		}
		if state != "" {
			return u.storeDelivery(ctx, *existing, state, nil)
		}
	}
	if data.owner.SendBlocker != nil {
		return store.SourceDeliveryInfo{}, protocol.Reject("source-update-send-blocked", *data.owner.SendBlocker)
	}
	if data.owner.ConversationID == nil {
		return store.SourceDeliveryInfo{}, protocol.Reject("source-update-send-blocked", "任务还没有会话")
	}

	var delivery store.SourceDelivery
	if existing != nil {
		for _, other := range data.deliveries {
			if other.ID == existing.ID || other.State == "failed" || other.State == "cancelled" {
				continue
			}
			if slices.ContainsFunc(existing.CommentIDs, func(id string) bool { return slices.Contains(other.CommentIDs, id) }) {
				return store.SourceDeliveryInfo{}, protocol.Reject("source-comments-already-sent", "这些评论已由其他批次发送或排队")
			}
		}
		delivery = *existing
	} else {
		delivery, err = u.prepareDelivery(ctx, data, connection, requestID, through)
		if err != nil {
			return store.SourceDeliveryInfo{}, err
		}
	}
	return u.sendDelivery(u.ctx, data.owner, delivery, false)
}

func (u *Updates) prepareDelivery(ctx context.Context, data updateRecords, connection *updateConnection, requestID string, through int64) (store.SourceDelivery, error) {
	if connection != nil && data.item.Binding != "" && data.item.Binding != connection.binding {
		return store.SourceDelivery{}, protocol.Reject("source-update-send-blocked", "来源站点或账号已改变，请使用原来源恢复连接")
	}
	selected := slices.Clone(data.comments)
	selected = slices.DeleteFunc(selected, func(comment store.StoredSourceComment) bool {
		return comment.Sequence > through || data.reserved[comment.ID]
	})
	slices.SortFunc(selected, func(a, b store.StoredSourceComment) int {
		if a.CreatedAt != b.CreatedAt {
			if a.CreatedAt < b.CreatedAt {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	var ids, parts []string
	var imageRefs []plugin.CommentImage
	bytes := 0
	for _, comment := range selected {
		body, err := json.Marshal(comment)
		if err != nil {
			return store.SourceDelivery{}, err
		}
		if len(ids) == 100 || bytes+len(body) > 8*1024*1024 {
			break
		}
		bytes += len(body)
		author := comment.Author
		if author == "" {
			author = "未知作者"
		}
		text := comment.Markdown
		if comment.Truncated {
			text += "\n（评论过长，完整内容见原文链接）"
		}
		parts = append(parts, fmt.Sprintf("### %s · %s\n%s\n\n%s", author,
			time.UnixMilli(comment.CreatedAt).UTC().Format(time.RFC3339Nano), comment.URL, text))
		ids = append(ids, comment.ID)
		imageRefs = append(imageRefs, comment.Images...)
	}
	if len(ids) == 0 {
		return store.SourceDelivery{}, protocol.Reject("source-no-new-comments", "没有尚未发送的新评论")
	}
	imageIDs, note := u.commentImages(ctx, connection, data.owner.Source.Key, imageRefs)
	if err := ctx.Err(); err != nil {
		return store.SourceDelivery{}, err
	}
	now := time.Now().UnixMilli()
	id := uuid.NewString()
	info := store.SourceDeliveryInfo{
		ID: id, RequestID: requestID, Target: data.owner.Target, Generation: data.owner.Generation,
		ConversationID: *data.owner.ConversationID, Ref: "source-comments:" + id, CommentIDs: ids,
		ImageIDs: imageIDs, State: "prepared", CreatedAt: now,
	}
	return store.SourceDelivery{
		SourceDeliveryInfo: info,
		Text: "请结合以下补充资料继续原任务，遵守原任务范围与当前权限。\n\n" +
			SourceReference(data.owner.Source, strings.Join(parts, "\n\n"), now, 0) + note,
	}, nil
}

func (u *Updates) commentImages(ctx context.Context, connection *updateConnection, key string, references []plugin.CommentImage) ([]string, string) {
	const maxChatImages = 10
	var imageIDs []string
	lost := 0
	seen := make(map[string]bool)
	for _, image := range references {
		if seen[image.ID] {
			continue
		}
		seen[image.ID] = true
		if connection == nil || len(seen) > maxChatImages {
			lost++
			continue
		}
		raw, err := u.service.runIssueCall(ctx, connection.sourceConnection, pluginv1.Operation_OPERATION_IMAGE, map[string]any{"key": key, "id": image.ID})
		if err != nil {
			lost++
			continue
		}
		var result struct{ Base64 []byte }
		if json.Unmarshal(raw, &result) != nil {
			lost++
			continue
		}
		info, err := u.service.attachments.Put(ctx, result.Base64, false)
		if err != nil {
			lost++
		} else if !slices.Contains(imageIDs, info.ID) {
			imageIDs = append(imageIDs, info.ID)
		}
	}
	var note []string
	if len(imageIDs) != 0 {
		note = append(note, fmt.Sprintf("评论里的 %d 张图片附在这条消息里。", len(imageIDs)))
	}
	if lost != 0 {
		note = append(note, fmt.Sprintf("还有 %d 张图片没能下载，需要时打开评论链接查看。", lost))
	}
	if len(note) == 0 {
		return imageIDs, ""
	}
	return imageIDs, "\n\n" + strings.Join(note, "")
}

func (u *Updates) sendDelivery(ctx context.Context, owner store.SourceUpdateOwner, delivery store.SourceDelivery, queued bool) (store.SourceDeliveryInfo, error) {
	if !queued {
		if err := u.db.SaveSourceDelivery(ctx, delivery); err != nil {
			return store.SourceDeliveryInfo{}, err
		}
	}
	state, failure := u.send(ctx, owner, delivery, queued)
	if failure != nil {
		state = "failed"
		if receipt, err := u.receipt(ctx, delivery); err == nil && receipt != "" {
			state = receipt
		}
	}
	if state == "queued" && !queued {
		delivery.NativeQueue = true
	}
	if queued && state == delivery.State && failure == nil {
		return delivery.SourceDeliveryInfo, nil
	}
	info, err := u.storeDelivery(ctx, delivery, state, failure)
	if err == nil && state == "queued" && !queued {
		u.ConversationChanged()
	}
	return info, err
}

func (u *Updates) storeDelivery(ctx context.Context, delivery store.SourceDelivery, state string, failure error) (store.SourceDeliveryInfo, error) {
	delivery.State, delivery.Error = state, nil
	if failure != nil {
		message := failure.Error()
		delivery.Error = &message
	}
	if err := u.db.SaveSourceDelivery(ctx, delivery); err != nil {
		return store.SourceDeliveryInfo{}, err
	}
	u.signal()
	return delivery.SourceDeliveryInfo, nil
}

func (u *Updates) ConversationChanged() {
	select {
	case u.deliveryWake <- struct{}{}:
	default:
	}
}

func (u *Updates) deliverQueued() {
	u.ConversationChanged()
	for {
		select {
		case <-u.ctx.Done():
			return
		case <-u.deliveryWake:
			u.runQueued()
		}
	}
}

func (u *Updates) runQueued() {
	u.deliveryMu.Lock()
	defer u.deliveryMu.Unlock()
	list, err := u.db.QueuedSourceDeliveries(u.ctx)
	if err != nil {
		if u.ctx.Err() == nil {
			log.Printf("Source deliveries: %v", err)
		}
		return
	}
	for _, delivery := range list {
		state, err := u.receipt(u.ctx, delivery)
		if err != nil {
			if u.ctx.Err() == nil {
				log.Printf("Source delivery receipt: %v", err)
			}
			continue
		}
		owner, err := u.owner(u.ctx, delivery.Target)
		if state == "" && (err != nil || owner.Generation != delivery.Generation || owner.ConversationID == nil ||
			*owner.ConversationID != delivery.ConversationID || owner.SendBlocker != nil) {
			state = "held"
		}
		if state != "" {
			if _, err = u.storeDelivery(u.ctx, delivery, state, nil); err != nil && u.ctx.Err() == nil {
				log.Printf("Source deliveries: %v", err)
			}
			continue
		}
		if _, err := u.sendDelivery(u.ctx, owner, delivery, true); err != nil && u.ctx.Err() == nil {
			log.Printf("Source deliveries: %v", err)
		}
	}
}
