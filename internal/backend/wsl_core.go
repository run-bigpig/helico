package backend

import (
	"context"
	"fmt"
	"os"

	"helico/internal/protocol"
)

// ActivateWSLCore selects the core next to the deployed WSL helper. The bundle
// may have a new fingerprint even when its application version is unchanged.
func ActivateWSLCore(ctx context.Context, home string) (protocol.CoreEndpoint, error) {
	binary, err := CompanionPath("helico-core")
	if err != nil {
		return protocol.CoreEndpoint{}, err
	}
	wanted, err := os.Stat(binary)
	if err != nil {
		return protocol.CoreEndpoint{}, err
	}
	return activateInstalledCore(ctx, home, func() error {
		return StartCompanion(home, "helico-core")
	}, func(endpoint protocol.CoreEndpoint) bool {
		current, err := os.Stat(fmt.Sprintf("/proc/%d/exe", endpoint.PID))
		return err == nil && os.SameFile(current, wanted)
	})
}
