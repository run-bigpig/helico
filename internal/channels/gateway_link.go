package channels

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
)

// GatewayLink carries commands and events over a private child process's pipes.
type GatewayLink struct {
	commands chan Command
	events   chan Event
	cancel   context.CancelFunc
	stopping <-chan struct{}
	done     chan struct{}
}

// StartGateway starts the channel gateway and reads its newline-delimited events.
func StartGateway(ctx context.Context, binary string) (*GatewayLink, error) {
	ctx, cancel := context.WithCancel(ctx)
	command := exec.CommandContext(ctx, binary)
	command.Stderr = os.Stderr
	input, err := command.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	output, err := command.StdoutPipe()
	if err != nil {
		cancel()
		_ = input.Close()
		return nil, err
	}
	if err := command.Start(); err != nil {
		cancel()
		_ = input.Close()
		_ = output.Close()
		return nil, err
	}
	link := &GatewayLink{
		commands: make(chan Command, 128),
		events:   make(chan Event, 32),
		cancel:   cancel,
		stopping: ctx.Done(),
		done:     make(chan struct{}),
	}
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		defer input.Close()
		writer := json.NewEncoder(input)
		for {
			select {
			case next := <-link.commands:
				if writer.Encode(next) != nil {
					cancel()
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		defer close(link.done)
		defer close(link.events)
		scanner := bufio.NewScanner(output)
		scanner.Buffer(make([]byte, 64<<10), 2<<20)
		for scanner.Scan() {
			var event Event
			if json.Unmarshal(scanner.Bytes(), &event) != nil {
				break
			}
			select {
			case link.events <- event:
			case <-ctx.Done():
			}
			if ctx.Err() != nil {
				break
			}
		}
		cancel()
		_ = command.Wait()
		<-writerDone
	}()
	return link, nil
}

// Events receives the gateway's events and closes when the link exits.
func (link *GatewayLink) Events() <-chan Event {
	return link.events
}

// Send queues a command while the link is running. A full queue stops the link so the core can reconnect.
func (link *GatewayLink) Send(command Command) bool {
	select {
	case <-link.stopping:
		return false
	default:
	}
	select {
	case link.commands <- command:
		return true
	default:
		// Unacknowledged events are replayed, and pending deliveries remain in SQLite.
		link.Stop()
		return false
	}
}

// Stop starts shutting down the gateway.
func (link *GatewayLink) Stop() {
	link.cancel()
}

// Close stops the gateway and waits for the process and its pipe workers.
func (link *GatewayLink) Close() {
	link.Stop()
	<-link.done
}
