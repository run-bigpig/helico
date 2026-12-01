package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"helico/internal/channels"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := channels.RunGateway(ctx, os.Stdin, os.Stdout, channels.PlatformFactories()); err != nil {
		log.Fatal(err)
	}
}
