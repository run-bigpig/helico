package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"helico/internal/protocol"
	"helico/internal/store"
	"github.com/run-bigpig/helico-plugins/sdk/plugin"
)

const updatePollInterval = 15 * time.Minute

// Run polls for source updates and waits for background work after cancellation.
func (u *Updates) Run() {
	defer u.background.wait()
	u.background.start(u.ctx, u.emitChanges)
	u.background.start(u.ctx, u.deliverQueued)
	ticker := time.NewTicker(updatePollInterval)
	defer ticker.Stop()
	u.poll(false)
	for {
		select {
		case <-u.ctx.Done():
			return
		case <-ticker.C:
			u.poll(false)
		case <-u.wake:
			u.poll(true)
		}
	}
}

func (u *Updates) emitChanges() {
	last := []byte("[]")
	for {
		select {
		case <-u.ctx.Done():
			return
		case <-u.notify:
			summaries, err := u.Summaries(u.ctx)
			if err != nil {
				if u.ctx.Err() == nil {
					log.Printf("Source updates: %v", err)
				}
				continue
			}
			next, err := json.Marshal(summaries)
			if err == nil && !bytes.Equal(last, next) {
				last = next
				u.changed(summaries)
			}
		}
	}
}

func (u *Updates) poll(reset bool) {
	owners, err := u.db.SourceUpdateOwners(u.ctx, nil)
	if err != nil {
		if u.ctx.Err() == nil {
			log.Printf("Source updates: %v", err)
		}
		return
	}
	type job struct {
		owner      store.SourceUpdateOwner
		item       store.SourceItem
		ref        Ref
		connection *updateConnection
	}
	queue := make(chan job)
	var workers sync.WaitGroup
	for range cap(u.slots) {
		workers.Go(func() {
			for job := range queue {
				if done := u.start(job.owner, job.item, job.ref, job.connection); done != nil {
					select {
					case <-u.ctx.Done():
						return
					case <-done:
					}
				}
			}
		})
	}
	defer func() {
		close(queue)
		workers.Wait()
	}()

	connections := make(map[Ref]*updateConnection)
	scheduled := make(map[string]bool)
	for _, owner := range owners {
		ref := Ref{owner.Source.Provider, owner.Source.Instance}
		connection, found := connections[ref]
		if !found {
			connection = u.connection(u.ctx, ref)
			connections[ref] = connection
		}
		u.mu.Lock()
		target, item, err := u.ensure(u.ctx, owner, connection)
		if err == nil && reset && connection != nil && (item.Binding == "" || item.Binding == connection.binding) &&
			u.running[item.ID] == nil && (item.Blocked || item.RetryAt != 0) {
			item.Blocked, item.RetryAt = false, 0
			err = u.db.SaveSourcePage(u.ctx, item, nil, nil)
		}
		u.mu.Unlock()
		if err != nil {
			if u.ctx.Err() == nil {
				log.Printf("Source updates: %v", err)
			}
			continue
		}
		if !owner.Active || !target.Watching || connection == nil || connection.provider.CommentSync != 1 ||
			item.Binding != "" && item.Binding != connection.binding ||
			item.Blocked || item.RetryAt > time.Now().UnixMilli() || scheduled[item.ID] {
			continue
		}
		scheduled[item.ID] = true
		select {
		case queue <- job{owner: owner, item: item, ref: ref, connection: connection}:
		case <-u.ctx.Done():
			return
		}
	}
	u.signal()
}

func (u *Updates) Refresh(ctx context.Context, target store.SourceTarget) (UpdateSummary, error) {
	data, connection, err := u.load(ctx, target)
	if err != nil {
		return UpdateSummary{}, err
	}
	if connection == nil || connection.provider.CommentSync != 1 || !data.owner.Active ||
		data.item.Binding != "" && data.item.Binding != connection.binding {
		return u.summary(data, connection), nil
	}
	ref := Ref{data.owner.Source.Provider, data.owner.Source.Instance}
	if done := u.start(data.owner, data.item, ref, connection); done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return UpdateSummary{}, ctx.Err()
		}
		data, connection, err = u.load(ctx, target)
		if err != nil {
			return UpdateSummary{}, err
		}
	}
	return u.summary(data, connection), nil
}

func (u *Updates) start(owner store.SourceUpdateOwner, item store.SourceItem, ref Ref, connection *updateConnection) <-chan struct{} {
	u.mu.Lock()
	defer u.mu.Unlock()
	if done := u.running[item.ID]; done != nil {
		return done
	}
	// Check the persisted attempt while admitting the next refresh. Concurrent callers may have
	// obtained the same older item before the preceding refresh finished.
	current, err := u.db.SourceItem(u.ctx, item.ID)
	if err != nil || current == nil || time.Now().UnixMilli()-current.AttemptedAt < 10_000 && current.Continuation == nil {
		return nil
	}
	done := make(chan struct{})
	u.running[item.ID] = done
	slots := u.instanceSlots[ref]
	if slots == nil {
		slots = make(chan struct{}, 2)
		u.instanceSlots[ref] = slots
	}
	if !u.background.start(u.ctx, func() { u.run(owner, *current, connection, slots, done) }) {
		delete(u.running, item.ID)
		return nil
	}
	u.signal()
	return done
}

func (u *Updates) run(owner store.SourceUpdateOwner, item store.SourceItem, connection *updateConnection, slots chan struct{}, done chan struct{}) {
	defer func() {
		u.mu.Lock()
		delete(u.running, item.ID)
		close(done)
		u.mu.Unlock()
		u.signal()
	}()
	ctx := connection.state.ctx
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-ctx.Done():
		return
	}
	select {
	case u.slots <- struct{}{}:
		defer func() { <-u.slots }()
	case <-ctx.Done():
		return
	}

	item.AttemptedAt = time.Now().UnixMilli()
	if err := u.savePage(ctx, item, nil, nil); err != nil {
		if ctx.Err() == nil {
			log.Printf("Source updates: %v", err)
		}
		return
	}
	continuation, err := u.sync(ctx, &item, connection)
	if err != nil && ctx.Err() == nil {
		u.recordFailure(ctx, item, err)
	}
	if continuation && ctx.Err() == nil {
		u.background.start(u.ctx, func() {
			timer := time.NewTimer(time.Second)
			defer timer.Stop()
			select {
			case <-u.ctx.Done():
				return
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			record, err := u.db.SourceTarget(ctx, owner.Target)
			if err == nil && record != nil && record.Watching {
				_, _ = u.Refresh(ctx, owner.Target)
			}
		})
	}
}

func (u *Updates) savePage(ctx context.Context, item store.SourceItem, comments []plugin.Comment, baseline *plugin.CommentCheckpoint) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	var changed []store.SourceTargetRecord
	if baseline != nil {
		targets, err := u.db.SourceTargetsForItem(ctx, item.ID)
		if err != nil {
			return err
		}
		for _, target := range targets {
			if target.Baseline == nil {
				owner, err := u.owner(ctx, target.Target)
				if err == nil && owner.Active {
					target.Baseline = baseline
					changed = append(changed, target)
				}
			}
		}
	}
	return u.db.SaveSourcePage(ctx, item, comments, changed)
}

func (u *Updates) sync(ctx context.Context, item *store.SourceItem, connection *updateConnection) (bool, error) {
	snapshot := item.Snapshot
	if item.Continuation == nil {
		detail, err := u.service.fetch(ctx, connection.sourceConnection, item.Source.Key, false, true)
		if err != nil {
			return false, err
		}
		snapshot = &detail.Snapshot
	}
	if snapshot == nil {
		return false, errors.New("来源未返回评论数据")
	}
	state := snapshotComments(snapshot)
	if state == nil {
		latest := mergeSnapshot(*snapshot, item.Snapshot)
		message := "来源无法提供稳定的评论标识，当前只更新原文快照"
		now := time.Now().UnixMilli()
		item.Snapshot, item.RefreshedAt, item.Problem = &latest, &now, &message
		if err := u.savePage(ctx, *item, nil, nil); err != nil {
			return false, err
		}
		return false, u.applySnapshot(ctx, *item)
	}
	if item.Binding == "" {
		item.Binding = connection.binding
	}
	if item.Checkpoint == nil {
		item.Checkpoint = &state.Checkpoint
	}
	latest := mergeSnapshot(*snapshot, item.Snapshot)
	item.Snapshot = &latest
	if err := u.savePage(ctx, *item, state.Comments, &state.Checkpoint); err != nil {
		return false, err
	}

	checkpoint := Checkpoint{CreatedAt: &item.Checkpoint.CreatedAt, IDs: item.Checkpoint.IDs}
	cursor := item.Continuation
	seen := make(map[string]bool)
	if cursor != nil {
		seen[*cursor] = true
	}
	for range 10 {
		page, err := u.service.comments(ctx, connection.sourceConnection, item.Source.Key, CommentOptions{Checkpoint: checkpoint, Continuation: cursor})
		if err != nil {
			return false, err
		}
		if page.Continuation != nil && (seen[*page.Continuation] || len(page.Comments) == 0) {
			return false, errors.New("来源返回了无效的评论分页")
		}
		cursor = page.Continuation
		item.Continuation = cursor
		comments := make([]plugin.Comment, 0, len(page.Comments))
		for _, value := range page.Comments {
			comment := plugin.Comment{
				ID: value.ID, Author: value.Author, CreatedAt: *value.CreatedAt, UpdatedAt: value.UpdatedAt,
				URL: value.URL, Markdown: value.Markdown, Truncated: value.Truncated,
			}
			for _, image := range value.Images {
				comment.Images = append(comment.Images, plugin.CommentImage{ID: image.ID, Name: image.Name})
			}
			comments = append(comments, comment)
		}
		if cursor == nil {
			item.Checkpoint = &plugin.CommentCheckpoint{CreatedAt: *page.Checkpoint.CreatedAt, IDs: page.Checkpoint.IDs}
		} else {
			seen[*cursor] = true
		}
		if err := u.savePage(ctx, *item, comments, nil); err != nil {
			return false, err
		}
		if cursor == nil {
			break
		}
	}
	now := time.Now().UnixMilli()
	item.RefreshedAt, item.Failures, item.RetryAt, item.Blocked, item.Problem = &now, 0, 0, false, nil
	if err := u.savePage(ctx, *item, nil, nil); err != nil {
		return false, err
	}
	return item.Continuation != nil, u.applySnapshot(ctx, *item)
}

func mergeSnapshot(latest protocol.SourceSnapshot, previous *protocol.SourceSnapshot) protocol.SourceSnapshot {
	if previous != nil && latest.ImagesFetchedAt == nil {
		latest.Images = previous.Images
		latest.ImagesFetchedAt = previous.ImagesFetchedAt
		latest.ImageReferences = previous.ImageReferences
		latest.InlineMarkdown = protocol.ClipText(bindSourceImages(latest.InlineMarkdown, latest.ImageReferences), 50_000)
		if latest.ImagesFetchedAt == nil {
			latest.ImagesFetchedAt = &previous.FetchedAt
		}
	}
	if latest.Images == nil {
		latest.Images = []protocol.TaskImage{}
	}
	return latest
}

func (u *Updates) applySnapshot(ctx context.Context, item store.SourceItem) error {
	targets, err := u.db.SourceTargetsForItem(ctx, item.ID)
	if err != nil {
		return err
	}
	for _, target := range targets {
		if target.Target.Kind != "task" {
			continue
		}
		task, err := u.db.ApplyWatchedSourceSnapshot(ctx, target.Target.ID, item.Source, *item.Snapshot)
		if err != nil {
			return err
		}
		if task != nil {
			u.taskChanged(*task)
		}
	}
	return nil
}

func (u *Updates) recordFailure(ctx context.Context, item store.SourceItem, failure error) {
	var problem *plugin.Problem
	if errors.As(failure, &problem) {
		switch strings.TrimPrefix(problem.Code, "source-") {
		case "auth-failed", "forbidden", "not-found":
			item.Blocked = true
		}
	}
	message := failure.Error()
	item.Failures++
	item.Continuation = nil
	item.RetryAt = time.Now().Add(updatePollInterval * (1 << min(item.Failures-1, 2))).UnixMilli()
	item.Problem = &message
	if err := u.savePage(ctx, item, nil, nil); err != nil && ctx.Err() == nil {
		log.Printf("Source updates: %v", err)
	}
}

func (u *Updates) Initial(ctx context.Context, target store.SourceTarget) {
	u.SeedSnapshot(ctx, target, nil)
}

func (u *Updates) SeedSnapshot(ctx context.Context, target store.SourceTarget, snapshot *protocol.SourceSnapshot) {
	owner, err := u.owner(ctx, target)
	if err != nil {
		return
	}
	if snapshot != nil {
		owner.Snapshot = snapshot
	}
	if owner.Snapshot == nil {
		return
	}
	connection := u.connection(ctx, Ref{owner.Source.Provider, owner.Source.Instance})
	u.mu.Lock()
	err = u.initial(ctx, owner, connection)
	u.mu.Unlock()
	if err != nil && ctx.Err() == nil {
		log.Printf("Source updates: %v", err)
	}
	u.signal()
}

func (u *Updates) initial(ctx context.Context, owner store.SourceUpdateOwner, connection *updateConnection) error {
	record, item, err := u.ensure(ctx, owner, connection)
	if err != nil {
		return err
	}
	if u.running[item.ID] != nil || item.Binding != "" && (connection == nil || item.Binding != connection.binding) {
		return nil
	}
	var comments []plugin.Comment
	changes := []store.SourceTargetRecord{}
	if initial := snapshotComments(owner.Snapshot); initial != nil {
		comments = initial.Comments
		if record.Baseline == nil {
			record.Baseline = &initial.Checkpoint
			changes = append(changes, record)
		}
		if item.Checkpoint == nil {
			item.Checkpoint = &initial.Checkpoint
		}
	}
	latest := mergeSnapshot(*owner.Snapshot, item.Snapshot)
	item.Snapshot = &latest
	return u.db.SaveSourcePage(ctx, item, comments, changes)
}
