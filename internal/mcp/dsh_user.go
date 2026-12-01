package mcp

import (
	"context"
	"errors"
	"sync"

	"helico/internal/protocol"
)

func authorizeDSHMCP(ctx context.Context, options BuiltinOptions, call protocol.DSHMCPCall) error {
	result, err := awaitDSHInteraction(ctx, options, "dshTools.approveMCP", protocol.DSHInteraction{MCP: &call})
	if err != nil {
		return err
	}
	if result.Outcome != "allowed" {
		return errors.New("The MCP tool call was declined.")
	}
	return ctx.Err()
}

type userMCPGate struct {
	ctx     context.Context
	stop    context.CancelFunc
	options BuiltinOptions
	server  string
	mu      sync.Mutex
	closed  bool
	pending map[string]context.CancelFunc
	workers sync.WaitGroup
}

func (gate *userMCPGate) close() {
	if gate != nil {
		gate.stop()
		gate.mu.Lock()
		gate.closed = true
		gate.mu.Unlock()
		gate.workers.Wait()
	}
}

// Authorization runs independently of the client's input loop so cancellation
// can clear a waiting approval before a tool call reaches the user server.
func (gate *userMCPGate) relay(msg message, forward, reply func(message) error) error {
	if gate == nil {
		return forward(msg)
	}
	params := decodeMessage(msg["params"])
	switch msg.method() {
	case "notifications/cancelled":
		gate.mu.Lock()
		cancel := gate.pending[string(params["requestId"])]
		if cancel != nil {
			cancel()
		}
		gate.mu.Unlock()
		if cancel != nil {
			return nil
		}
	case "tools/call":
		if !msg.requested() {
			return nil
		}
		id := string(msg["id"])
		gate.mu.Lock()
		if gate.closed {
			gate.mu.Unlock()
			return gate.ctx.Err()
		}
		if gate.pending[id] != nil || len(gate.pending) >= 32 {
			gate.mu.Unlock()
			return reply(replyError(msg["id"], -32603, "too many or duplicate pending MCP calls"))
		}
		ctx, cancel := context.WithCancel(gate.ctx)
		gate.pending[id] = cancel
		gate.workers.Go(func() {
			defer cancel()
			call := protocol.DSHMCPCall{
				Server: gate.server, Tool: params.text("name"), Arguments: params["arguments"],
			}
			var err error
			if gate.options.PiStage != "" {
				err = authorizePiMCP(ctx, gate.options, call)
			} else {
				err = authorizeDSHMCP(ctx, gate.options, call)
			}
			gate.mu.Lock()
			defer gate.mu.Unlock()
			delete(gate.pending, id)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				_ = reply(replyError(msg["id"], -32602, err.Error()))
				return
			}
			_ = forward(msg)
		})
		gate.mu.Unlock()
		return nil
	}
	return forward(msg)
}
