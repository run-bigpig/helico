package core

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"helico/internal/git"
	"helico/internal/protocol"
)

type gitCommitEntry struct {
	SHA     string   `json:"sha"`
	Parents []string `json:"parents"`
	Subject string   `json:"subject"`
	Author  string   `json:"author"`
	Date    string   `json:"date"`
	Refs    []string `json:"refs"`
	Side    string   `json:"side,omitempty"`
}

type gitHistory struct {
	Commits []gitCommitEntry `json:"commits"`
	Tips    []string         `json:"tips"`
	Next    *int64           `json:"next"`
}

type gitCommitDetail struct {
	Commit  gitCommitEntry `json:"commit"`
	Parent  *string        `json:"parent"`
	Message string         `json:"message"`
	Files   []changedFile  `json:"files"`
}

type gitCommitComparison struct {
	Base     string           `json:"base"`
	Target   string           `json:"target"`
	Ancestor *string          `json:"ancestor"`
	Ahead    int              `json:"ahead"`
	Behind   int              `json:"behind"`
	Commits  []gitCommitEntry `json:"commits"`
	Files    []changedFile    `json:"files"`
}

type gitContainingBranch struct {
	Name   string `json:"name"`
	Remote bool   `json:"remote"`
}

var gitFullSHA = regexp.MustCompile(`^[0-9a-f]{40,64}$`)
var gitCommitRef = regexp.MustCompile(`^refs/(heads|remotes|tags)/\S+$`)

func resolveGitCommit(ctx context.Context, dir, ref string) (string, error) {
	if ref != "HEAD" && !gitFullSHA.MatchString(ref) && !gitCommitRef.MatchString(ref) {
		return "", protocol.Reject("branch-not-found", "无效的 Git 引用。")
	}
	if sha := git.Commit(ctx, dir, ref); sha != "" {
		return sha, nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return "", protocol.Reject("branch-not-found", "引用已不存在，请刷新分支列表。")
}

func (s *Server) gitHistoryCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	input, err := parseGitQueryParams(method, raw)
	if err != nil {
		return nil, err
	}
	dir, err := s.gitDirectory(ctx, input.gitTarget)
	if err != nil {
		return nil, err
	}
	switch method {
	case "git.history":
		return readGitHistory(ctx, dir, input.Ref, input.Offset, input.Query, input.Tips)
	case "git.compare":
		return compareGitCommits(ctx, dir, input.Ref, input.Direct)
	case "git.detail", "git.containing":
		sha, err := resolveGitCommit(ctx, dir, input.SHA)
		if err != nil {
			return nil, err
		}
		if method == "git.detail" {
			return readGitCommitDetail(ctx, dir, sha, input.Parent)
		}
		return readGitContainingBranches(ctx, dir, sha)
	case "git.diff":
		var base string
		if input.Base != nil && *input.Base != "" {
			base, err = resolveGitCommit(ctx, dir, *input.Base)
			if err != nil {
				return nil, err
			}
		}
		sha, err := resolveGitCommit(ctx, dir, input.SHA)
		if err != nil {
			return nil, err
		}
		return readGitCommittedDiff(ctx, dir, base, sha, input.File)
	}
	return nil, invalid("unknown Git history method")
}

func readGitCommitLog(ctx context.Context, dir string, revisions []string, offset int64, count int) ([]gitCommitEntry, error) {
	args := []string{"log", "--topo-order", "--no-show-signature", "--no-color", "--left-right",
		"--format=%m%H%x00%P%x00%s%x00%an%x00%aI%x00%D%x00", "--skip=" + strconv.FormatInt(offset, 10), "--max-count=" + strconv.Itoa(count)}
	args = append(append(args, revisions...), "--")
	output, err := git.ReadOutput(ctx, dir, maxGitChangeOutput, args...)
	if err != nil {
		return nil, err
	}
	commits := []gitCommitEntry{}
	fields := strings.Split(output, "\x00")
	for len(fields) >= 6 {
		head := strings.TrimSpace(fields[0])
		if len(head) > 1 {
			parents, refs := strings.Fields(fields[1]), []string{}
			if parents == nil {
				parents = []string{}
			}
			if fields[5] != "" {
				refs = strings.Split(fields[5], ", ")
			}
			commit := gitCommitEntry{SHA: head[1:], Parents: parents, Subject: fields[2], Author: fields[3], Date: fields[4], Refs: refs}
			if len(revisions) == 1 && strings.Contains(revisions[0], "...") {
				switch head[0] {
				case '<':
					commit.Side = "current"
				case '>':
					commit.Side = "target"
				}
			}
			commits = append(commits, commit)
		}
		fields = fields[6:]
	}
	return commits, nil
}

func readGitHistory(ctx context.Context, dir, ref string, offset int64, query string, tips []string) (gitHistory, error) {
	result := gitHistory{Commits: []gitCommitEntry{}, Tips: []string{}}
	if tips == nil {
		tips = []string{}
		head := git.Commit(ctx, dir, "HEAD")
		if ref == "all" {
			output, err := git.ReadOutput(ctx, dir, maxGitChangeOutput, "for-each-ref", "--format=%(objectname)", "refs/heads", "refs/remotes")
			if err != nil {
				return result, err
			}
			seen := map[string]bool{}
			for _, candidate := range append(strings.Fields(output), head) {
				if gitFullSHA.MatchString(candidate) && !seen[candidate] {
					tips = append(tips, candidate)
					seen[candidate] = true
				}
			}
		} else if head != "" {
			sha, err := resolveGitCommit(ctx, dir, ref)
			if err != nil {
				return result, err
			}
			tips = append(tips, sha)
		}
	} else {
		for _, tip := range tips {
			if !gitFullSHA.MatchString(tip) {
				return result, protocol.Reject("invalid-params", "分页起点必须是完整提交 SHA。")
			}
		}
	}
	result.Tips = tips
	if len(tips) == 0 {
		return result, ctx.Err()
	}
	needle := strings.ToLower(strings.Trim(query, taskTextWhitespace))
	scanned := offset
	for range 10 {
		pageStart := scanned
		page, err := readGitCommitLog(ctx, dir, tips, scanned, 101)
		if err != nil {
			return result, err
		}
		for _, commit := range page[:min(100, len(page))] {
			scanned++
			if needle == "" || strings.HasPrefix(commit.SHA, needle) ||
				strings.Contains(strings.ToLower(commit.Subject+"\n"+commit.Author), needle) {
				result.Commits = append(result.Commits, commit)
			}
			if len(result.Commits) == 100 {
				break
			}
		}
		if len(page) <= 100 && scanned == pageStart+int64(len(page)) {
			return result, nil
		}
		if len(result.Commits) == 100 {
			break
		}
	}
	result.Next = &scanned
	return result, nil
}

func readGitContainingBranches(ctx context.Context, dir, sha string) ([]gitContainingBranch, error) {
	output, err := git.ReadOutput(ctx, dir, maxGitChangeOutput, "for-each-ref", "--contains", sha,
		"--format=%(refname)%00%(symref)", "refs/heads", "refs/remotes")
	if err != nil {
		return nil, err
	}
	branches := []gitContainingBranch{}
	for line := range strings.SplitSeq(output, "\n") {
		ref, symbolic, found := strings.Cut(line, "\x00")
		if !found || ref == "" || symbolic != "" {
			continue
		}
		name, remote := strings.CutPrefix(ref, "refs/remotes/")
		branches = append(branches, gitContainingBranch{Name: strings.TrimPrefix(name, "refs/heads/"), Remote: remote})
	}
	return branches, nil
}

func readGitCommitDetail(ctx context.Context, dir, sha string, requestedParent *string) (gitCommitDetail, error) {
	var detail gitCommitDetail
	entries, err := readGitCommitLog(ctx, dir, []string{sha}, 0, 1)
	if err != nil {
		return detail, err
	}
	if len(entries) == 0 {
		return detail, protocol.Reject("branch-not-found", "引用已不存在，请刷新分支列表。")
	}
	detail.Commit = entries[0]
	var parent string
	if requestedParent != nil {
		parent = *requestedParent
		if parent != "" && !slices.Contains(detail.Commit.Parents, parent) {
			return detail, protocol.Reject("invalid-params", "不是这个提交的父提交。")
		}
	} else if len(detail.Commit.Parents) != 0 {
		parent = detail.Commit.Parents[0]
	}
	detail.Parent = requestedParent
	if detail.Parent == nil {
		detail.Parent = optionalText(parent)
	}
	message, err := git.ReadOutput(ctx, dir, maxGitChangeOutput, "show", "--no-patch", "--no-show-signature", "--format=%B", sha)
	if err != nil {
		return detail, err
	}
	detail.Message = strings.TrimRight(message, taskTextWhitespace)
	detail.Files, err = readGitFilesBetween(ctx, dir, parent, sha)
	return detail, err
}

func gitCommittedDiffArgs(base, sha string) []string {
	if base == "" {
		return []string{"diff-tree", "--root", "--no-commit-id", "-r", sha}
	}
	return []string{"diff", base, sha}
}

func readGitFilesBetween(ctx context.Context, dir, base, sha string) ([]changedFile, error) {
	args := append(gitCommittedDiffArgs(base, sha), "--no-ext-diff", "--no-textconv", "-M", "--raw", "--numstat", "-z", "--")
	output, err := git.ReadOutput(ctx, dir, 2*maxGitChangeOutput, args...)
	if err != nil {
		return nil, err
	}
	return parseGitChangedFiles(output), nil
}

func readGitCommittedDiff(ctx context.Context, dir, base, sha, file string) (fileDiff, error) {
	files, err := readGitFilesBetween(ctx, dir, base, sha)
	if err != nil {
		return fileDiff{}, err
	}
	index := slices.IndexFunc(files, func(changed changedFile) bool { return changed.Path == file })
	if index < 0 {
		return fileDiff{}, protocol.Reject("file-not-changed", "文件不在这次比较的改动中。")
	}
	args := append(gitCommittedDiffArgs(base, sha), "--no-ext-diff", "--no-textconv", "--no-color", "-M", "-p", "--")
	if old := files[index].OldPath; old != nil {
		args = append(args, *old)
	}
	patch, err := git.ReadOutput(ctx, dir, maxGitChangeOutput, append(args, file)...)
	if err != nil && !errors.Is(err, git.ErrOutputLimit) {
		return fileDiff{}, err
	}
	return limitGitPatch(patch), nil
}

func compareGitCommits(ctx context.Context, dir, ref string, direct bool) (gitCommitComparison, error) {
	var result gitCommitComparison
	base, err := resolveGitCommit(ctx, dir, "HEAD")
	if err != nil {
		return result, err
	}
	side, err := resolveGitCommit(ctx, dir, ref)
	if err != nil {
		return result, err
	}
	ancestor := git.Read(ctx, dir, "merge-base", base, side)
	if !direct && ancestor == "" {
		return result, protocol.Reject("git-unrelated", "没有共同祖先，请选择两端直接比较。")
	}
	result.Base, result.Target, result.Ancestor = base, side, optionalText(ancestor)
	if !direct {
		result.Base = ancestor
	}
	revision := base + "..." + side
	counts, err := git.ReadOutput(ctx, dir, maxGitChangeOutput, "rev-list", "--left-right", "--count", revision)
	if err != nil {
		return result, err
	}
	if fields := strings.Fields(counts); len(fields) == 2 {
		result.Ahead, _ = strconv.Atoi(fields[0])
		result.Behind, _ = strconv.Atoi(fields[1])
	}
	result.Commits, err = readGitCommitLog(ctx, dir, []string{revision}, 0, 100)
	if err != nil {
		return result, err
	}
	result.Files, err = readGitFilesBetween(ctx, dir, result.Base, side)
	return result, err
}
