package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"helico/internal/daemon"
	"helico/internal/protocol"
)

func withinDirectory(root, path string) (string, bool) {
	rel, err := filepath.Rel(root, path)
	return rel, err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func copyProjectFiles(ctx context.Context, top, checkout string, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	realTop, err := filepath.EvalSymlinks(top)
	if err != nil {
		return err
	}
	source, err := os.OpenRoot(realTop)
	if err != nil {
		return err
	}
	defer source.Close()
	destination, err := os.OpenRoot(checkout)
	if err != nil {
		return err
	}
	defer destination.Close()
	for _, path := range paths {
		if !filepath.IsLocal(path) {
			continue
		}
		path = filepath.Clean(path)
		target, err := filepath.EvalSymlinks(filepath.Join(realTop, path))
		if err != nil {
			continue
		}
		rel, inside := withinDirectory(realTop, target)
		if !inside || path == "." {
			continue
		}
		if _, err := destination.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return err
			}
			continue
		}
		if err := copyProjectPath(ctx, source, destination, rel, path); err != nil {
			return err
		}
	}
	return nil
}

func copyProjectPath(ctx context.Context, source, destination *os.Root, from, to string) error {
	return fs.WalkDir(source.FS(), filepath.ToSlash(from), func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		name = filepath.FromSlash(name)
		rel, err := filepath.Rel(from, name)
		if err != nil {
			return err
		}
		target := filepath.Join(to, rel)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if err := destination.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			return destination.MkdirAll(target, info.Mode().Perm()|0700)
		case entry.Type()&os.ModeSymlink != 0:
			link, err := source.Readlink(name)
			if err != nil {
				return err
			}
			if !filepath.IsAbs(link) {
				link = filepath.Join(source.Name(), filepath.Dir(name), link)
			}
			if err := destination.Symlink(link, target); !errors.Is(err, os.ErrExist) {
				return err
			}
			return nil
		case info.Mode().IsRegular():
			return copyProjectFile(source, destination, name, target, info)
		default:
			return fmt.Errorf("cannot copy special file %s", name)
		}
	})
}

func copyProjectFile(source, destination *os.Root, from, to string, info fs.FileInfo) error {
	input, err := source.Open(from)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := destination.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = io.Copy(output, input)
	if err := errors.Join(err, output.Close()); err != nil {
		_ = destination.Remove(to)
		return err
	}
	return destination.Chtimes(to, info.ModTime(), info.ModTime())
}

func projectCommand(command string) (string, []string) {
	if runtime.GOOS == "windows" {
		shell := os.Getenv("COMSPEC")
		if shell == "" {
			shell = "cmd.exe"
		}
		return shell, []string{"/d", "/s", "/c", command}
	}
	shell, _ := userShell()
	return shell, []string{"-l", "-c", command}
}

var terminalEscapes = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b\[[0-?]*[ -/]*[@-~]|\x1b[@-Z\\-_]`)

func plainTerminalOutput(text string) string {
	text = strings.ReplaceAll(terminalEscapes.ReplaceAllString(text, ""), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = line[strings.LastIndexByte(line, '\r')+1:]
	}
	return strings.Join(lines, "\n")
}

func (s *Server) runProjectCommand(ctx context.Context, conn *daemon.Client, conversationID, top, checkout, purpose, command string) string {
	shell, args := projectCommand(command)
	terminal := protocol.Terminal{
		ID: uuid.NewString(), Cwd: checkout, Title: purpose + " · " + filepath.Base(checkout), CreatedAt: time.Now().UnixMilli(),
		ConversationID: &conversationID, Purpose: &purpose, Command: &command,
	}
	launch := daemon.Launch{Command: shell, Args: args, Cwd: checkout, Cols: 120, Rows: 32, Env: map[string]string{
		"HELICO_ROOT_PATH": top, "HELICO_WORKTREE_PATH": checkout, "HELICO_OWNER": "conversation:" + conversationID,
	}}
	terminal, err := s.spawnTerminal(ctx, conn, launch, terminal)
	if err != nil {
		return fmt.Sprintf("在 %s 启动 %s 失败：%v", checkout, purpose, err)
	}
	poll := time.NewTicker(80 * time.Millisecond)
	defer poll.Stop()
	for {
		exited, code, err := s.db.TerminalExit(ctx, terminal.SessionID)
		if err != nil {
			return fmt.Sprintf("在 %s 等待 %s 失败：%v", checkout, purpose, err)
		}
		if exited {
			if code != nil && *code == 0 {
				if err := s.closeTerminal(ctx, conn, terminal.SessionID); err != nil {
					return fmt.Sprintf("在 %s 关闭 %s 终端失败：%v", checkout, purpose, err)
				}
				return ""
			}
			message := "被停止"
			if code != nil {
				message = fmt.Sprintf("退出码 %d", *code)
			}
			var replay daemon.Snapshot
			_ = conn.Call(ctx, "attach", map[string]string{"sessionId": terminal.SessionID}, &replay)
			tail := []rune(plainTerminalOutput(replay.Buffer))
			return fmt.Sprintf("在 %s 运行 `%s` 失败（%s），终端标签 id：%s。输出末尾：\n```\n%s\n```",
				checkout, command, message, terminal.ID, string(tail[max(0, len(tail)-2000):]))
		}
		select {
		case <-ctx.Done():
			return ctx.Err().Error()
		case <-conn.Done():
			if next, err := s.sessionDaemon(ctx); err == nil {
				conn = next
			} else {
				return fmt.Sprintf("在 %s 等待 %s 失败：%v", checkout, purpose, err)
			}
			var replay daemon.Snapshot
			if err := conn.Call(ctx, "attach", map[string]string{"sessionId": terminal.SessionID}, &replay); err != nil || replay.Exited {
				s.terminalExited(conn, terminal.SessionID, replay.ExitCode)
			}
		case <-poll.C:
		}
	}
}

type projectCommandWork struct {
	top, checkout string
	config        projectConfig
}

func (s *Server) runProjectWork(ctx context.Context, conn *daemon.Client, id, purpose string, work []projectCommandWork) []string {
	var wg sync.WaitGroup
	results := make([]string, len(work))
	for index, project := range work {
		wg.Go(func() {
			command := project.config.Check
			if purpose == "setup" {
				if err := copyProjectFiles(ctx, project.top, project.checkout, project.config.Copy); err != nil {
					results[index] = fmt.Sprintf("把项目列出的文件复制到 %s 时失败：%v", project.checkout, err)
					return
				}
				command = project.config.Setup
			}
			if command != nil && ctx.Err() == nil {
				results[index] = s.runProjectCommand(ctx, conn, id, project.top, project.checkout, purpose, *command)
			}
		})
	}
	wg.Wait()
	failures := []string{}
	for _, result := range results {
		if result != "" {
			failures = append(failures, result)
		}
	}
	return failures
}
