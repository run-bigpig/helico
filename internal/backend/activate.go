package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/gofrs/flock"

	"helico/internal/protocol"
)

// activateInstalledCore keeps checking until the selected release owns the
// endpoint. An earlier desktop can reconnect and start its own core during handoff.
func activateInstalledCore(ctx context.Context, home string, start func() error, matchesBundle func(protocol.CoreEndpoint) bool) (protocol.CoreEndpoint, error) {
	if err := os.MkdirAll(home, 0700); err != nil {
		return protocol.CoreEndpoint{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	lock := flock.New(filepath.Join(home, "core.lock"))
	defer lock.Close()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	var retiredToken string
	var nextStart time.Time
	for ctx.Err() == nil {
		current, err := ReadEndpoint(home)
		if err == nil && responds(ctx, current) {
			if current.Product != "helico" {
				return protocol.CoreEndpoint{}, errDataOwner
			}
			if current.Version == protocol.AppVersion && current.ProtocolVersion == protocol.Version &&
				(matchesBundle == nil || matchesBundle(current)) {
				return current, nil
			}
			if current.Token != retiredToken {
				if err := retireLocalCore(ctx, current); err != nil && responds(ctx, current) {
					return protocol.CoreEndpoint{}, err
				}
				retiredToken = current.Token
			}
		} else if time.Now().After(nextStart) {
			held, err := lock.TryLock()
			if err != nil {
				return protocol.CoreEndpoint{}, err
			}
			if held {
				if err := lock.Unlock(); err != nil {
					return protocol.CoreEndpoint{}, err
				}
				if err := start(); err != nil {
					return protocol.CoreEndpoint{}, err
				}
				nextStart = time.Now().Add(500 * time.Millisecond)
			}
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	return protocol.CoreEndpoint{}, fmt.Errorf("activate installed core %s: %w (see core.log)", protocol.AppVersion, ctx.Err())
}

// The independent daemon retains ownership of sessions while the core exits.
func retireLocalCore(ctx context.Context, current protocol.CoreEndpoint) error {
	conn, response, err := websocket.Dial(ctx, current.URL(), nil)
	if err != nil {
		if response != nil && response.Body != nil {
			response.Body.Close()
		}
		return err
	}
	defer conn.CloseNow()
	if err := wsjson.Write(ctx, conn, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "system.retireLocalCore"}); err != nil {
		return err
	}
	for {
		var reply struct {
			ID    int                `json:"id"`
			Error *protocol.RPCError `json:"error"`
		}
		_, data, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		if json.Unmarshal(data, &reply) == nil && reply.ID == 1 {
			if reply.Error != nil {
				return reply.Error
			}
			return nil
		}
	}
}
