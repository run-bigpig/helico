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

	"helico/internal/remoteaccess"
)

func main() {
	data := os.Getenv("STATE_DIRECTORY")
	if data == "" {
		data = "helico-bridge-data"
	}
	webRoot := os.Getenv("HELICO_REMOTE_WEB_DIR")
	if webRoot == "" {
		if executable, err := os.Executable(); err == nil {
			webRoot = filepath.Join(filepath.Dir(executable), "www")
		}
	}
	port := flag.Int("port", 7830, "remote access listen port")
	host := flag.String("host", "", "bind address")
	dir := flag.String("data", data, "persistent registration, binding and notification data directory")
	origin := flag.String("origin", os.Getenv("HELICO_PUBLIC_ORIGIN"), "HTTPS public origin")
	webDir := flag.String("web-dir", webRoot, "built Helico H5 directory")
	cert := flag.String("tls-cert", "", "TLS certificate chain PEM")
	key := flag.String("tls-key", "", "TLS private key PEM")
	trustedProxy := flag.Bool("tls-proxy", false, "accept HTTPS termination only on a loopback listener")
	flag.Parse()
	if (*cert == "") != (*key == "") || (*trustedProxy && *cert != "") {
		log.Fatal("direct TLS requires both a certificate and key and cannot be combined with -tls-proxy")
	}
	if *trustedProxy && *host != "127.0.0.1" && *host != "::1" {
		log.Fatal("TLS proxy mode requires a loopback bind address")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	config := remoteaccess.Config{Origin: *origin, WebDir: *webDir, DataDir: *dir, TrustedTLSProxy: *trustedProxy,
		AppID: os.Getenv("HELICO_FEISHU_APP_ID"), AppSecret: os.Getenv("HELICO_FEISHU_APP_SECRET"),
		TenantKey: os.Getenv("HELICO_FEISHU_TENANT_KEY"), EnrollmentToken: os.Getenv("HELICO_ENROLLMENT_TOKEN")}
	if err := run(ctx, net.JoinHostPort(*host, fmt.Sprint(*port)), *cert, *key, config); err != nil {
		log.Fatal(err)
	}
}

func run(parent context.Context, addr, cert, key string, config remoteaccess.Config) error {
	ctx, stop := context.WithCancel(parent)
	defer stop()
	config.AllowHTTP = cert == "" && !config.TrustedTLSProxy
	service, err := remoteaccess.New(ctx, config)
	if err != nil {
		return err
	}
	bot, err := service.OpenBot()
	if err != nil {
		return err
	}
	var failed chan error
	if bot != nil {
		failed = make(chan error, 1)
		botDone := make(chan struct{})
		go func() {
			defer close(botDone)
			failed <- bot.Run(ctx)
		}()
		defer func() {
			stop()
			<-botDone
			_ = bot.Close()
		}()
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	server := &http.Server{Handler: service, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 20 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 16 << 10}
	defer server.Close()
	done := make(chan error, 1)
	go func() {
		if cert != "" {
			done <- server.ServeTLS(listener, cert, key)
		} else {
			done <- server.Serve(listener)
		}
	}()
	log.Printf("[helico-bridge] listening on %d", listener.Addr().(*net.TCPAddr).Port)
	select {
	case err := <-done:
		return err
	case err := <-failed:
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return fmt.Errorf("Feishu notification worker stopped: %w", err)
		}
		return errors.New("Feishu notification worker stopped")
	case <-ctx.Done():
		return nil
	}
}
