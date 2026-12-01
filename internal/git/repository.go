package git

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"helico/internal/fileops"
)

// Root returns the root of a working tree.
func Root(ctx context.Context, dir string) string {
	path := Read(ctx, dir, "rev-parse", "--show-toplevel")
	if path == "" {
		return ""
	}
	return filepath.Clean(path)
}

// HasCommit reports whether ref resolves to a commit.
func HasCommit(ctx context.Context, dir, ref string) bool {
	return Commit(ctx, dir, ref) != ""
}

// Commit resolves ref to a commit ID.
func Commit(ctx context.Context, dir, ref string) string {
	return Read(ctx, dir, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
}

// HeadName returns the current branch or the short ID of a detached HEAD.
func HeadName(ctx context.Context, dir string) string {
	head := Read(ctx, dir, "symbolic-ref", "--quiet", "--short", "HEAD")
	if head == "" {
		head = Read(ctx, dir, "rev-parse", "--short", "HEAD")
	}
	return head
}

// OriginDefault finds the default branch ref recorded for origin.
func OriginDefault(ctx context.Context, dir string) string {
	alias := Read(ctx, dir, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD")
	for _, ref := range []string{alias, "refs/remotes/origin/main", "refs/remotes/origin/master"} {
		if ref != "" && HasCommit(ctx, dir, ref) {
			return ref
		}
	}
	return ""
}

// CheckoutDirectory finds the checkout containing dir, including linked worktrees.
func CheckoutDirectory(ctx context.Context, dir string) string {
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil || !fileops.IsDirectory(canonical) {
		return ""
	}
	for current := canonical; ; current = filepath.Dir(current) {
		if filepath.Base(current) == ".git" || fileops.IsDirectory(filepath.Join(current, "objects")) &&
			isRegularGitFile(filepath.Join(current, "HEAD")) {
			break
		}
		marker := filepath.Join(current, ".git")
		info, err := os.Stat(marker)
		if err == nil {
			if info.IsDir() {
				if isRegularGitFile(filepath.Join(marker, "HEAD")) {
					return current
				}
			} else if info.Mode().IsRegular() && info.Size() <= 64<<10 {
				data, err := os.ReadFile(marker)
				if target, valid := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir: "); err == nil && valid {
					if !filepath.IsAbs(target) {
						target = filepath.Join(current, target)
					}
					if isRegularGitFile(filepath.Join(target, "HEAD")) {
						return current
					}
				}
			}
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			break
		}
		if filepath.Dir(current) == current {
			return ""
		}
	}
	top := Root(ctx, canonical)
	if top == "" {
		return ""
	}
	real, _ := filepath.EvalSymlinks(top)
	return real
}

func isRegularGitFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// RepositoryKey returns the canonical Git directory shared by linked worktrees.
func RepositoryKey(ctx context.Context, dir string) string {
	return canonicalGitRepository(dir, Read(ctx, dir, "rev-parse", "--git-common-dir"))
}

func canonicalGitRepository(dir, common string) string {
	if common == "" {
		return ""
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(dir, common)
	}
	path, _ := filepath.EvalSymlinks(common)
	return path
}

// Checkout describes a working tree and its private and shared Git directories.
type Checkout struct {
	Directory string
	GitDir    string
	Key       string
}

// InspectCheckout reads the paths that identify a working tree and its repository.
func InspectCheckout(ctx context.Context, dir string) Checkout {
	var paths Checkout
	output := Read(ctx, dir, "rev-parse", "--absolute-git-dir", "--git-common-dir")
	if output == "" {
		return paths
	}
	gitDir, common, found := strings.Cut(output, "\n")
	if found && !strings.ContainsRune(common, '\n') {
		paths.GitDir = strings.TrimSuffix(gitDir, "\r")
		paths.Key = canonicalGitRepository(dir, common)
	} else {
		// The individual queries also handle repository paths containing newlines.
		paths.GitDir = Read(ctx, dir, "rev-parse", "--absolute-git-dir")
		paths.Key = RepositoryKey(ctx, dir)
	}
	if paths.Key != "" {
		paths.Directory = CheckoutDirectory(ctx, dir)
	}
	return paths
}
