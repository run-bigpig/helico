package cli

import (
	"io"
	"os"
)

// AuthStatus describes credentials visible to the Agent's default launch.
// A nil SignedIn leaves native account status unconfirmed.
type AuthStatus struct {
	SignedIn *bool
	Mode     AuthMode
}

type AuthMode string

const (
	APIKey                     AuthMode = "api-key"
	AccessKey                  AuthMode = "access-key"
	ExternalProvider           AuthMode = "external-provider"
	ExternalProviderIncomplete AuthMode = "external-provider-incomplete"
)

// ReadAuthFile reads a small regular configuration or credential file.
func ReadAuthFile(path string) []byte {
	const limit = 1 << 20
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(data) > limit {
		return nil
	}
	return data
}
