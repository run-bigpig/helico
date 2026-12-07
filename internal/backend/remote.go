package backend

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"path"
	"runtime"
	"strings"
	"time"

	"helico/internal/browser"
	"helico/internal/protocol"
	"helico/internal/remotebundle"
)

type remoteBackend struct {
	location    Location
	shellHome   string
	dataHome    string
	helper      string
	sshConfig   string
	endpoint    protocol.CoreEndpoint
	browserHost browser.HostEndpoint
	link        *TunnelLink
	stopLink    context.CancelFunc
}

func (r *remoteBackend) command(ctx context.Context, args ...string) (*exec.Cmd, error) {
	var command *exec.Cmd
	var err error
	if r.location.Kind == "wsl" {
		command, err = WSLCommand(ctx, r.location.Distro, args)
	} else {
		command, err = SSHCommand(ctx, r.location.Host, r.sshConfig, args)
	}
	if err == nil && runtime.GOOS == "windows" {
		detach(command)
	}
	return command, err
}

func (r *remoteBackend) output(ctx context.Context, args ...string) ([]byte, error) {
	command, err := r.command(ctx, args...)
	if err != nil {
		return nil, err
	}
	command.WaitDelay = time.Second
	return command.Output()
}

func remoteFailure(kind string, err error) *LocationProblem {
	var exit *exec.ExitError
	detail := err.Error()
	if errors.As(err, &exit) && len(exit.Stderr) > 0 {
		detail += ": " + strings.TrimSpace(string(exit.Stderr))
	}
	return &LocationProblem{Kind: kind, Detail: detail}
}

func (r *remoteBackend) prepare(ctx context.Context, source func(string) string, dataHome string) *LocationProblem {
	probe, stopProbe := context.WithTimeout(ctx, 25*time.Second)
	defer stopProbe()
	if r.location.Kind == "wsl" {
		distros, err := ListWSLDistros(probe)
		if err != nil {
			return remoteFailure("wsl-unknown", err)
		}
		version := 0
		for _, distro := range distros {
			if strings.EqualFold(distro.Name, r.location.Distro) {
				version = distro.Version
				break
			}
		}
		if version != 2 {
			kind := "distro-missing"
			if version == 1 {
				kind = "distro-wsl1"
			}
			return &LocationProblem{Kind: kind, Distro: r.location.Distro}
		}
	}
	identity, err := r.output(probe, "/bin/sh", "-c", `printf '%s\n%s\n%s\n' "$(uname -s)" "$(uname -m)" "$HOME"`)
	stopProbe()
	if err != nil {
		problem := remoteFailure("start", err)
		if r.location.Kind == "ssh" {
			message := strings.ToLower(problem.Detail)
			switch {
			case strings.Contains(message, "host key verification failed"), strings.Contains(message, "remote host identification has changed"):
				problem.Kind = "ssh-host-key"
			case strings.Contains(message, "permission denied"):
				problem.Kind = "ssh-auth"
			default:
				problem.Kind = "ssh-unreachable"
			}
		}
		return problem
	}
	lines := strings.Split(strings.TrimRight(string(identity), "\r\n"), "\n")
	if len(lines) != 3 || !path.IsAbs(lines[2]) || strings.ContainsRune(lines[2], 0) {
		return &LocationProblem{Kind: "login-environment"}
	}
	if lines[0] != "Linux" {
		if r.location.Kind == "ssh" {
			return &LocationProblem{Kind: "os", OS: lines[0]}
		}
		return &LocationProblem{Kind: "start", Detail: "WSL did not report a Linux environment"}
	}
	var cpu string
	switch lines[1] {
	case "x86_64", "amd64":
		cpu = "amd64"
	case "aarch64", "arm64":
		cpu = "arm64"
	default:
		return &LocationProblem{Kind: "arch", Arch: lines[1]}
	}
	r.shellHome = lines[2]
	r.dataHome = path.Join(r.shellHome, ".helico")
	if dataHome != "" {
		if !path.IsAbs(dataHome) || strings.ContainsRune(dataHome, 0) {
			return &LocationProblem{Kind: "install", Detail: "remote data directory must be an absolute Linux path"}
		}
		r.dataHome = path.Clean(dataHome)
	}
	local := source(cpu)
	if info, err := os.Stat(local + ".tar.gz"); err == nil && info.Mode().IsRegular() && info.Size() != 0 {
		local += ".tar.gz"
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return remoteFailure("install", err)
	}
	fingerprint, err := remotebundle.Fingerprint(local)
	if err != nil {
		return remoteFailure("install", err)
	}
	remote := path.Join(r.dataHome, "runtime", protocol.AppVersion+"-"+fingerprint)
	install, stopInstall := context.WithTimeout(ctx, 2*time.Minute)
	defer stopInstall()
	if err := r.install(install, local, remote); err != nil {
		return remoteFailure("install", err)
	}
	nodeCtx, stopNode := context.WithTimeout(ctx, 18*time.Minute)
	defer stopNode()
	if err := r.prepareNode(nodeCtx, remote, cpu); err != nil {
		return remoteFailure("node-download", err)
	}
	r.helper = path.Join(remote, "helico-helper")
	return nil
}

func (r *remoteBackend) install(ctx context.Context, local, remote string) error {
	const hasBundle = `[ -x "$1/helico-core" ] && [ -x "$1/helico-daemon" ] && [ -x "$1/helico-helper" ] &&
		[ -x "$1/helico-channel-gateway" ] && [ -x "$1/helico-mcp" ] && [ -x "$1/helico-image" ]`
	if _, err := r.output(ctx, "/bin/sh", "-c", hasBundle, "bundle", remote); err == nil {
		return nil
	}
	const installBundle = `set -eu
		umask 077
		base=${1%/*}
		mkdir -p "$base"
		stage=$(mktemp -d "$base/.stage.XXXXXX")
		trap 'rm -rf -- "$stage"' EXIT
		tar -xz --file - --directory "$stage" --no-same-owner --no-same-permissions
		check() { ` + hasBundle + `; }
		if ! check "$stage"; then
			printf '%s\n' 'Helico runtime bundle is incomplete' >&2
			exit 1
		fi
		if ! mv -T "$stage" "$1" 2>/dev/null; then
			check "$1"
		fi`
	command, err := r.command(ctx, "/bin/sh", "-c", installBundle, "bundle", remote)
	if err != nil {
		return err
	}
	command.WaitDelay = 3 * time.Second
	if strings.HasSuffix(local, ".tar.gz") {
		archive, err := os.Open(local)
		if err != nil {
			return err
		}
		defer archive.Close()
		command.Stdin = archive
	} else {
		input, writer := io.Pipe()
		defer input.Close()
		command.Stdin = input
		go func() {
			compressed := gzip.NewWriter(writer)
			err := remotebundle.WriteTar(local, compressed)
			_ = writer.CloseWithError(errors.Join(err, compressed.Close()))
		}()
	}
	_, err = command.Output()
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func (r *remoteBackend) close() {
	if r.link != nil {
		r.link.Close()
		r.link = nil
	}
	if r.stopLink != nil {
		r.stopLink()
		r.stopLink = nil
	}
}

func (r *remoteBackend) connect(ctx, lifetime context.Context) (protocol.CoreEndpoint, error) {
	if r.link != nil && responds(ctx, r.endpoint) {
		return r.endpoint, nil
	}
	r.close()
	start := "--start"
	if r.location.Kind == "wsl" {
		start = "--activate-wsl"
	}
	raw, err := r.output(ctx, r.helper, "endpoint", "--home", r.dataHome, start)
	if err != nil {
		return protocol.CoreEndpoint{}, err
	}
	var endpoint protocol.CoreEndpoint
	if json.Unmarshal(raw, &endpoint) != nil || endpoint.Product != "helico" || endpoint.ProtocolVersion != protocol.Version ||
		endpoint.Port < 1 || endpoint.Port > 65535 || endpoint.Token == "" || endpoint.PID < 1 {
		return protocol.CoreEndpoint{}, errors.New("remote Go core returned an incompatible endpoint")
	}
	linkCtx, stop := context.WithCancel(lifetime)
	command, err := r.command(linkCtx, r.helper, "tunnel")
	if err != nil {
		stop()
		return protocol.CoreEndpoint{}, err
	}
	command.Stderr = log.Writer()
	fromHelper, err := command.StdoutPipe()
	if err != nil {
		stop()
		return protocol.CoreEndpoint{}, err
	}
	toHelper, err := command.StdinPipe()
	if err == nil {
		err = command.Start()
	}
	if err != nil {
		stop()
		fromHelper.Close()
		if toHelper != nil {
			toHelper.Close()
		}
		return protocol.CoreEndpoint{}, err
	}
	wait := context.AfterFunc(ctx, stop)
	config := TunnelConfig{Dial: &TunnelDial{Port: endpoint.Port}}
	if r.location.Kind == "ssh" {
		config.Connect = new(true)
	}
	if r.browserHost.Port != 0 {
		config.Listen = &TunnelListen{
			EndpointFile: path.Join(r.dataHome, "browser", "host.json"),
			Endpoint:     map[string]any{"token": r.browserHost.Token, "protocolVersion": r.browserHost.ProtocolVersion},
		}
	}
	link, err := ConnectTunnel(linkCtx, fromHelper, toHelper, config, r.browserHost.Port)
	wait()
	if err != nil {
		stop()
		_ = command.Wait()
		return protocol.CoreEndpoint{}, err
	}
	go func() {
		<-link.Done
		stop()
		_ = command.Wait()
	}()
	endpoint.Port = link.LocalPort
	r.endpoint, r.link, r.stopLink = endpoint, link, stop
	return endpoint, nil
}

func sshAvailable() bool {
	ssh := "/usr/bin/ssh"
	if runtime.GOOS == "windows" {
		ssh = windowsSystemCommand("OpenSSH", "ssh.exe")
	}
	_, err := exec.LookPath(ssh)
	return err == nil
}
