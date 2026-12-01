package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/gofrs/flock"

	"helico/internal/backend"
	"helico/internal/daemon"
)

func main() {
	home := flag.String("home", "", "helico data directory")
	flag.Parse()
	if *home == "" {
		var err error
		*home, err = backend.Home()
		if err != nil {
			log.Fatal(err)
		}
	}
	if err := run(*home); err != nil {
		log.Fatal(err)
	}
}

func run(home string) error {
	if err := os.MkdirAll(home, 0700); err != nil {
		return err
	}
	lock := flock.New(filepath.Join(home, "daemon-v3.lock"))
	held, err := lock.TryLock()
	if err != nil || !held {
		return err
	}
	defer lock.Close()
	listener, err := daemon.Listen(home)
	if err != nil {
		return err
	}
	defer listener.Close()
	log.Printf("daemon protocol %d listening at %s", daemon.ProtocolVersion, daemon.Endpoint(home))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return daemon.Serve(ctx, listener)
}
