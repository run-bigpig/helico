//go:build !windows

package mcp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"helico/internal/protocol"
)

func dshSandboxCommand(ctx context.Context, scope protocol.DSHCommandScope, program string, args []string, environment map[string]string) (*exec.Cmd, func() error, error) {
	cleanup := func() error { return nil }
	var wrapped []string
	switch runtime.GOOS {
	case "linux":
		if err := regularFile("/usr/bin/bwrap"); err != nil {
			return nil, nil, errors.New("DSH command sandbox requires bubblewrap on this Linux host")
		}
		wrapped = []string{"/usr/bin/bwrap", "--ro-bind", "/", "/", "--dev", "/dev", "--unshare-pid",
			"--proc", "/proc", "--die-with-parent", "--cap-drop", "ALL"}
		if scope.Mode == "workspace-write" {
			wrapped = append(wrapped, "--tmpfs", "/tmp", "--bind", scope.Root, scope.Root)
			environment["TMPDIR"] = "/tmp"
		}
		wrapped = append(wrapped, "--chdir", scope.Workdir)
	case "darwin":
		if err := regularFile("/usr/bin/sandbox-exec"); err != nil {
			return nil, nil, errors.New("DSH command sandbox requires Seatbelt on this macOS host")
		}
		profile := `(version 1) (allow default) (deny file-write*) (allow file-write* (literal "/dev/null"))`
		if scope.Mode == "workspace-write" {
			temporary, err := os.MkdirTemp("", "helico-dsh-command-")
			if err != nil {
				return nil, nil, err
			}
			cleanup = func() error { return os.RemoveAll(temporary) }
			canonical, err := filepath.EvalSymlinks(temporary)
			if err != nil {
				return nil, nil, errors.Join(err, cleanup())
			}
			environment["TMPDIR"] = canonical
			quote := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
			profile += fmt.Sprintf(` (allow file-write* (subpath "%s") (subpath "%s"))`, quote.Replace(scope.Root), quote.Replace(canonical))
		}
		wrapped = []string{"/usr/bin/sandbox-exec", "-p", profile}
	default:
		return nil, nil, errors.New("DSH command sandbox is unavailable on this host")
	}
	return exec.CommandContext(ctx, wrapped[0], append(append(wrapped[1:], "--", program), args...)...), cleanup, nil
}
