package gateway

import (
	"context"
	"encoding/json"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

func TailscaleName(ctx context.Context) string {
	commands := []string{"tailscale"}
	if runtime.GOOS == "darwin" {
		commands = append(commands, "/Applications/Tailscale.app/Contents/MacOS/Tailscale")
	}
	for _, path := range commands {
		probe, cancel := context.WithTimeout(ctx, 2*time.Second)
		cmd := exec.CommandContext(probe, path, "status", "--json")
		configureChild(cmd)
		data, err := cmd.Output()
		cancel()
		if err == nil {
			var status struct{ Self struct{ DNSName string } }
			if json.Unmarshal(data, &status) == nil {
				return strings.TrimSuffix(status.Self.DNSName, ".")
			}
		}
	}
	return ""
}
