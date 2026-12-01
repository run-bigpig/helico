package system

import (
	"context"
	"os/exec"
)

func systemDownloadsDirectory() string { return "" }

func openFile(path string) error {
	return exec.Command("/usr/bin/open", path).Run()
}

func revealFile(ctx context.Context, path string) error {
	return exec.CommandContext(ctx, "/usr/bin/open", "-R", path).Run()
}
