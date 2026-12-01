package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"helico/internal/gateway"
)

func main() {
	data := os.Getenv("STATE_DIRECTORY")
	if data == "" {
		data = "helico-bridge-data"
	}
	port := flag.Int("port", 7830, "phone bridge port")
	host := flag.String("host", "", "bind address")
	dir := flag.String("data", data, "bridge identity registry directory")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	bridge, err := gateway.NewBridge(ctx, *dir)
	if err != nil {
		log.Fatal(err)
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(*host, fmt.Sprint(*port)))
	if err != nil {
		log.Fatal(err)
	}
	server := &http.Server{Handler: bridge, ReadHeaderTimeout: 5 * time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	log.Printf("[helico-bridge] listening on %d", listener.Addr().(*net.TCPAddr).Port)
	select {
	case err := <-done:
		log.Fatal(err)
	case <-ctx.Done():
		_ = server.Close()
	}
}
