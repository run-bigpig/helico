package daemon

import (
	"crypto/sha256"
	"fmt"
	"path/filepath"
)

func shortHomeHash(home string) string {
	digest := sha256.Sum256([]byte(home))
	return fmt.Sprintf("%x", digest[:6])
}

func endpointName() string {
	return fmt.Sprintf("daemon-v%d", ProtocolVersion)
}

func absHome(home string) string {
	absolute, err := filepath.Abs(home)
	if err == nil {
		return absolute
	}
	return home
}
