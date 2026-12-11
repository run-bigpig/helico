package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/gofrs/flock"

	"helico/internal/agents/claude"
	"helico/internal/backend"
	"helico/internal/core"
	"helico/internal/store"
)

func main() {
	if err := claude.NormalizeGitBashPath(); err != nil {
		log.Printf("Configure Claude Code Git Bash path: %v", err)
	}
	home := flag.String("home", "", "helico data directory")
	port := flag.Int("port", 0, "loopback port (zero chooses an available port)")
	noRemoteAccess := flag.Bool("no-remote-access", false, "do not register the remote access companion")
	flag.Parse()
	if *home == "" {
		var err error
		*home, err = backend.Home()
		if err != nil {
			log.Fatal(err)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *home, *port, coreOptions{remoteAccess: !*noRemoteAccess}); err != nil {
		log.Fatal(err)
	}
}

type coreOptions struct{ remoteAccess bool }

func run(ctx context.Context, home string, port int, options coreOptions) error {
	if err := os.MkdirAll(home, 0700); err != nil {
		return err
	}
	lock := flock.New(filepath.Join(home, "core.lock"))
	held, err := lock.TryLock()
	if err != nil {
		return err
	}
	if !held {
		return errors.New("a Go core already owns this data directory")
	}
	defer lock.Close()

	if err := backend.CheckDataOwner(ctx, home); err != nil {
		return err
	}
	if err := loadWSLPath(ctx); err != nil {
		log.Printf("Load WSL shell PATH: %v", err)
	}
	database := filepath.Join(home, backend.DatabaseFile)
	_, statErr := os.Stat(database)
	db, err := store.Open(ctx, database)
	if err != nil {
		return err
	}
	defer db.Close()
	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return err
	}
	defer listener.Close()
	endpoint, err := backend.PublishEndpoint(home, listener.Addr().(*net.TCPAddr).Port)
	if err != nil {
		return err
	}
	defer os.Remove(filepath.Join(home, backend.EndpointFile))
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	rpc := core.NewServer(ctx, db, endpoint.Token, userHome, home)
	defer rpc.Close()
	if err := rpc.StartImageCLI(endpoint.Port); err != nil {
		log.Printf("Start image CLI: %v", err)
	}
	channelBinary, err := backend.CompanionPath("helico-channel-gateway")
	if err != nil {
		return err
	}
	if err := rpc.StartChannels(channelBinary); err != nil {
		return err
	}
	if options.remoteAccess {
		binary, err := backend.CompanionPath("helico-gateway")
		if err == nil {
			err = rpc.StartMobile(endpoint, binary)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("Configure remote access: %v", err)
		}
	}
	rpc.StartPullRequests()
	rpc.StartAgentUsage()
	rpc.StartAgentDelegation()
	if err := rpc.StartSchedules(errors.Is(statErr, os.ErrNotExist)); err != nil {
		return err
	}
	rpc.StartAwake()
	server := &http.Server{Handler: rpc, ReadHeaderTimeout: 5 * time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case err := <-done:
		return err
	case <-rpc.Done():
		rpc.Close()
		deadline, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return server.Shutdown(deadline)
	}
}
