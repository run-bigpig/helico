package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"helico/internal/fileops"
	"helico/internal/git"
	"helico/internal/protocol"
)

type taskStartPoint struct {
	Ref    string  `json:"ref"`
	Commit string  `json:"commit"`
	Note   *string `json:"note"`
	At     int64   `json:"at"`
}

func fetchStartRef(ctx context.Context, top, ref string) bool {
	remote, branch, ok := strings.Cut(strings.TrimPrefix(ref, "refs/remotes/"), "/")
	if !ok || branch == "" || !slices.Contains(strings.Split(git.Read(ctx, top, "remote"), "\n"), remote) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := git.Command(ctx, "-C", top, "fetch", "--no-tags", "--quiet", "--", remote, "+refs/heads/"+branch+":"+ref)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	return cmd.Run() == nil
}

func resolveTaskStart(ctx context.Context, top string, picked *string, stacked string, at int64) (taskStartPoint, bool, error) {
	ref, name, note := "HEAD", "", ""
	var commit string
	switch {
	case picked != nil && *picked != "HEAD":
		ref = *picked
		name = strings.TrimPrefix(strings.TrimPrefix(ref, "refs/heads/"), "refs/remotes/")
		commit = git.Commit(ctx, top, ref)
		if commit == "" {
			return taskStartPoint{}, false, protocol.Reject("start-not-found", fmt.Sprintf("%s is not a branch in %s", name, top))
		}
	case picked == nil && stacked != "":
		ref, name = "refs/heads/"+stacked, stacked
	case picked == nil:
		if origin := git.OriginDefault(ctx, top); origin != "" {
			ref, name = origin, strings.TrimPrefix(origin, "refs/remotes/")
		} else {
			note = "no-remote-default"
		}
	}
	if strings.HasPrefix(ref, "refs/remotes/") {
		if !fetchStartRef(ctx, top, ref) {
			note = "fetch-failed"
		}
		commit = "" // The fetch may have updated the selected ref.
	}
	if err := ctx.Err(); err != nil {
		return taskStartPoint{}, false, err
	}
	if ref == "HEAD" {
		name = git.HeadName(ctx, top)
	}
	if commit == "" {
		commit = git.Commit(ctx, top, ref)
	}
	if commit == "" {
		if name == "" {
			name = ref
		}
		return taskStartPoint{}, false, protocol.Reject("start-not-found", fmt.Sprintf("%s is not a commit in %s", name, top))
	}
	if name == "" {
		name = commit[:min(len(commit), 7)]
	}
	return taskStartPoint{Ref: name, Commit: commit, Note: optionalText(note), At: at}, ref == "HEAD", nil
}

var (
	nonSlug = regexp.MustCompile(`[^a-z0-9]+`)
	nonKey  = regexp.MustCompile(`[^A-Za-z0-9_-]+`)
)

func taskSlug(title string) string {
	slug := nonSlug.ReplaceAllString(strings.ToLower(title), "-")
	return strings.Trim(slug[:min(len(slug), 40)], "-")
}

func taskBranch(task protocol.Task, shortID string) string {
	var source struct{ Key string }
	_ = json.Unmarshal(task.Source, &source)
	key := strings.Trim(nonKey.ReplaceAllString(source.Key, "-"), "-")
	key = key[:min(len(key), 40)]
	slug := taskSlug(task.Title)
	if task.Slug != nil {
		slug = *task.Slug
	}
	branch := "helico/"
	if key != "" {
		branch += key + "-"
	}
	branch += shortID
	if slug != "" {
		branch += "-" + slug
	}
	return branch
}

func uniqueWorktreeName(base string, taken map[string]bool) string {
	name := base
	for suffix := 2; taken[name]; suffix++ {
		name = base + "-" + strconv.Itoa(suffix)
	}
	taken[name] = true
	return name
}

func worktreeGit(ctx context.Context, dir string, args ...string) error {
	cmd := git.Command(ctx, append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	message := strings.TrimSpace(string(out))
	if message == "" {
		message = fmt.Sprintf("git %s failed: %v", strings.Join(args, " "), err)
	}
	return protocol.Reject("worktree-failed", message)
}

func addWorktree(ctx context.Context, top, path string, args ...string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	command := append([]string{"worktree", "add"}, args...)
	err := worktreeGit(ctx, top, command...)
	if err == nil || ctx.Err() != nil {
		return err
	}
	// A missing checkout can still be registered with Git. Retry only when Git clears that path.
	if _, statErr := os.Lstat(path); os.IsNotExist(statErr) && worktreeGit(ctx, top, "worktree", "remove", "--", path) == nil {
		return worktreeGit(ctx, top, command...)
	}
	return err
}

func linkedCheckout(ctx context.Context, top, checkout string) bool {
	if !fileops.SameDirectory(git.Root(ctx, checkout), checkout) {
		return false
	}
	args := []string{"rev-parse", "--path-format=absolute", "--git-common-dir"}
	common := git.Read(ctx, top, args...)
	return fileops.SameDirectory(common, git.Read(ctx, checkout, args...))
}

type taskWorkspace struct {
	CWD           string
	ExtraDirs     []string
	ReferenceDirs []string
	Repos         []protocol.TaskRepo
	Planning      map[string]taskStartPoint
	Landed        map[string]bool
	Created       map[string]string
}

type workspaceRepo struct {
	protocol.TaskRepo
	top string
}

func workspaceRepos(ctx context.Context, task protocol.Task, planning bool) ([]workspaceRepo, error) {
	if len(task.Repos) == 0 {
		return nil, protocol.Reject("missing-repo", "missing-repo")
	}
	repos := make([]workspaceRepo, 0, len(task.Repos))
	tops := map[string]bool{}
	for index, repo := range task.Repos {
		if !fileops.IsDirectory(repo.Path) {
			return nil, protocol.Reject("repo-not-found", "repo path does not exist: "+repo.Path)
		}
		repo.Reference = index > 0 && repo.Reference
		top := git.Root(ctx, repo.Path)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !planning && !repo.Reference {
			if top == "" && len(task.Repos) > 1 {
				return nil, protocol.Reject("repo-not-git", "every repo of a multi-repo task must be a git repo: "+repo.Path)
			}
			if top != "" && tops[top] {
				return nil, protocol.Reject("repo-duplicate", "two entries point into the same git repo")
			}
			tops[top] = true
		}
		repos = append(repos, workspaceRepo{TaskRepo: repo, top: top})
	}
	return repos, nil
}

func (ws *taskWorkspace) addDir(dir string, reference bool) {
	switch {
	case ws.CWD == "":
		ws.CWD = dir
	case reference:
		ws.ReferenceDirs = append(ws.ReferenceDirs, dir)
	default:
		ws.ExtraDirs = append(ws.ExtraDirs, dir)
	}
}

// planOnly keeps unfinished dependencies on branchless checkouts. An execution start can
// pin a ref to the commit from which the approved plan was made.
func prepareTaskWorkspace(ctx context.Context, task protocol.Task, repos []workspaceRepo, dependencies []protocol.Task,
	root string, planOnly, refresh bool, pinned map[string]string, at int64) (taskWorkspace, error) {
	ws := taskWorkspace{ExtraDirs: []string{}, ReferenceDirs: []string{}, Created: map[string]string{}}
	shortID := task.ID[:min(len(task.ID), 8)]
	if shortID == "" || shortID == "." || shortID == ".." || strings.ContainsAny(shortID, "/\\:") {
		return ws, protocol.Reject("invalid-task", "invalid task ID")
	}
	stackable := dependencyBranches(ctx, dependencies)
	taskDir := filepath.Join(root, shortID)
	taken := map[string]bool{}
	if planOnly {
		taskDir = filepath.Join(taskDir, ".planning")
		ws.Planning = map[string]taskStartPoint{}
		ws.Landed = map[string]bool{}
	} else {
		for _, repo := range repos {
			if repo.WorktreePath != nil {
				taken[filepath.Base(*repo.WorktreePath)] = true
			}
		}
	}
	branch := taskBranch(task, shortID)
	for _, repo := range repos {
		dir := repo.Path
		if planOnly {
			if !repo.Reference && repo.top != "" {
				checkout := filepath.Join(taskDir, uniqueWorktreeName(filepath.Base(repo.top), taken))
				var err error
				dir, err = planningCheckout(ctx, repo, checkout, stackable.only(repo.top), refresh, at, ws.Planning)
				if err != nil {
					return ws, err
				}
			}
		} else {
			switch {
			case repo.Reference:
				repo.WorktreePath, repo.Branch, repo.StartRef, repo.Start = nil, nil, nil, json.RawMessage("null")
			case repo.WorktreePath != nil && fileops.IsDirectory(*repo.WorktreePath):
				dir = *repo.WorktreePath
			case repo.top == "":
				repo.WorktreePath, repo.Branch, repo.Start = nil, nil, json.RawMessage("null")
			default:
				if repo.WorktreePath == nil {
					dir = filepath.Join(taskDir, uniqueWorktreeName(filepath.Base(repo.top), taken))
				} else {
					dir = *repo.WorktreePath
				}
				if repo.Branch == nil {
					repo.Branch = &branch
				}
				existed := fileops.IsDirectory(dir)
				if err := executionCheckout(ctx, &repo, dir, stackable.only(repo.top), pinned[repo.Path], at); err != nil {
					return ws, err
				}
				if !existed {
					ws.Created[dir] = repo.top
				}
				repo.WorktreePath = &dir
			}
			ws.Repos = append(ws.Repos, repo.TaskRepo)
		}
		ws.addDir(dir, repo.Reference)
	}
	if planOnly {
		for _, dependency := range dependencies {
			if dependency.Status != protocol.Done && dependency.Status != protocol.Review {
				continue
			}
			for _, repo := range dependency.Repos {
				if repo.Branch == nil || ws.Landed[*repo.Branch] {
					continue
				}
				for _, dir := range append(append([]string{ws.CWD}, ws.ExtraDirs...), ws.ReferenceDirs...) {
					if worktreeGit(ctx, dir, "merge-base", "--is-ancestor", "refs/heads/"+*repo.Branch, "HEAD") == nil {
						ws.Landed[*repo.Branch] = true
						break
					}
				}
			}
		}
	} else if len(repos) > 1 {
		if err := os.MkdirAll(taskDir, 0700); err != nil {
			return ws, err
		}
	}
	return ws, ctx.Err()
}

func planningCheckout(ctx context.Context, repo workspaceRepo, checkout, stacked string, refresh bool,
	at int64, starts map[string]taskStartPoint) (string, error) {
	exists := fileops.IsDirectory(checkout)
	if exists && !linkedCheckout(ctx, repo.top, checkout) {
		return "", protocol.Reject("worktree-failed", "not a worktree of "+repo.top+": "+checkout)
	}
	if exists && !refresh {
		return checkout, nil
	}
	start, head, err := resolveTaskStart(ctx, repo.top, repo.StartRef, stacked, at)
	if err != nil {
		return "", err
	}
	if head {
		return repo.Path, nil
	}
	if exists {
		err = worktreeGit(ctx, checkout, "checkout", "--quiet", "--detach", start.Commit)
	} else {
		err = addWorktree(ctx, repo.top, checkout, "--quiet", "--detach", checkout, start.Commit)
	}
	if err != nil {
		return "", err
	}
	starts[checkout] = start
	return checkout, nil
}

func executionCheckout(ctx context.Context, repo *workspaceRepo, dir, stacked, pinned string, at int64) error {
	branchRef := "refs/heads/" + *repo.Branch
	if fileops.IsDirectory(dir) {
		checkedOut := git.Read(ctx, dir, "symbolic-ref", "--quiet", "HEAD")
		if !linkedCheckout(ctx, repo.top, dir) || checkedOut != branchRef {
			return protocol.Reject("worktree-failed", "not the task worktree: "+dir)
		}
		return nil
	}
	if git.HasCommit(ctx, repo.top, branchRef) {
		return addWorktree(ctx, repo.top, dir, "--", dir, *repo.Branch)
	}
	start := taskStartPoint{Ref: "HEAD", Commit: pinned, At: at}
	if pinned == "" {
		var err error
		start, _, err = resolveTaskStart(ctx, repo.top, repo.StartRef, stacked, at)
		if err != nil {
			return err
		}
	} else {
		start.Commit = git.Commit(ctx, repo.top, pinned)
		if start.Commit == "" {
			return protocol.Reject("start-not-found", pinned+" is not a commit in "+repo.top)
		}
	}
	if err := addWorktree(ctx, repo.top, dir, "--no-track", "-b", *repo.Branch, "--", dir, start.Commit); err != nil {
		return err
	}
	repo.Start, _ = json.Marshal(start)
	return nil
}
