//go:build !windows

package backend

import "helico/internal/protocol"

func installedCoreBundleMatch() func(protocol.CoreEndpoint) bool { return nil }
