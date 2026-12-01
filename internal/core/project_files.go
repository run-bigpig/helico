package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"helico/internal/git"
)

const projectFileTTL = 5 * time.Second

type projectFile struct {
	Path     string `json:"path"`
	Root     string `json:"root"`
	Relative string `json:"relative"`
	Kind     string `json:"kind"`
}

type projectFileListing struct {
	listedAt time.Time
	files    []string
	folders  []string
}

type projectFileCache struct {
	mu    sync.Mutex
	roots map[string]projectFileListing
}

func (s *Server) projectFileCall(ctx context.Context, method string, params json.RawMessage) (any, error) {
	var issues taskParamIssues
	fields := issues.params(params)
	if fields == nil {
		return nil, issues.err()
	}
	roots := parseQueryRoots(fields["roots"], 0, &issues)
	field, minLength, maxLength := "query", 0, 200
	if method == "projects.findFile" {
		field, minLength, maxLength = "path", 1, 1000
	}
	value := issues.text(fields[field], []any{field}, minLength, maxLength, false)
	if err := issues.err(); err != nil {
		return nil, err
	}
	roots, err := s.fileRoots(ctx, fileInput{Roots: roots})
	if err != nil {
		return nil, err
	}
	if method == "projects.findFile" {
		if strings.ContainsRune(*value, 0) {
			return nil, invalid("expected a file name or path")
		}
		return findProjectFiles(ctx, roots, *value), nil
	}
	return s.projectFiles.search(ctx, roots, *value), nil
}

func gitProjectFiles(ctx context.Context, root string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	command := git.Command(ctx, "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	listed, err := command.Output()
	if err != nil {
		return nil, err
	}
	return strings.Split(strings.TrimSuffix(string(listed), "\x00"), "\x00"), nil
}

func walkProjectFiles(ctx context.Context, root string) []string {
	const limit = 5000
	files := []string{}
	queue := []string{""}
	seen := 0
	for len(queue) > 0 && seen < limit && ctx.Err() == nil {
		folder := queue[0]
		queue = queue[1:]
		entries, _ := os.ReadDir(filepath.Join(root, filepath.FromSlash(folder)))
		for _, entry := range entries {
			if entry.Name()[0] == '.' {
				continue
			}
			if seen == limit {
				break
			}
			seen++
			name := entry.Name()
			if folder != "" {
				name = folder + "/" + name
			}
			if entry.IsDir() && entry.Name() != "node_modules" {
				queue = append(queue, name)
			} else if entry.Type().IsRegular() {
				files = append(files, name)
			}
		}
	}
	return files
}

func (cache *projectFileCache) listing(ctx context.Context, root string) projectFileListing {
	cache.mu.Lock()
	cached, ok := cache.roots[root]
	cache.mu.Unlock()
	if ok && time.Since(cached.listedAt) < projectFileTTL {
		return cached
	}
	listing := projectFileListing{listedAt: time.Now()}
	files, err := gitProjectFiles(ctx, root)
	if err != nil {
		files = walkProjectFiles(ctx, root)
	}
	directories := map[string]bool{}
	for _, name := range files {
		if name == "" {
			continue
		}
		listing.files = append(listing.files, name)
		for i := range len(name) {
			if name[i] == '/' && !directories[name[:i]] {
				directories[name[:i]] = true
				listing.folders = append(listing.folders, name[:i])
			}
		}
	}
	if ctx.Err() == nil {
		cache.mu.Lock()
		if cache.roots == nil || len(cache.roots) >= 128 {
			cache.roots = make(map[string]projectFileListing)
		}
		cache.roots[root] = listing
		cache.mu.Unlock()
	}
	return listing
}

func fileMatchTier(relative string, needle []rune, query string, isFolder bool) int {
	slash := strings.LastIndexByte(relative, '/')
	name := relative[slash+1:]
	if query == "" {
		switch {
		case slash >= 0:
			return -1
		case isFolder:
			return 0
		default:
			return 1
		}
	}
	switch {
	case strings.HasPrefix(name, query):
		return 0
	case strings.Contains(name, query):
		return 1
	case strings.Contains(relative, query):
		return 2
	}
	at := 0
	for _, char := range name {
		if char == needle[at] {
			at++
			if at == len(needle) {
				return 3
			}
		}
	}
	return -1
}

func (cache *projectFileCache) search(ctx context.Context, roots []string, query string) []projectFile {
	query = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(query), "./"))
	needle := []rune(query)
	type rankedFile struct {
		projectFile
		tier, depth, length int
	}
	var ranked []rankedFile
	for _, root := range roots {
		listing := cache.listing(ctx, root)
		appendMatches := func(names []string, kind string) {
			for _, relative := range names {
				tier := fileMatchTier(strings.ToLower(relative), needle, query, kind == "directory")
				if tier >= 0 {
					ranked = append(ranked, rankedFile{
						projectFile{filepath.Join(root, filepath.FromSlash(relative)), root, relative, kind},
						tier, strings.Count(relative, "/"), textLength(relative),
					})
				}
			}
		}
		appendMatches(listing.folders, "directory")
		appendMatches(listing.files, "file")
	}
	order := collate.New(language.Und)
	sort.SliceStable(ranked, func(i, j int) bool {
		left, right := ranked[i], ranked[j]
		if left.tier != right.tier {
			return left.tier < right.tier
		}
		if left.depth != right.depth {
			return left.depth < right.depth
		}
		if left.length != right.length {
			return left.length < right.length
		}
		return order.CompareString(left.Relative, right.Relative) < 0
	})
	const maxMatches = 50
	matches := make([]projectFile, 0, min(maxMatches, len(ranked)))
	seen := map[string]bool{}
	for _, candidate := range ranked {
		if !seen[candidate.Path] {
			seen[candidate.Path] = true
			matches = append(matches, candidate.projectFile)
			if len(matches) == maxMatches {
				break
			}
		}
	}
	return matches
}
