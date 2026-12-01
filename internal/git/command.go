// Package git runs repository commands and reads checkout metadata.
package git

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"

	"golang.org/x/sync/semaphore"

	"helico/internal/process"
)

const commandTimeout = 2 * time.Minute

// Background project checks and interactive reads share the same process budget.
var readSlots = semaphore.NewWeighted(8)

// ErrOutputLimit reports that a Git command exceeded its capture limit.
var ErrOutputLimit = errors.New("git exceeds the change output limit")

// Command creates a Git command with the platform's console settings.
func Command(ctx context.Context, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, "git", args...)
	process.HideConsole(command)
	command.WaitDelay = time.Second
	return command
}

// Read returns trimmed read-only command output, or an empty string on failure.
func Read(ctx context.Context, dir string, args ...string) string {
	if err := readSlots.Acquire(ctx, 1); err != nil {
		return ""
	}
	defer readSlots.Release(1)
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	command := Command(ctx, append([]string{"--no-optional-locks", "-C", dir}, args...)...)
	text, err := command.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(text))
}

// ReadOutput captures bounded output from a read-only command using literal pathspecs.
func ReadOutput(ctx context.Context, root string, limit int, args ...string) (string, error) {
	if err := readSlots.Acquire(ctx, 1); err != nil {
		return "", err
	}
	defer readSlots.Release(1)
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	cmd := Command(ctx, append([]string{"--no-optional-locks", "--literal-pathspecs", "-c", "core.fsmonitor=false", "-C", root}, args...)...)
	out := process.LimitedBuffer{Limit: limit}
	cmd.Stdout = &out
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err == nil && out.Overflow {
		err = ErrOutputLimit
	}
	return out.String(), err
}

// Write runs a repository operation with interactive prompts disabled.
func Write(ctx context.Context, dir string, args ...string) (stdout, stderr string, err error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	command := Command(ctx, append([]string{"-C", dir}, args...)...)
	command.Env = append(command.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_MERGE_AUTOEDIT=no")
	out, diagnostic := process.LimitedBuffer{Limit: 16 << 20}, process.LimitedBuffer{Limit: 16 << 20}
	command.Stdout, command.Stderr = &out, &diagnostic
	err = command.Run()
	if err == nil && (out.Overflow || diagnostic.Overflow) {
		err = ErrOutputLimit
	}
	return strings.TrimSpace(out.String()), strings.TrimSpace(diagnostic.String()), err
}
