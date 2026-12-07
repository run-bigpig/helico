package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"helico/internal/agents/antigravity"
	"helico/internal/agents/codearts"
	"helico/internal/backend"
	"helico/internal/protocol"
	"helico/internal/usage"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		if child, ok := errors.AsType[*exec.ExitError](err); ok && child.ExitCode() > 0 {
			os.Exit(child.ExitCode())
		}
		for code, problem := range map[int]error{3: backend.ErrRemoteMissing, 4: backend.ErrRemoteNotFile, 5: backend.ErrRemoteTooLarge} {
			if errors.Is(err, problem) {
				os.Exit(code)
			}
		}
		log.Fatal(err)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 1 && args[0] == "usage-scan" {
		return usage.Serve(ctx, os.Stdin, os.Stdout)
	}
	if len(args) > 0 && args[0] == "codearts-bridge" {
		flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
		program := flags.String("codearts", "", "absolute path to the CodeArts executable")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 || !filepath.IsAbs(*program) {
			return errors.New("codearts-bridge requires --codearts with an absolute executable path")
		}
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		return codearts.Serve(ctx, *program, cwd, nil, os.Stdin, os.Stdout)
	}
	if len(args) > 0 && args[0] == "appimage-launch" {
		return launchAppImage(args[1:])
	}
	if len(args) > 0 && args[0] == "install-antigravity" {
		return installAntigravity(ctx, args[1:])
	}
	if len(args) == 1 && args[0] == "tunnel" {
		return backend.ServeTunnel(ctx, os.Stdin, os.Stdout)
	}
	if len(args) >= 2 && args[0] == "file" {
		return fileCommand(args[1:])
	}
	if len(args) > 0 && (args[0] == "ssh-exec" || args[0] == "wsl-exec") {
		return remoteCommand(ctx, args)
	}
	if len(args) == 0 || args[0] != "endpoint" {
		return fmt.Errorf("usage: helico-helper tunnel | endpoint [--home directory] [--start | --activate-wsl] | file read/put/is-directory")
	}
	flags := flag.NewFlagSet("endpoint", flag.ContinueOnError)
	home := flags.String("home", "", "helico data directory")
	start := flags.Bool("start", false, "start the Go core if it is down")
	activateWSL := flags.Bool("activate-wsl", false, "activate the Go core from this WSL bundle")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || *start && *activateWSL {
		return fmt.Errorf("unexpected endpoint arguments")
	}
	if *home == "" {
		path, err := backend.Home()
		if err != nil {
			return err
		}
		*home = path
	}
	timeout := 12 * time.Second
	if *activateWSL {
		timeout = 20 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var endpoint protocol.CoreEndpoint
	var err error
	switch {
	case *activateWSL:
		endpoint, err = backend.ActivateWSLCore(ctx, *home)
	case *start:
		endpoint, err = backend.NewLauncher(*home).Endpoint(ctx)
	default:
		endpoint, err = backend.ReadEndpoint(*home)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(endpoint)
}

func installAntigravity(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("install-antigravity", flag.ContinueOnError)
	home := flags.String("home", "", "helico data directory")
	archive := flags.String("archive", "", "local copy of the pinned Antigravity archive")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected Antigravity installation arguments")
	}
	if *home == "" {
		data, err := backend.Home()
		if err != nil {
			return err
		}
		*home = data
	}
	return antigravity.Install(ctx, *home, *archive, os.Stdout)
}

func remoteCommand(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	var host, config, distro *string
	if args[0] == "ssh-exec" {
		host = flags.String("host", "", "OpenSSH destination")
		config = flags.String("config", "", "optional OpenSSH configuration file")
	} else {
		distro = flags.String("distro", "", "WSL distribution")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	var command *exec.Cmd
	var err error
	if host != nil {
		command, err = backend.SSHCommand(ctx, *host, *config, flags.Args())
	} else {
		command, err = backend.WSLCommand(ctx, *distro, flags.Args())
	}
	if err != nil {
		return err
	}
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	return command.Run()
}

func fileCommand(args []string) error {
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	switch args[0] {
	case "read":
		limit := flags.Int64("max-bytes", backend.MaxRemoteRead, "maximum bytes returned")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 1 {
			return fmt.Errorf("expected one file path")
		}
		return backend.ReadRemoteFile(flags.Arg(0), *limit, os.Stdout)
	case "put":
		home := flags.String("home", "", "helico data directory")
		area := flags.String("area", "drops", "drops or downloads")
		archive := flags.Bool("tar", false, "receive an uncompressed tar archive")
		size := flags.Int64("size", -1, "expected transfer size in bytes")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 1 {
			return fmt.Errorf("expected the file or folder name")
		}
		if *home == "" {
			path, err := backend.Home()
			if err != nil {
				return err
			}
			*home = path
		}
		path, err := backend.ReceiveRemoteDrop(*home, *area, flags.Arg(0), *archive, *size, os.Stdin)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(path)
	case "is-directory":
		if len(args) != 2 {
			return fmt.Errorf("expected one directory path")
		}
		info, err := os.Stat(args[1])
		if errors.Is(err, os.ErrNotExist) || err == nil && !info.IsDir() {
			os.Exit(1)
		}
		return err
	default:
		return fmt.Errorf("unknown file operation %s", args[0])
	}
}
