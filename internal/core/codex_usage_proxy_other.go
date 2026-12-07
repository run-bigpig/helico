//go:build !windows

package core

import "net/http"

var defaultCodexUsageTransport http.RoundTripper
