package protocol

import (
	"encoding/json"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/Masterminds/semver/v3"
)

const (
	Version        = 19
	MaxCoreFrame   = 4 * 1024 * 1024
	MCPNodeVersion = "24.19.0"
)

// AppVersion may be set by a release build using -ldflags -X.
var AppVersion = "1.0.1-beta.1"

// ParseAppVersion compares the stable release suffix as a final SemVer release.
func ParseAppVersion(value string) (*semver.Version, error) {
	version, err := semver.StrictNewVersion(strings.TrimPrefix(value, "v"))
	if err != nil || version.Prerelease() != "stable" {
		return version, err
	}
	stable, err := version.SetPrerelease("")
	return &stable, err
}

type CoreEndpoint struct {
	Port            int    `json:"port"`
	Token           string `json:"token"`
	PID             int    `json:"pid"`
	ProtocolVersion int    `json:"protocolVersion"`
	Version         string `json:"version,omitempty"`
	Product         string `json:"product,omitempty"`
}

func (e CoreEndpoint) URL() string {
	query := url.Values{"token": {e.Token}}
	address := url.URL{Scheme: "ws", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(e.Port)), RawQuery: query.Encode()}
	return address.String()
}

type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.Number     `json:"id"`
	Method  *string         `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type Notification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type RPCError struct {
	Code    int        `json:"code"`
	Message string     `json:"message"`
	Data    *ErrorData `json:"data,omitempty"`
}

type ErrorData struct {
	Reason string `json:"reason"`
}

func (e *RPCError) Error() string { return e.Message }

func Reject(reason, message string) *RPCError {
	return &RPCError{Code: -32000, Message: message, Data: &ErrorData{Reason: reason}}
}
