package core

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"helico/internal/git"
	"helico/internal/protocol"
)

const maxGitPatchChars = 256 << 10

// A UTF-16 code unit needs at most three UTF-8 bytes, plus a lookahead for truncation.
const maxGitPatchBytes = 3*maxGitPatchChars + 1

// An empty commit compares base with the current working tree. Before the first
// commit the changes list only includes untracked files.
func readGitFileDiff(ctx context.Context, dir, base, commit, file string) (fileDiff, error) {
	worktree := commit == ""
	if worktree && filepath.IsAbs(file) {
		file = pathRelativeToCheckout(dir, file)
	}
	missing := protocol.Reject("file-not-changed", "文件不在这次比较的改动中。")
	if !filepath.IsLocal(file) || file == "." || strings.IndexByte(file, 0) >= 0 {
		return fileDiff{}, missing
	}

	if base != "" || commit != "" {
		args := []string{"diff", base}
		if !worktree {
			args = gitCommittedDiffArgs(base, commit)
		}
		patch, found, err := readTrackedGitPatch(ctx, dir, args, file)
		if err != nil || found {
			return patch, err
		}
	}
	if !worktree {
		return fileDiff{}, missing
	}
	return readUntrackedGitPatch(ctx, dir, file)
}

func readGitWorkingDiff(ctx context.Context, dir, file string, staged bool) (fileDiff, error) {
	dir = git.CheckoutDirectory(ctx, dir)
	if dir == "" || !filepath.IsLocal(file) || file == "." || strings.IndexByte(file, 0) >= 0 {
		return fileDiff{}, protocol.Reject("file-not-changed", "文件不在当前更改列表中。")
	}
	args := []string{"diff"}
	if staged {
		args = append(args, "--cached")
	}
	patch, found, err := readTrackedGitPatch(ctx, dir, args, file)
	if err != nil || found {
		return patch, err
	}
	if !staged {
		return readUntrackedGitPatch(ctx, dir, file)
	}
	return fileDiff{}, protocol.Reject("file-not-changed", "文件不在当前更改列表中。")
}

func readUntrackedGitPatch(ctx context.Context, dir, file string) (fileDiff, error) {
	names, err := git.ReadOutput(ctx, dir, maxGitChangeOutput, "ls-files", "--others", "--exclude-standard", "-z", "--", file)
	if err != nil {
		return fileDiff{}, err
	}
	if names != file+"\x00" {
		return fileDiff{}, protocol.Reject("file-not-changed", "文件不在这次比较的改动中。")
	}
	patch, err := git.ReadOutput(ctx, dir, maxGitPatchBytes, "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--no-index", "--", "/dev/null", file)
	switch status, exited := errors.AsType[*exec.ExitError](err); {
	case err == nil || errors.Is(err, git.ErrOutputLimit):
	case patch != "" && exited && status.ExitCode() == 1:
		// git diff --no-index reports differences with exit code 1.
	default:
		return fileDiff{}, err
	}
	return limitGitPatch(patch), nil
}

func readTrackedGitPatch(ctx context.Context, dir string, args []string, file string) (fileDiff, bool, error) {
	args = append(args, "--no-ext-diff", "--no-textconv", "--no-color")
	// Allow room for one raw record (two modes, two hashes and status), its
	// literal path, and the NUL separators before the bounded patch preview.
	output, err := git.ReadOutput(ctx, dir, maxGitPatchBytes+256+len(file),
		append(args, "--no-renames", "--patch-with-raw", "-z", "--", file)...)
	if err != nil && !errors.Is(err, git.ErrOutputLimit) {
		return fileDiff{}, false, err
	}
	if output == "" {
		return fileDiff{}, false, nil
	}
	var scoped *changedFile
	var patch string
	if at := strings.Index(output, "\x00\x00"); at >= 0 {
		entries := parseGitChangedFiles(output[:at+1])
		i := slices.IndexFunc(entries, func(e changedFile) bool { return e.Path == file })
		if i < 0 {
			// A directory pathspec can match descendants without itself being a changed file.
			return fileDiff{}, false, nil
		}
		if len(entries) == 1 {
			scoped, patch = &entries[i], output[at+2:]
			if scoped.Kind != "added" && scoped.Kind != "deleted" {
				return limitGitPatch(patch), true, nil
			}
		}
	}

	// Restricting Git to one path can turn a rename into a plain add/delete.
	// Check the full raw listing before returning such a patch or accepting the old name.
	raw, err := git.ReadOutput(ctx, dir, 2*maxGitChangeOutput, append(args, "-M", "--raw", "-z", "--")...)
	if err != nil {
		return fileDiff{}, false, err
	}
	for _, entry := range parseGitChangedFiles(raw) {
		if entry.Path != file {
			continue
		}
		if scoped != nil && entry.Kind == scoped.Kind {
			return limitGitPatch(patch), true, nil
		}
		args = append(args, "-M", "-p", "--")
		if entry.OldPath != nil {
			args = append(args, *entry.OldPath)
		}
		patch, err = git.ReadOutput(ctx, dir, maxGitPatchBytes, append(args, file)...)
		if err != nil && !errors.Is(err, git.ErrOutputLimit) {
			return fileDiff{}, false, err
		}
		return limitGitPatch(patch), true, nil
	}
	return fileDiff{}, false, nil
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
