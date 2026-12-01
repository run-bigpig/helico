package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

// Run serves a gateway child over its parent's private standard input and output pipes.
func Run(ctx context.Context, input io.Reader, output io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	commands := make(chan Command)
	go func() {
		defer close(commands)
		reader := json.NewDecoder(input)
		for {
			var command Command
			if reader.Decode(&command) != nil {
				return
			}
			select {
			case commands <- command:
			case <-ctx.Done():
				return
			}
		}
	}()
	var config *Config
	select {
	case <-ctx.Done():
		return nil
	case command, open := <-commands:
		if !open {
			return nil
		}
		if command.Type != "start" || command.Config == nil {
			return errors.New("expected gateway startup configuration")
		}
		config = command.Config
	}
	writer := json.NewEncoder(output)
	var writerMu sync.Mutex
	emit := func(event Event) error {
		writerMu.Lock()
		defer writerMu.Unlock()
		return writer.Encode(event)
	}
	gateway, err := New(ctx, *config, emit)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", fmt.Sprintf(":%d", config.Port))
	if err != nil {
		reason := "error"
		if portInUse(err) {
			reason = "port-in-use"
		}
		_ = emit(Event{Type: "failed", Reason: reason, Message: err.Error()})
		return err
	}
	server := &http.Server{Handler: gateway, ReadHeaderTimeout: 5 * time.Second}
	defer server.Close()
	defer func() {
		cancel()
		// Serialize with admissions so no handler can add work after Wait starts.
		gateway.mu.Lock()
		gateway.mu.Unlock()
		closed := make(chan struct{})
		go func() { gateway.work.Wait(); close(closed) }()
		select {
		case <-closed:
		case <-time.After(2 * time.Second):
		}
	}()
	if err := emit(Event{Type: "listening", Port: listener.Addr().(*net.TCPAddr).Port}); err != nil {
		_ = listener.Close()
		return err
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-done:
			return err
		case command, open := <-commands:
			if !open {
				return nil
			}
			gateway.Apply(command)
		}
	}
}
