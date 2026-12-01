package core

import (
	"bufio"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/klauspost/compress/zstd"

	"helico/internal/attachments"
)

func scanTranscript(ctx context.Context, path string, summary bool, take func([]byte) bool) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("session transcript must be a regular file")
	}
	var input io.Reader = file
	if strings.HasSuffix(path, ".zst") || strings.HasSuffix(path, ".zstd") {
		decoder, err := zstd.NewReader(input, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(64<<20))
		if err != nil {
			return err
		}
		defer decoder.Close()
		input = decoder
	}
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 32*1024), attachments.MaxBytes*8)
	read := 0
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := scanner.Bytes()
		read += len(line) + 1
		if summary && read > 256*1024 {
			break
		}
		if !take(line) {
			break
		}
	}
	return scanner.Err()
}

func (s *Server) cliHistoryHome(agent string) string {
	var key, folder string
	switch agent {
	case "claude":
		key = "CLAUDE_CONFIG_DIR"
	case "codebuddy":
		key = "CODEBUDDY_CONFIG_DIR"
	case "codex":
		key = "CODEX_HOME"
	case "kimi":
		key, folder = "KIMI_CODE_HOME", ".kimi-code"
	case "gemini":
		key = "GEMINI_CLI_HOME"
	case "dsh":
		key = "DSH_HOME"
	}
	configured := os.Getenv(key)
	if agent == "codebuddy" {
		configured = strings.TrimSpace(configured)
	}
	if configured != "" {
		if agent == "gemini" {
			return filepath.Join(configured, ".gemini")
		}
		if agent == "dsh" {
			if relative, found := strings.CutPrefix(filepath.ToSlash(configured), "~/"); found {
				return filepath.Join(s.home, filepath.FromSlash(relative))
			}
		}
		return configured
	}
	if folder == "" {
		folder = "." + agent
	}
	return filepath.Join(s.home, folder)
}

func (s *Server) scanCLIHistory(ctx context.Context, agent string, cutoff int64, target string) ([]nativeSession, []map[string]string, error) {
	home, err := filepath.Abs(s.cliHistoryHome(agent))
	if err != nil {
		return nil, nil, err
	}
	folder, depth := "sessions", 5
	switch agent {
	case "codex":
		depth = 3
	case "claude":
		folder, depth = "projects", 1
	case "codebuddy":
		folder = "projects"
	case "gemini":
		folder = ""
	}
	root := filepath.Join(home, folder)
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	var titles map[string]string
	var archived map[string]bool
	var metadata map[string]string
	if agent == "codex" {
		titles, err = codexThreadTitles(ctx, home)
		if err != nil {
			return nil, nil, err
		}
		archived, err = codexArchivedThreads(ctx, home)
		if err != nil {
			return nil, nil, err
		}
	} else if agent == "gemini" || agent == "kimi" {
		metadata, err = fileAgentHistoryMetadata(ctx, agent, home)
		if err != nil {
			return nil, nil, err
		}
	}
	var sessions []nativeSession
	var warnings []map[string]string
	warn := func(path string) {
		if len(warnings) < 50 {
			warnings = append(warnings, map[string]string{"agent": agent, "message": "无法读取会话记录：" + path})
		}
	}
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			if path != root || !errors.Is(walkErr, os.ErrNotExist) {
				warn(path)
			}
			return nil
		}
		if entry.IsDir() {
			relative, err := filepath.Rel(root, path)
			if err != nil || path != root && (entry.Name() == "subagents" || strings.Count(relative, string(filepath.Separator)) >= depth) {
				return fs.SkipDir
			}
			return nil
		}
		name := entry.Name()
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		switch agent {
		case "claude", "codebuddy":
			if !claudeHistoryName.MatchString(name) || target != "" && name != target+".jsonl" {
				return nil
			}
		case "codex":
			plain := strings.TrimSuffix(name, ".zst")
			if !strings.HasPrefix(name, "rollout-") || !strings.HasSuffix(plain, ".jsonl") ||
				target != "" && !strings.HasSuffix(plain, "-"+target+".jsonl") {
				return nil
			}
		case "kimi":
			if name != "wire.jsonl" || filepath.Base(filepath.Dir(path)) != "main" ||
				target != "" && filepath.Base(kimiHistoryDirectory(path)) != target {
				return nil
			}
		case "gemini":
			if filepath.Base(filepath.Dir(path)) != "chats" || !strings.HasPrefix(name, "session-") ||
				(filepath.Ext(name) != ".json" && filepath.Ext(name) != ".jsonl") {
				return nil
			}
		case "dsh":
			if !dshHistoryName.MatchString(name) || target != "" && filepath.Base(filepath.Dir(path)) != target || !preferredDSHHistory(path) {
				return nil
			}
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		modified := info.ModTime().UnixMilli()
		if cutoff != 0 && modified < cutoff {
			return nil
		}
		var source nativeSession
		switch agent {
		case "claude":
			lines, err := readClaudeTranscript(ctx, path, true)
			if err != nil {
				warn(path)
				return ctx.Err()
			}
			source = summarizeClaudeHistory(path, lines, modified)
		case "codex":
			if strings.HasSuffix(path, ".zst") {
				if plain, err := os.Lstat(strings.TrimSuffix(path, ".zst")); err == nil && plain.Mode().IsRegular() {
					return nil
				}
			}
			meta, lines, err := readCodexTranscript(ctx, path, true)
			if err != nil {
				warn(path)
				return ctx.Err()
			}
			if archived[meta.ID] {
				return nil
			}
			source = summarizeCodexHistory(path, meta, lines, titles[meta.ID], modified)
		case "kimi", "gemini", "dsh", "codebuddy":
			source, _, err = s.readFileAgentHistory(ctx, agent, path, modified, metadata, true)
			if err != nil {
				warn(path)
				return ctx.Err()
			}
		}
		if validExternalSessionID(source.SessionID) && source.CWD != "" && (target == "" || source.SessionID == target) {
			sessions = append(sessions, source)
		}
		return nil
	})
	slices.SortStableFunc(sessions, func(a, b nativeSession) int {
		if a.UpdatedAt > b.UpdatedAt {
			return -1
		}
		if a.UpdatedAt < b.UpdatedAt {
			return 1
		}
		return strings.Compare(a.path, b.path)
	})
	return sessions, warnings, err
}
