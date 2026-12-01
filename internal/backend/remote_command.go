package backend

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
)

func windowsSystemCommand(parts ...string) string {
	root := os.Getenv("SystemRoot")
	if root == "" {
		root = `C:\Windows`
	}
	return filepath.Join(append([]string{root, "System32"}, parts...)...)
}

func quoteLinuxWord(word string) string {
	return "'" + strings.ReplaceAll(word, "'", "'\\''") + "'"
}

// SSHCommand uses the system client so the user's keys, aliases, jumps and
// known_hosts apply to Go helpers the same way they apply to ordinary SSH.
func SSHCommand(ctx context.Context, host, config string, argv []string) (*exec.Cmd, error) {
	if host == "" || len(host) > 255 || strings.HasPrefix(host, "-") ||
		strings.IndexFunc(host, func(char rune) bool { return unicode.IsSpace(char) || unicode.IsControl(char) }) != -1 {
		return nil, errors.New("invalid SSH destination")
	}
	if len(argv) == 0 || argv[0] == "" {
		return nil, errors.New("expected an SSH command")
	}
	words := make([]string, len(argv))
	for i, word := range argv {
		if strings.ContainsRune(word, '\x00') {
			return nil, errors.New("SSH command contains a null byte")
		}
		words[i] = quoteLinuxWord(word)
	}
	// Send quoted argv through a fixed sh after the remote login shell. Stdin
	// stays attached to the command for binary input and multiplexed tunnels.
	source := "exec " + strings.Join(words, " ")
	script := "/bin/sh -c 'eval \"$(printf %s " + base64.StdEncoding.EncodeToString([]byte(source)) + " | base64 -d)\"'"
	path := "/usr/bin/ssh"
	if runtime.GOOS == "windows" {
		path = windowsSystemCommand("OpenSSH", "ssh.exe")
	}
	args := []string{"-T"}
	if config != "" {
		args = append(args, "-F", config)
	}
	for _, option := range []string{"BatchMode=yes", "ConnectTimeout=15", "ServerAliveInterval=15", "ServerAliveCountMax=3",
		"RequestTTY=no", "RemoteCommand=none", "ClearAllForwardings=yes", "PermitLocalCommand=no"} {
		args = append(args, "-o", option)
	}
	return exec.CommandContext(ctx, path, append(args, "--", host, script)...), nil
}

func WSLCommand(ctx context.Context, distro string, argv []string) (*exec.Cmd, error) {
	if runtime.GOOS != "windows" {
		return nil, errors.New("WSL requires Windows")
	}
	if distro == "" || len(distro) > 200 || strings.IndexFunc(distro, unicode.IsControl) != -1 {
		return nil, errors.New("invalid WSL distribution")
	}
	if len(argv) == 0 || argv[0] == "" {
		return nil, errors.New("expected a WSL command")
	}
	args := append([]string{"--distribution", distro, "--exec"}, argv...)
	return exec.CommandContext(ctx, windowsSystemCommand("wsl.exe"), args...), nil
}
