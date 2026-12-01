package backend

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"time"

	"helico/internal/nodedist"
	"helico/internal/protocol"
)

const remoteNode = "mcp-runtime/node-v" + protocol.MCPNodeVersion

//go:embed remote_node.sh
var remoteNodeSetup string

func (r *remoteBackend) prepareNode(ctx context.Context, remote, arch string) error {
	archive, ok := nodedist.Linux(arch)
	if !ok {
		return fmt.Errorf("unsupported Node architecture %s", arch)
	}
	args := []string{"/bin/sh", "-c", remoteNodeSetup, "helico-node", path.Join(remote, remoteNode), path.Join(r.dataHome, "node"), archive.Name, archive.SHA256}
	run := func(mode string, input io.Reader, urls ...string) error {
		command, err := r.command(ctx, append(append(args, mode), urls...)...)
		if err != nil {
			return err
		}
		command.Stdin = input
		command.WaitDelay = 3 * time.Second
		_, err = command.Output()
		return err
	}
	err := run("download", nil, archive.URLs()...)
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != 75 {
		return err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	f, err := archive.OpenCached(ctx, filepath.Join(cache, "helico", "linux-node"))
	if err != nil {
		return fmt.Errorf("target and desktop could not obtain %s: %w", archive.Name, err)
	}
	defer f.Close()
	return run("stdin", f)
}
