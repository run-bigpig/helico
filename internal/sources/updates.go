package sources

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"sync"

	"helico/internal/protocol"
	"helico/internal/store"
	"github.com/run-bigpig/helico-plugins/sdk/plugin"
)

type UpdateSummary struct {
	Revision    string             `json:"revision"`
	Target      store.SourceTarget `json:"target"`
	Watching    bool               `json:"watching"`
	Active      bool               `json:"active"`
	Supported   bool               `json:"supported"`
	Unread      int                `json:"unread"`
	Pending     int                `json:"pending"`
	Through     int64              `json:"through"`
	RefreshedAt *int64             `json:"refreshedAt"`
	Refreshing  bool               `json:"refreshing"`
	Problem     *string            `json:"problem"`
	SendBlocker *string            `json:"sendBlocker"`
}

type UpdateComment struct {
	store.StoredSourceComment
	Pending bool `json:"pending"`
}

type UpdatePage struct {
	Summary    UpdateSummary              `json:"summary"`
	Comments   []UpdateComment            `json:"comments"`
	Next       *int64                     `json:"next"`
	Deliveries []store.SourceDeliveryInfo `json:"deliveries"`
}

type updateConnection struct {
	sourceConnection
	binding string
}

type Updates struct {
	service      *Service
	db           *store.Store
	ctx          context.Context
	changed      func([]UpdateSummary)
	taskChanged  func(protocol.Task)
	send         func(context.Context, store.SourceUpdateOwner, store.SourceDelivery, bool) (string, error)
	receipt      func(context.Context, store.SourceDelivery) (string, error)
	deliveryMu   sync.Mutex
	deliveryWake chan struct{}
	background   backgroundTasks

	mu            sync.Mutex
	running       map[string]chan struct{}
	slots         chan struct{}
	instanceSlots map[Ref]chan struct{}
	notify        chan struct{}
	wake          chan struct{}
}

func NewUpdates(ctx context.Context, service *Service, db *store.Store,
	changed func([]UpdateSummary), taskChanged func(protocol.Task),
	send func(context.Context, store.SourceUpdateOwner, store.SourceDelivery, bool) (string, error),
	receipt func(context.Context, store.SourceDelivery) (string, error)) *Updates {
	return &Updates{
		service: service, db: db, ctx: ctx, changed: changed, taskChanged: taskChanged, send: send, receipt: receipt,
		deliveryWake: make(chan struct{}, 1),
		running:      make(map[string]chan struct{}), slots: make(chan struct{}, 4), instanceSlots: make(map[Ref]chan struct{}),
		notify: make(chan struct{}, 1), wake: make(chan struct{}, 1),
	}
}

func hashJSON(value any) string {
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value)
	hash := sha256.Sum256(bytes.TrimSuffix(body.Bytes(), []byte{'\n'}))
	return hex.EncodeToString(hash[:])
}

func connectionBinding(ref Ref, connection sourceConnection) string {
	sites := make([][2]any, 0)
	for _, field := range fields(connection.provider) {
		if field.BindsCredential {
			value, found := connection.settings[field.Key]
			if found {
				sites = append(sites, [2]any{field.Key, value})
			} else {
				sites = append(sites, [2]any{field.Key, nil})
			}
		}
	}
	var account any = connection.credential.Payload
	if connection.account != nil {
		account = *connection.account
	}
	return hashJSON([]any{ref.Provider, ref.Instance, sites, account})
}

func (u *Updates) connection(ctx context.Context, ref Ref) *updateConnection {
	connection, err := u.service.requireSource(ctx, ref)
	if err != nil {
		return nil
	}
	return &updateConnection{sourceConnection: connection, binding: connectionBinding(ref, connection)}
}

func (u *Updates) owner(ctx context.Context, target store.SourceTarget) (store.SourceUpdateOwner, error) {
	owners, err := u.db.SourceUpdateOwners(ctx, &target)
	if err != nil {
		return store.SourceUpdateOwner{}, err
	}
	if len(owners) == 0 {
		return store.SourceUpdateOwner{}, protocol.Reject("source-none", "source-none")
	}
	return owners[0], nil
}

func snapshotComments(snapshot *protocol.SourceSnapshot) *plugin.CommentState {
	if snapshot == nil || !hasCommentState(snapshot.CommentState) {
		return nil
	}
	var state plugin.CommentState
	if json.Unmarshal(snapshot.CommentState, &state) != nil {
		return nil
	}
	return &state
}

func updateCheckpoint(base *plugin.CommentCheckpoint, comments []store.StoredSourceComment) *plugin.CommentCheckpoint {
	result := &plugin.CommentCheckpoint{IDs: []string{}}
	if base != nil {
		result.CreatedAt = base.CreatedAt
	}
	for _, comment := range comments {
		result.CreatedAt = max(result.CreatedAt, comment.CreatedAt)
	}
	if base != nil && base.CreatedAt == result.CreatedAt {
		result.IDs = append(result.IDs, base.IDs...)
	}
	for _, comment := range comments {
		if comment.CreatedAt == result.CreatedAt {
			result.IDs = append(result.IDs, comment.ID)
		}
	}
	slices.Sort(result.IDs)
	result.IDs = slices.Compact(result.IDs)
	return result
}

// ensure initializes the previous snapshot as the baseline for a new owner. The caller holds mu.
func (u *Updates) ensure(ctx context.Context, owner store.SourceUpdateOwner, connection *updateConnection) (store.SourceTargetRecord, store.SourceItem, error) {
	record, err := u.db.SourceTarget(ctx, owner.Target)
	if err != nil {
		return store.SourceTargetRecord{}, store.SourceItem{}, err
	}
	if record != nil {
		item, err := u.db.SourceItem(ctx, record.ItemID)
		if err != nil {
			return store.SourceTargetRecord{}, store.SourceItem{}, err
		}
		if item == nil {
			return store.SourceTargetRecord{}, store.SourceItem{}, protocol.Reject("source-none", "source-none")
		}
		if record.Generation != owner.Generation {
			comments, err := u.db.SourceComments(ctx, item.ID)
			if err != nil {
				return store.SourceTargetRecord{}, store.SourceItem{}, err
			}
			base := item.Checkpoint
			if base == nil {
				if initial := snapshotComments(owner.Snapshot); initial != nil {
					base = &initial.Checkpoint
				}
			}
			record.Generation = owner.Generation
			record.Baseline = updateCheckpoint(base, comments)
			if len(comments) != 0 {
				record.Seen = comments[len(comments)-1].Sequence
			}
			if err := u.db.SaveSourceTarget(ctx, *record); err != nil {
				return store.SourceTargetRecord{}, store.SourceItem{}, err
			}
		}
		return *record, *item, nil
	}

	binding := ""
	if connection != nil {
		binding = connection.binding
	}
	source := owner.Source
	id := hashJSON([]string{source.Provider, source.Instance, binding, source.Key})
	item, err := u.db.SourceItem(ctx, id)
	if err != nil {
		return store.SourceTargetRecord{}, store.SourceItem{}, err
	}
	initial := snapshotComments(owner.Snapshot)
	if item == nil {
		item = &store.SourceItem{ID: id, Source: source, Binding: binding, Snapshot: owner.Snapshot}
		if initial != nil {
			item.Checkpoint = &initial.Checkpoint
		}
	}
	record = &store.SourceTargetRecord{Target: owner.Target, ItemID: id, Watching: true, Generation: owner.Generation}
	var comments []plugin.Comment
	if initial != nil {
		record.Baseline, comments = &initial.Checkpoint, initial.Comments
	}
	if err := u.db.SaveSourcePage(ctx, *item, comments, []store.SourceTargetRecord{*record}); err != nil {
		return store.SourceTargetRecord{}, store.SourceItem{}, err
	}
	return *record, *item, nil
}

type updateRecords struct {
	owner      store.SourceUpdateOwner
	target     store.SourceTargetRecord
	item       store.SourceItem
	comments   []store.StoredSourceComment
	deliveries []store.SourceDelivery
	reserved   map[string]bool
}

func (u *Updates) records(ctx context.Context, owner store.SourceUpdateOwner, connection *updateConnection) (updateRecords, error) {
	u.mu.Lock()
	target, item, err := u.ensure(ctx, owner, connection)
	u.mu.Unlock()
	if err != nil {
		return updateRecords{}, err
	}
	comments, err := u.db.SourceComments(ctx, item.ID)
	if err != nil {
		return updateRecords{}, err
	}
	comments = slices.DeleteFunc(comments, func(comment store.StoredSourceComment) bool {
		return target.Baseline == nil || comment.CreatedAt < target.Baseline.CreatedAt ||
			comment.CreatedAt == target.Baseline.CreatedAt && slices.Contains(target.Baseline.IDs, comment.ID)
	})
	deliveries, err := u.db.SourceDeliveries(ctx, target.Target)
	if err != nil {
		return updateRecords{}, err
	}
	reserved := make(map[string]bool)
	for _, delivery := range deliveries {
		if delivery.State == "cancelled" || delivery.State == "failed" {
			continue
		}
		for _, id := range delivery.CommentIDs {
			reserved[id] = true
		}
	}
	return updateRecords{owner: owner, target: target, item: item, comments: comments, deliveries: deliveries, reserved: reserved}, nil
}

func (u *Updates) summary(data updateRecords, connection *updateConnection) UpdateSummary {
	task := data.target
	item := data.item
	states := make([][3]any, 0, len(data.deliveries))
	for _, delivery := range data.deliveries {
		states = append(states, [3]any{delivery.ID, delivery.State, delivery.Error})
	}
	summary := UpdateSummary{
		Revision: hashJSON([]any{item.RefreshedAt, states}),
		Target:   task.Target, Watching: task.Watching, SendBlocker: data.owner.SendBlocker,
		RefreshedAt: item.RefreshedAt, Problem: item.Problem,
	}
	if connection != nil {
		summary.Active = data.owner.Active && task.Watching && !item.Blocked
		summary.Supported = connection.provider.CommentSync == 1
		if item.Binding != "" && item.Binding != connection.binding {
			message := "来源站点或账号已改变，请使用原来源恢复连接"
			summary.Problem = &message
			summary.Active = false
		}
	}
	for _, comment := range data.comments {
		if comment.Sequence > task.Seen {
			summary.Unread++
		}
		if !data.reserved[comment.ID] {
			summary.Pending++
		}
		summary.Through = comment.Sequence
	}
	u.mu.Lock()
	summary.Refreshing = u.running[item.ID] != nil
	u.mu.Unlock()
	return summary
}

func (u *Updates) Summaries(ctx context.Context) ([]UpdateSummary, error) {
	owners, err := u.db.SourceUpdateOwners(ctx, nil)
	if err != nil {
		return nil, err
	}
	summaries := make([]UpdateSummary, 0, len(owners))
	connections := make(map[Ref]*updateConnection)
	for _, owner := range owners {
		ref := Ref{owner.Source.Provider, owner.Source.Instance}
		connection, found := connections[ref]
		if !found {
			connection = u.connection(ctx, ref)
			connections[ref] = connection
		}
		data, err := u.records(ctx, owner, connection)
		if err != nil {
			return nil, err
		}
		summaries = append(summaries, u.summary(data, connection))
	}
	return summaries, nil
}

func (u *Updates) load(ctx context.Context, target store.SourceTarget) (updateRecords, *updateConnection, error) {
	owner, err := u.owner(ctx, target)
	if err != nil {
		return updateRecords{}, nil, err
	}
	connection := u.connection(ctx, Ref{owner.Source.Provider, owner.Source.Instance})
	data, err := u.records(ctx, owner, connection)
	return data, connection, err
}

func (u *Updates) Page(ctx context.Context, target store.SourceTarget, before *int64) (UpdatePage, error) {
	data, connection, err := u.load(ctx, target)
	if err != nil {
		return UpdatePage{}, err
	}
	end := len(data.comments)
	if before != nil {
		end, _ = slices.BinarySearchFunc(data.comments, *before, func(value store.StoredSourceComment, limit int64) int {
			switch {
			case value.Sequence < limit:
				return -1
			case value.Sequence > limit:
				return 1
			default:
				return 0
			}
		})
	}
	start := max(0, end-50)
	page := UpdatePage{Summary: u.summary(data, connection), Comments: []UpdateComment{}, Deliveries: []store.SourceDeliveryInfo{}}
	for _, comment := range data.comments[start:end] {
		page.Comments = append(page.Comments, UpdateComment{StoredSourceComment: comment, Pending: !data.reserved[comment.ID]})
	}
	if start > 0 {
		page.Next = &data.comments[start].Sequence
	}
	for _, delivery := range data.deliveries[max(0, len(data.deliveries)-20):] {
		page.Deliveries = append(page.Deliveries, delivery.SourceDeliveryInfo)
	}
	return page, nil
}

func (u *Updates) reviseTarget(ctx context.Context, target store.SourceTarget, change func(*store.SourceTargetRecord)) (UpdateSummary, error) {
	u.mu.Lock()
	record, err := u.db.SourceTarget(ctx, target)
	if err == nil && record != nil {
		change(record)
		err = u.db.SaveSourceTarget(ctx, *record)
	}
	u.mu.Unlock()
	if err != nil {
		return UpdateSummary{}, err
	}
	data, connection, err := u.load(ctx, target)
	if err != nil {
		return UpdateSummary{}, err
	}
	u.signal()
	return u.summary(data, connection), nil
}

func (u *Updates) Watching(ctx context.Context, target store.SourceTarget, watching bool) (UpdateSummary, error) {
	if _, _, err := u.load(ctx, target); err != nil {
		return UpdateSummary{}, err
	}
	summary, err := u.reviseTarget(ctx, target, func(record *store.SourceTargetRecord) { record.Watching = watching })
	if err == nil && watching {
		u.background.start(u.ctx, func() { _, _ = u.Refresh(u.ctx, target) })
	}
	return summary, err
}

func (u *Updates) Seen(ctx context.Context, target store.SourceTarget, through int64) (UpdateSummary, error) {
	data, connection, err := u.load(ctx, target)
	if err != nil {
		return UpdateSummary{}, err
	}
	latest := u.summary(data, connection).Through
	return u.reviseTarget(ctx, target, func(record *store.SourceTargetRecord) {
		record.Seen = max(record.Seen, min(through, latest))
	})
}

func (u *Updates) signal() {
	select {
	case u.notify <- struct{}{}:
	default:
	}
}

func (u *Updates) ConnectionsChanged() {
	u.signal()
	select {
	case u.wake <- struct{}{}:
	default:
	}
}
