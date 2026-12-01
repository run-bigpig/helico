package backend

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/gofrs/flock"

	"helico/internal/protocol"
)

// ActivateInstalledCore exchanges the independent Go core for the one from the
// selected release. The daemon retains ownership of sessions.
func ActivateInstalledCore(ctx context.Context, home string) error {
	current, err := ReadEndpoint(home)
	if err != nil || current.Product != "helico" || current.Version == protocol.AppVersion {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	if !responds(ctx, current) {
		return nil
	}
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
			break
		}
	}
	lock := flock.New(filepath.Join(home, "core.lock"))
	defer lock.Close()
	held, err := lock.TryLockContext(ctx, 50*time.Millisecond)
	if err != nil {
		return err
	}
	if !held {
		return errors.New("installed core could not take ownership of the data directory")
	}
	return nil
}
