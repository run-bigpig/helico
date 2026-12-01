package core

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"helico/internal/protocol"
)

const pullRequestWatchedInterval = 30 * time.Second
const pullRequestSweepInterval = 5 * time.Minute

type pullRequestCadence struct {
	next     time.Time
	interval time.Duration
	watched  time.Time
}

func (s *Server) StartPullRequests() {
	if s.pullRequestStarted.CompareAndSwap(false, true) {
		go s.monitorPullRequests()
	}
}

func (s *Server) wakePullRequests() {
	select {
	case s.pullRequestWake <- struct{}{}:
	default:
	}
}

func (s *Server) watchPullRequests(ctx context.Context, client *client, raw json.RawMessage) (any, error) {
	var input struct {
		TaskID string
		Open   *bool
	}
	if json.Unmarshal(raw, &input) != nil || input.TaskID == "" || input.Open == nil {
		return nil, invalid("expected a task and watch state")
	}
	task, err := s.db.Task(ctx, input.TaskID)
	if err != nil {
		return nil, err
	}
	if client != nil {
		if *input.Open {
			client.pullRequests.Store(task.ID, time.Now())
		} else {
			client.pullRequests.Delete(task.ID)
		}
	}
	s.wakePullRequests()
	return terminalOK, nil
}

func (s *Server) monitorPullRequests() {
	defer close(s.pullRequestDone)
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	cadence := make(map[string]pullRequestCadence)
	discovered := make(map[string]time.Time)
	for {
		now := time.Now()
		s.discoverChangedPullRequests(s.ctx, discovered, now)
		if err := s.pollPullRequests(s.ctx, cadence, now); err != nil && s.ctx.Err() == nil {
			log.Printf("Follow GitHub pull requests: %v", err)
		}
		select {
		case <-s.ctx.Done():
			return
		case <-s.pullRequestWake:
		case <-ticker.C:
		}
	}
}

const pullRequestDiscoverInterval = 2 * time.Minute

func (s *Server) queuePullRequestDiscovery(task protocol.Task) {
	if !s.pullRequestStarted.Load() || task.Status != protocol.Running && task.Status != protocol.Review {
		return
	}
	if slices.ContainsFunc(task.Repos, func(repo protocol.TaskRepo) bool {
		return !repo.Reference && repo.WorktreePath != nil && repo.Branch != nil
	}) {
		s.pullRequestDiscoveries.Store(task.ID, struct{}{})
		s.wakePullRequests()
	}
}

func (s *Server) discoverChangedPullRequests(ctx context.Context, last map[string]time.Time, now time.Time) {
	for id, at := range last {
		if now.Sub(at) >= pullRequestDiscoverInterval {
			delete(last, id)
		}
	}
	group := errgroup.Group{}
	group.SetLimit(4)
	s.pullRequestDiscoveries.Range(func(key, _ any) bool {
		if ctx.Err() != nil {
			return false
		}
		s.pullRequestDiscoveries.Delete(key)
		id := key.(string)
		if _, found := last[id]; !found {
			last[id] = now
			group.Go(func() error {
				s.discoverTaskPullRequests(ctx, id)
				return nil
			})
		}
		return true
	})
	_ = group.Wait()
}

func (s *Server) discoverTaskPullRequests(ctx context.Context, id string) {
	task, err := s.db.Task(ctx, id)
	if err != nil || task.Status != protocol.Running && task.Status != protocol.Review {
		return
	}
	for _, repo := range task.Repos {
		if repo.Reference || repo.WorktreePath == nil || repo.Branch == nil || *repo.Branch == "" {
			continue
		}
		saved, err := s.db.PullRequestLink(ctx, id, repo.Path)
		if err != nil || saved != nil {
			continue
		}
		if host, found := pullRequestRemote(ctx, *repo.WorktreePath); found {
			_, _ = s.lookupPullRequest(ctx, id, repo.Path, host, *repo.Branch)
		}
	}
}

func (s *Server) pollPullRequests(ctx context.Context, cadence map[string]pullRequestCadence, now time.Time) error {
	links, err := s.db.PullRequestLinks(ctx, "")
	if err != nil {
		return err
	}
	watching := map[string]time.Time{}
	s.clientsMu.Lock()
	for client := range s.clients {
		client.pullRequests.Range(func(key, value any) bool {
			id, watched := key.(string), value.(time.Time)
			if watched.After(watching[id]) {
				watching[id] = watched
			}
			return true
		})
	}
	s.clientsMu.Unlock()
	type duePullRequest struct {
		key  string
		link pullRequestLink
	}
	var due []duePullRequest
	present := map[string]bool{}
	for _, raw := range links {
		var link pullRequestLink
		if json.Unmarshal(raw, &link) != nil || link.Number <= 0 || link.Status != nil && link.Status.State != "open" {
			continue
		}
		key := link.TaskID + "\x00" + link.RepoPath + "\x00" + strconv.Itoa(link.Number)
		present[key] = true
		state, found := cadence[key]
		watched := watching[link.TaskID]
		if !found || state.watched != watched {
			state = pullRequestCadence{interval: pullRequestSweepInterval, watched: watched, next: now}
			if !watched.IsZero() {
				state.interval = pullRequestWatchedInterval
			} else if link.FetchedAt != nil && !link.Refreshing {
				state.next = time.UnixMilli(*link.FetchedAt).Add(state.interval)
			}
			cadence[key] = state
		}
		if !state.next.After(now) {
			due = append(due, duePullRequest{key, link})
		}
	}
	for key := range cadence {
		if !present[key] {
			delete(cadence, key)
		}
	}
	slices.SortStableFunc(due, func(a, b duePullRequest) int {
		first, second := !watching[a.link.TaskID].IsZero(), !watching[b.link.TaskID].IsZero()
		if first != second {
			if first {
				return -1
			}
			return 1
		}
		return strings.Compare(a.key, b.key)
	})
	group := errgroup.Group{}
	group.SetLimit(4)
	next := make([]pullRequestCadence, len(due))
	for index, item := range due {
		if ctx.Err() != nil {
			break
		}
		state := cadence[item.key]
		group.Go(func() error {
			fresh, err := s.refreshPullRequest(ctx, item.link)
			switch {
			case err != nil || fresh != nil && fresh.Problem != nil:
				state.interval = min(30*time.Minute, max(time.Minute, 2*state.interval))
			case state.watched.IsZero():
				state.interval = pullRequestSweepInterval
			case fresh != nil && bytes.Equal(encodeJSON(fresh.Status), encodeJSON(item.link.Status)):
				state.interval = min(2*time.Minute, 2*state.interval)
			default:
				state.interval = pullRequestWatchedInterval
			}
			state.next = now.Add(state.interval)
			next[index] = state
			return err
		})
	}
	err = group.Wait()
	for index, state := range next {
		if !state.next.IsZero() {
			cadence[due[index].key] = state
		}
	}
	return err
}
