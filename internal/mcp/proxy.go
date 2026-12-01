package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"sync"
	"time"
)

const maxMessage = 16 * 1024 * 1024

type frameWriter struct {
	mu      sync.Mutex
	encoder *json.Encoder
}

func (writer *frameWriter) send(msg message) error {
	writer.mu.Lock()
	defer writer.mu.Unlock()
	return writer.encoder.Encode(msg)
}

func scanMessages(input io.Reader, receive func(message) error) error {
	reader := bufio.NewScanner(input)
	reader.Buffer(make([]byte, 64*1024), maxMessage)
	for reader.Scan() {
		if msg := decodeMessage(reader.Bytes()); msg != nil {
			if err := receive(msg); err != nil {
				return err
			}
		}
	}
	return reader.Err()
}

func RunUser(ctx context.Context, installDir string, options BuiltinOptions, server ResolvedServer, readOnly bool, input io.ReadCloser, output, stderr io.Writer) error {
	var filter *readOnlyFilter
	if readOnly {
		filter = newReadOnlyFilter()
	}
	var gate *userMCPGate
	if options.DSHStage != "" || options.PiStage != "" {
		ctx, stop := context.WithCancel(ctx)
		gate = &userMCPGate{ctx: ctx, stop: stop, options: options, server: server.Name, pending: make(map[string]context.CancelFunc)}
		defer gate.close()
	}
	switch server.Type {
	case "stdio":
		cmd, err := Command(ctx, installDir, options.Home, server.Command)
		if err != nil {
			return err
		}
		cmd.Stderr = stderr
		if filter == nil && gate == nil {
			cmd.Stdin, cmd.Stdout = input, output
			return runStdio(cmd)
		}
		return filterStdio(ctx, cmd, filter, gate, input, output)
	case "http":
		return proxyHTTP(ctx, server, filter, gate, input, output)
	default:
		return errors.New("unknown user MCP transport")
	}
}

func runStdio(cmd *exec.Cmd) error {
	return runStdioWithStart(cmd, nil)
}

func runStdioWithStart(cmd *exec.Cmd, started func()) error {
	scope, err := prepareProcess(cmd)
	if err != nil {
		return err
	}
	defer scope.close()
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := scope.started(); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	if started != nil {
		started()
	}
	return cmd.Wait()
}

func filterStdio(ctx context.Context, cmd *exec.Cmd, filter *readOnlyFilter, gate *userMCPGate, input io.ReadCloser, output io.Writer) error {
	scope, err := prepareProcess(cmd)
	if err != nil {
		return err
	}
	defer scope.close()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	defer stdout.Close()
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := scope.started(); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	writer := &frameWriter{encoder: json.NewEncoder(output)}
	fromAgent := make(chan error, 1)
	go func() {
		defer stdin.Close()
		encoder := &frameWriter{encoder: json.NewEncoder(stdin)}
		fromAgent <- scanMessages(input, func(msg message) error {
			if filter.discard(msg) {
				return nil
			}
			if denied := filter.fromAgent(msg); denied != nil {
				return writer.send(denied)
			}
			return gate.relay(msg, encoder.send, writer.send)
		})
	}()
	fromServer := make(chan error, 1)
	go func() {
		fromServer <- scanMessages(stdout, func(msg message) error { return writer.send(filter.fromServer(msg)) })
	}()
	var relayErr error
	select {
	case <-ctx.Done():
		scope.kill()
		relayErr = ctx.Err()
	case relayErr = <-fromServer:
		_ = stdin.Close()
	case relayErr = <-fromAgent:
		if relayErr != nil {
			scope.kill()
		}
		select {
		case serverErr := <-fromServer:
			relayErr = errors.Join(relayErr, serverErr)
		case <-ctx.Done():
			scope.kill()
		case <-time.After(2 * time.Second):
			scope.kill()
		}
	}
	_ = input.Close()
	timer := time.AfterFunc(2*time.Second, scope.kill)
	defer timer.Stop()
	return errors.Join(relayErr, cmd.Wait())
}
