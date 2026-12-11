package gateway

import (
	"context"
	"regexp"
	"time"

	"github.com/coder/websocket"
)

const (
	BridgeHealthPath  = "/v1/health"
	bridgeServiceName = "helico-bridge"
)

type bridgeHealth struct {
	Service string `json:"service"`
}

var (
	bridgeIDPattern     = regexp.MustCompile(`^[A-Za-z0-9_-]{22}$`)
	bridgeStreamPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16}$`)
	bridgeRetry         = []time.Duration{time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute}
)

type bridgeControl struct {
	Type     string          `json:"type"`
	Stream   string          `json:"stream,omitempty"`
	From     string          `json:"from,omitempty"`
	Bindings []FeishuBinding `json:"bindings,omitempty"`
	Request  string          `json:"request,omitempty"`
	Result   *BridgeResult   `json:"result,omitempty"`
}

type BridgeCommand struct {
	Type    string              `json:"type"`
	Request string              `json:"request"`
	Device  *Device             `json:"device,omitempty"`
	Devices []Device            `json:"devices,omitempty"`
	Event   *FeishuNotification `json:"event,omitempty"`
}

type BridgeResult struct {
	Error string `json:"error,omitempty"`
}

func pingBridge(ctx context.Context, socket *websocket.Conn, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			probe, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := socket.Ping(probe)
			cancel()
			if err != nil {
				_ = socket.CloseNow()
				return
			}
		}
	}
}
