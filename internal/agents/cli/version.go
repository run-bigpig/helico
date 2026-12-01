package cli

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"helico/internal/process"
)

// Check represents an Agent CLI version probe result.
type Check struct {
	Status  string  `json:"status"`
	Version *string `json:"version"`
	Reason  *string `json:"reason"`
}

var versionPattern = regexp.MustCompile(`\d+\.\d+\.\d+`)

// ParseVersion extracts the first major.minor.patch version from command output.
func ParseVersion(text string) string {
	return versionPattern.FindString(text)
}

// ProbeBuffer stops a probe that tries to emit more than 16 KiB.
type ProbeBuffer struct{ buffer bytes.Buffer }

// Write appends probe output within its limit.
func (b *ProbeBuffer) Write(data []byte) (int, error) {
	if b.buffer.Len()+len(data) > 16*1024 {
		return 0, errors.New("CLI version output exceeded 16 KiB")
	}
	return b.buffer.Write(data)
}

// Bytes returns the probe output.
func (b *ProbeBuffer) Bytes() []byte {
	return b.buffer.Bytes()
}

// ProbeVersion probes a native launcher and leaves unresolved Windows shims unverified.
func ProbeVersion(ctx context.Context, path string) (Check, string) {
	if runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(path), ".exe") {
		return Check{Status: "unverified", Reason: new("windows-shim")}, ""
	}
	return RunVersion(ctx, path, "", nil, 5*time.Second)
}

// RunVersion probes a resolved CLI with the given arguments and environment.
func RunVersion(ctx context.Context, path, dir string, env map[string]string, timeout time.Duration, prefix ...string) (Check, string) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return Check{Status: "unverified", Reason: new("probe-failed")}, ""
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	command := exec.CommandContext(ctx, absolute, append(slices.Clone(prefix), "--version")...)
	command.Dir, command.WaitDelay = dir, time.Second
	if len(env) > 0 {
		command.Env = command.Environ()
		for key, value := range env {
			command.Env = append(command.Env, key+"="+value)
		}
	}
	process.HideConsole(command)
	var output, diagnostic ProbeBuffer
	command.Stdout, command.Stderr = &output, &diagnostic
	if err := command.Run(); err != nil {
		return Check{Status: "unverified", Reason: new("probe-failed")}, ""
	}
	printed := string(output.Bytes())
	version := ParseVersion(printed)
	if version == "" {
		version = ParseVersion(string(diagnostic.Bytes()))
	}
	check := Check{Status: "responded"}
	if version != "" {
		check.Version = new(version)
	}
	return check, printed
}
