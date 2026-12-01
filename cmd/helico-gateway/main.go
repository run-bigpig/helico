package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"helico/internal/gateway"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := gateway.Run(ctx, os.Stdin, os.Stdout); err != nil {
		log.Fatal(err)
	}
}
