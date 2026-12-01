package core

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"helico/internal/git"
	"helico/internal/store"
)

type managedWorktree struct {
	Path                 string                     `json:"path"`
	Repo                 *string                    `json:"repo"`
	Branch               *string                    `json:"branch"`
	TaskID               *string                    `json:"taskId"`
	ConversationID       *string                    `json:"conversationId"`
	ConversationArchived bool                       `json:"conversationArchived"`
	AgentCall            *worktreeCall              `json:"agentCall"`
	Planning             bool                       `json:"planning"`
	Changes              *int                       `json:"changes"`
	Unmerged             *unmergedCommits           `json:"unmerged"`
	PullRequest          *store.WorktreePullRequest `json:"pullRequest"`
	Alone                bool                       `json:"alone"`
	InUse                bool                       `json:"inUse"`
	Locked               bool                       `json:"locked"`
	TouchedAt            int64                      `json:"touchedAt"`
	Size                 *int64                     `json:"size"`
}

type worktreeCall struct {
	ID       string `json:"id"`
	ParentID string `json:"parentId"`
	Open     bool   `json:"open"`
}

type unmergedCommits struct {
	Count int    `json:"count"`
	Into  string `json:"into"`
}

type managedCheckout struct {
	path, shortID string
	planning      bool
}

type worktreeInspection struct {
	compareOrigin bool
	idleOnly      bool
}

func managedCheckouts(root string) ([]managedCheckout, error) {
	checkouts := make([]managedCheckout, 0)
	owners, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return checkouts, nil
	}
	if err != nil {
		return nil, err
	}
	linked := func(path string) bool {
		info, err := os.Stat(filepath.Join(path, ".git"))
		return err == nil && info.Mode().IsRegular()
	}
	for _, owner := range owners {
		if !owner.IsDir() {
			continue
		}
		ownerDir := filepath.Join(root, owner.Name())
		if linked(ownerDir) {
			checkouts = append(checkouts, managedCheckout{ownerDir, owner.Name(), false})
			continue
		}
		projects, _ := os.ReadDir(ownerDir)
		for _, project := range projects {
			if !project.IsDir() {
				continue
			}
			path := filepath.Join(ownerDir, project.Name())
			if project.Name() == ".planning" {
				planning, _ := os.ReadDir(path)
				for _, candidate := range planning {
					checkout := filepath.Join(path, candidate.Name())
					if candidate.IsDir() && linked(checkout) {
						checkouts = append(checkouts, managedCheckout{checkout, owner.Name(), true})
					}
				}
			} else if linked(path) {
				checkouts = append(checkouts, managedCheckout{path, owner.Name(), false})
			}
		}
	}
	return checkouts, nil
}

func (s *Server) listManagedWorktrees(ctx context.Context) ([]managedWorktree, error) {
	worktrees, err := s.inspectManagedWorktrees(ctx, worktreeInspection{compareOrigin: true})
	if err == nil {
		s.countWorktreeSizes(worktrees)
	}
	return worktrees, err
}

func (s *Server) inspectManagedWorktrees(ctx context.Context, options worktreeInspection) ([]managedWorktree, error) {
	checkouts, err := managedCheckouts(filepath.Join(s.dataHome, "worktrees"))
	if err != nil || len(checkouts) == 0 {
		return []managedWorktree{}, err
	}
	tasks, err := s.db.Tasks(ctx, "")
	if err != nil {
		return nil, err
	}
	conversations, err := s.listConversations(ctx, store.ConversationFilter{IncludeTasks: true, IncludeDelegates: true})
	if err != nil {
		return nil, err
	}
	calls, err := s.db.AgentCallWorktrees(ctx)
	if err != nil {
		return nil, err
	}
	var pullRequests map[string]map[string]store.WorktreePullRequest
	if options.compareOrigin {
		pullRequests, err = s.db.WorktreePullRequests(ctx)
		if err != nil {
			return nil, err
		}
	}
	callByPath := make(map[string]store.AgentCallWorktree, len(calls))
	for _, call := range calls {
		callByPath[worktreePathKey(call.Dir)] = call
	}
	taskByPath, taskByPrefix := make(map[string]string), make(map[string]string)
	for _, task := range tasks {
		taskByPrefix[worktreeShortID(task.ID)] = task.ID
		for _, repo := range task.Repos {
			if repo.WorktreePath != nil {
				taskByPath[worktreePathKey(*repo.WorktreePath)] = task.ID
			}
		}
	}
	inUse := make(map[string]bool)
	s.taskWrites.Lock()
	for id := range s.taskOperations {
		inUse[id] = true
	}
	s.taskWrites.Unlock()
	users := make(map[string][]store.Conversation)
	for _, conversation := range conversations {
		running := conversation.Starting || conversation.Chat != nil && conversation.Chat.Turn == "running"
		if conversation.TaskID != nil {
			inUse[*conversation.TaskID] = inUse[*conversation.TaskID] || running
			continue
		}
		var paths []string
		if json.Unmarshal(conversation.ProjectPaths, &paths) == nil {
			for _, path := range paths {
				key := worktreePathKey(path)
				users[key] = append(users[key], conversation)
			}
		}
	}
	worktrees := make([]managedWorktree, len(checkouts))
	var inspections sync.WaitGroup
	limit := make(chan struct{}, 4)
	for index, checkout := range checkouts {
		if ctx.Err() != nil {
			break
		}
		key := worktreePathKey(checkout.path)
		taskID := taskByPath[key]
		if taskID == "" {
			taskID = taskByPrefix[checkout.shortID]
		}
		owner := managedWorktreeOwner(users[key], checkout.shortID)
		call, isCall := callByPath[key]
		if options.idleOnly && (taskID != "" || checkout.planning || isCall || owner != nil && owner.ArchivedAt == nil) {
			continue
		}
		limit <- struct{}{}
		inspections.Go(func() {
			defer func() { <-limit }()
			worktree := inspectManagedWorktree(ctx, checkout)
			if options.compareOrigin {
				worktree.Unmerged = worktreeUnmergedCommits(ctx, checkout.path)
			}
			if taskID != "" {
				worktree.TaskID = &taskID
				worktree.InUse = inUse[taskID]
				if worktree.Branch != nil {
					if pull, exists := pullRequests[taskID][*worktree.Branch]; exists {
						worktree.PullRequest = &pull
					}
				}
			} else if owner != nil {
				worktree.ConversationID = &owner.ID
				worktree.ConversationArchived = owner.ArchivedAt != nil
				worktree.InUse = owner.Starting || owner.Chat != nil && owner.Chat.Turn == "running"
			}
			if isCall && worktree.TaskID == nil {
				worktree.AgentCall = &worktreeCall{ID: call.ID, ParentID: call.ParentID, Open: call.Open}
				if worktree.ConversationID == nil && call.ConversationID != "" {
					worktree.ConversationID = &call.ConversationID
				}
				worktree.ConversationArchived = false
				worktree.InUse = worktree.InUse || call.Open
			}
			if _, setup := s.worktreeSetups.Load(key); setup {
				worktree.InUse = true
			}
			worktrees[index] = worktree
		})
	}
	inspections.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(worktrees, func(tree managedWorktree) bool { return tree.Path == "" }), nil
}

func worktreeShortID(id string) string {
	return id[:min(len(id), 8)]
}

func worktreePathKey(path string) string {
	if real, err := resolveWorktreePath(path); err == nil {
		path = real
	}
	path = filepath.Clean(path)
	if runtime.GOOS == "windows" {
		path = strings.ToLower(path)
	}
	return path
}

func managedWorktreeOwner(users []store.Conversation, shortID string) *store.Conversation {
	if len(users) == 0 {
		return nil
	}
	rank := func(conversation store.Conversation) int {
		var value int
		if conversation.ArchivedAt != nil {
			value += 2
		}
		if worktreeShortID(conversation.ID) != shortID &&
			(conversation.TaskID == nil || worktreeShortID(*conversation.TaskID) != shortID) {
			value++
		}
		return value
	}
	owner := slices.MinFunc(users, func(a, b store.Conversation) int {
		// The store already orders conversations from the most recently active.
		return rank(a) - rank(b)
	})
	return &owner
}

func inspectManagedWorktree(ctx context.Context, checkout managedCheckout) managedWorktree {
	path := checkout.path
	result := managedWorktree{Path: path, Planning: checkout.planning, TouchedAt: time.Now().UnixMilli()}
	status := git.Read(ctx, path, "status", "--porcelain=v2", "--branch")
	if status != "" {
		changes := 0
		for line := range strings.SplitSeq(status, "\n") {
			if head, found := strings.CutPrefix(line, "# branch.head "); found && head != "(detached)" {
				result.Branch = &head
			}
			if line != "" && !strings.HasPrefix(line, "#") {
				changes++
			}
		}
		result.Changes = &changes
		if result.Branch == nil {
			result.Alone = git.Read(ctx, path, "for-each-ref", "--contains", "HEAD", "--count=1", "--format=%(refname)") == ""
		}
	}
	result.Repo = optionalText(filepath.ToSlash(worktreeRepository(ctx, path)))
	if info, err := os.Stat(path); err == nil {
		result.TouchedAt = info.ModTime().UnixMilli()
	}
	if gitDir := git.Read(ctx, path, "rev-parse", "--absolute-git-dir"); gitDir != "" {
		if info, err := os.Stat(filepath.Join(gitDir, "index")); err == nil {
			result.TouchedAt = info.ModTime().UnixMilli()
		}
		_, err := os.Stat(filepath.Join(gitDir, "locked"))
		result.Locked = err == nil
	}
	return result
}

func worktreeUnmergedCommits(ctx context.Context, path string) *unmergedCommits {
	into := git.OriginDefault(ctx, path)
	if into == "" {
		return nil
	}
	count, err := strconv.Atoi(git.Read(ctx, path, "rev-list", "--count", into+"..HEAD"))
	if err != nil {
		return nil
	}
	return &unmergedCommits{Count: count, Into: strings.TrimPrefix(into, "refs/remotes/")}
}

func worktreeRepository(ctx context.Context, dir string) string {
	common := git.Read(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if common == "" {
		return ""
	}
	common = filepath.Clean(common)
	if filepath.Base(common) == ".git" {
		return filepath.Dir(common)
	}
	return common
}

type worktreeSize struct {
	bytes     *int64
	checkedAt time.Time
}

type worktreeSizeCache struct {
	mu       sync.Mutex
	entries  map[string]worktreeSize
	counting bool
}

func (s *Server) countWorktreeSizes(worktrees []managedWorktree) {
	cache := &s.worktreeSizes
	cache.mu.Lock()
	defer cache.mu.Unlock()
	const ttl = 10 * time.Minute
	now := time.Now()
	var stale []string
	for i := range worktrees {
		known := cache.entries[worktrees[i].Path]
		worktrees[i].Size = known.bytes
		if now.Sub(known.checkedAt) > ttl {
			stale = append(stale, worktrees[i].Path)
		}
	}
	if cache.counting || len(stale) == 0 {
		return
	}
	cache.counting = true
	if cache.entries == nil {
		cache.entries = make(map[string]worktreeSize)
	}
	go func() {
		for _, path := range stale {
			if s.ctx.Err() != nil {
				break
			}
			bytes := worktreeDiskUsage(s.ctx, path)
			cache.mu.Lock()
			cache.entries[path] = worktreeSize{bytes: bytes, checkedAt: time.Now()}
			cache.mu.Unlock()
		}
		cache.mu.Lock()
		cache.counting = false
		cache.mu.Unlock()
		if s.ctx.Err() == nil {
			s.broadcast("worktrees.changed", struct{}{})
		}
	}()
}

func worktreeDiskUsage(ctx context.Context, path string) *int64 {
	if runtime.GOOS != "windows" {
		command := exec.CommandContext(ctx, "du", "-sk", path)
		command.WaitDelay = time.Second
		output, _ := command.Output()
		if prefix, _, found := strings.Cut(string(output), "\t"); found {
			if kibibytes, err := strconv.ParseInt(prefix, 10, 64); err == nil {
				bytes := kibibytes * 1024
				return &bytes
			}
		}
	}
	var bytes int64
	err := filepath.WalkDir(path, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !entry.IsDir() {
			if info, err := entry.Info(); err == nil {
				bytes += info.Size()
			}
		}
		return nil
	})
	if err != nil {
		return nil
	}
	return &bytes
}
