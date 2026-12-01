package core

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"helico/internal/git"
	"helico/internal/protocol"
)

const maxGitChangeOutput = 16 << 20
const maxGitPatchChars = 256 << 10

type changedFile struct {
	Path      string  `json:"path"`
	OldPath   *string `json:"oldPath"`
	Kind      string  `json:"kind"`
	Additions *int    `json:"additions"`
	Deletions *int    `json:"deletions"`
}

type changeCommit struct {
	SHA     string `json:"sha"`
	Subject string `json:"subject"`
}

type taskRepoChanges struct {
	Path    string         `json:"path"`
	Branch  *string        `json:"branch"`
	Base    *string        `json:"base"`
	Commits []changeCommit `json:"commits"`
	Files   []changedFile  `json:"files"`
}

type fileDiff struct {
	Diff      string `json:"diff"`
	Truncated bool   `json:"truncated"`
}

func (s *Server) taskChangesCall(ctx context.Context, id, method string, raw map[string]json.RawMessage) (any, error) {
	if method == "tasks.diff" {
		var repoPath, file string
		if json.Unmarshal(raw["repo"], &repoPath) != nil || repoPath == "" ||
			json.Unmarshal(raw["file"], &file) != nil || file == "" {
			return nil, invalid("repo and file must be nonempty strings")
		}
		task, err := s.db.Task(ctx, id)
		if err != nil {
			return nil, err
		}
		for _, repo := range task.Repos {
			if repo.Path == repoPath {
				return diffTaskFile(ctx, repo, file)
			}
		}
		return nil, protocol.Reject("repo-not-found", repoPath+" is not one of the task's repos")
	}
	task, err := s.db.Task(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.gitInspection(ctx, "task:"+task.ID+":"+strconv.FormatInt(task.UpdatedAt, 10), func(ctx context.Context) (any, error) {
		repos := make([]taskRepoChanges, 0, len(task.Repos))
		for _, repo := range task.Repos {
			changes, _, err := inspectTaskRepo(ctx, repo, false)
			if err != nil {
				return nil, err
			}
			repos = append(repos, changes)
		}
		return repos, nil
	})
}

func (s *Server) gitInspection(ctx context.Context, key string, read func(context.Context) (any, error)) (any, error) {
	result := s.gitInspections.DoChan(key, func() (any, error) { return read(s.ctx) })
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case value := <-result:
		return value.Val, value.Err
	}
}

func inspectTaskRepo(ctx context.Context, repo protocol.TaskRepo, diffOnly bool) (taskRepoChanges, string, error) {
	changes := taskRepoChanges{Path: repo.Path, Branch: repo.Branch, Commits: []changeCommit{}, Files: []changedFile{}}
	if repo.WorktreePath == nil {
		return changes, "", nil
	}
	root := *repo.WorktreePath
	var recorded struct{ Commit string }
	_ = json.Unmarshal(repo.Start, &recorded)
	start := recorded.Commit
	if start == "" && repo.Branch != nil {
		reflog := git.Read(ctx, root, "reflog", "show", "--format=%H", "refs/heads/"+*repo.Branch)
		if last := strings.LastIndexByte(reflog, '\n'); last >= 0 {
			reflog = reflog[last+1:]
		}
		start = reflog
	}
	if start == "" {
		start = git.Commit(ctx, repo.Path, "HEAD")
	}
	var base string
	if start != "" {
		commit := git.Commit(ctx, root, start)
		if commit != "" {
			base = git.Read(ctx, root, "merge-base", commit, "HEAD")
		}
	}
	if len(base) < 7 {
		return changes, "", ctx.Err()
	}
	changes.Base = optionalText(base[:7])
	if !diffOnly {
		commits, err := gitCommitsSince(ctx, root, base)
		if err != nil {
			return changes, base, err
		}
		changes.Commits = commits
	}
	files, err := gitChangedFiles(ctx, root, base)
	changes.Files = files
	return changes, base, err
}

func gitCommitsSince(ctx context.Context, root, base string) ([]changeCommit, error) {
	log, err := git.ReadOutput(ctx, root, maxGitChangeOutput, "log", "--no-show-signature", "--max-count=50", "--format=%h%x00%s", base+"..HEAD")
	if err != nil {
		return nil, err
	}
	commits := []changeCommit{}
	for line := range strings.SplitSeq(log, "\n") {
		if sha, subject, found := strings.Cut(line, "\x00"); found {
			commits = append(commits, changeCommit{SHA: sha, Subject: subject})
		}
	}
	return commits, nil
}

func gitChangedFiles(ctx context.Context, root, base string) ([]changedFile, error) {
	var changes string
	if base != "" {
		var err error
		changes, err = git.ReadOutput(ctx, root, 2*maxGitChangeOutput, "diff", "--no-ext-diff", "--no-textconv", "--raw", "--numstat", "-z", "-M", base, "--")
		if err != nil {
			return nil, err
		}
	}
	untracked, err := git.ReadOutput(ctx, root, maxGitChangeOutput, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	files := parseGitChangedFiles(changes)
	for name := range strings.SplitSeq(untracked, "\x00") {
		if name != "" {
			files = append(files, changedFile{Path: name, Kind: "untracked"})
		}
	}
	order := collate.New(language.Und)
	slices.SortStableFunc(files, func(a, b changedFile) int { return order.CompareString(a.Path, b.Path) })
	return files, nil
}

func parseGitChangedFiles(changes string) []changedFile {
	paths := strings.Split(changes, "\x00")
	files := []changedFile{}
	// Git emits raw status and path records first, followed by the NUL-delimited numstat records.
	for len(paths) > 2 && strings.HasPrefix(paths[0], ":") {
		status, name := paths[0], paths[1]
		status = status[strings.LastIndexByte(status, ' ')+1:]
		paths = paths[2:]
		file := changedFile{Path: name, Kind: "modified"}
		switch {
		case strings.HasPrefix(status, "R") && len(paths) > 1:
			file.Path, file.OldPath, file.Kind = paths[0], &name, "renamed"
			paths = paths[1:]
		case status == "A":
			file.Kind = "added"
		case status == "D":
			file.Kind = "deleted"
		}
		files = append(files, file)
	}
	counts := gitLineCounts(paths)
	for index := range files {
		lines := counts[files[index].Path]
		files[index].Additions, files[index].Deletions = lines[0], lines[1]
	}
	return files
}

func gitLineCounts(fields []string) map[string][2]*int {
	counts := make(map[string][2]*int)
	for len(fields) > 1 {
		stats := strings.SplitN(fields[0], "\t", 3)
		fields = fields[1:]
		if len(stats) != 3 {
			continue
		}
		name := stats[2]
		if name == "" && len(fields) > 2 {
			name = fields[1]
			fields = fields[2:]
		}
		var lines [2]*int
		for i, count := range stats[:2] {
			if value, err := strconv.Atoi(count); err == nil {
				lines[i] = &value
			}
		}
		counts[name] = lines
	}
	return counts
}

func diffTaskFile(ctx context.Context, repo protocol.TaskRepo, file string) (fileDiff, error) {
	changes, base, err := inspectTaskRepo(ctx, repo, true)
	if err != nil {
		return fileDiff{}, err
	}
	if repo.WorktreePath != nil && base != "" {
		root := *repo.WorktreePath
		if change, ok := findChangedFile(root, changes.Files, file); ok {
			return gitFileDiff(ctx, root, base, change)
		}
	}
	return fileDiff{}, protocol.Reject("file-not-changed", file+" is not among the task's changes")
}

func findChangedFile(root string, files []changedFile, name string) (changedFile, bool) {
	if filepath.IsAbs(name) {
		name = pathRelativeToCheckout(root, name)
	}
	for _, change := range files {
		if change.Path == name {
			return change, true
		}
	}
	return changedFile{}, false
}

func pathRelativeToCheckout(root, file string) string {
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return ""
	}
	// The leaf itself may be deleted or a tracked symlink.
	for parent := filepath.Dir(file); ; parent = filepath.Dir(parent) {
		if canonical, err := filepath.EvalSymlinks(parent); err == nil {
			tail, err := filepath.Rel(parent, file)
			if err != nil {
				return ""
			}
			name, err := filepath.Rel(resolvedRoot, filepath.Join(canonical, tail))
			if err == nil && filepath.IsLocal(name) {
				return filepath.ToSlash(name)
			}
			return ""
		}
		if parent == filepath.Dir(parent) {
			return ""
		}
	}
}

func gitFileDiff(ctx context.Context, root, base string, file changedFile) (fileDiff, error) {
	args := []string{"diff", "--no-ext-diff", "--no-textconv", "--no-color"}
	untracked := file.Kind == "untracked"
	if untracked {
		args = append(args, "--no-index", "--", "/dev/null")
	} else {
		args = append(args, "-M", base, "--")
		if file.OldPath != nil {
			args = append(args, *file.OldPath)
		}
	}
	patch, err := git.ReadOutput(ctx, root, maxGitChangeOutput, append(args, file.Path)...)
	switch status, exited := errors.AsType[*exec.ExitError](err); {
	case err == nil || errors.Is(err, git.ErrOutputLimit):
	case untracked && patch != "" && exited && status.ExitCode() == 1:
		// git diff --no-index reports differences with exit code 1.
	default:
		return fileDiff{}, err
	}
	return limitGitPatch(patch), nil
}

func limitGitPatch(patch string) fileDiff {
	chars := 0
	for offset, value := range patch {
		chars++
		if value > '\uFFFF' {
			chars++
		}
		if chars > maxGitPatchChars {
			return fileDiff{Diff: patch[:offset], Truncated: true}
		}
	}
	return fileDiff{Diff: patch}
}
