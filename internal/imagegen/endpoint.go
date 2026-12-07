package imagegen

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"helico/internal/privatejson"
)

const (
	HomeEnv    = "HELICO_IMAGE_HOME"
	SessionEnv = "HELICO_IMAGE_SESSION"
	BinaryEnv  = "HELICO_IMAGE_BINARY"
)

type Endpoint struct {
	Port  int    `json:"port"`
	Token string `json:"token"`
}

type Status struct {
	State string `json:"state"`
	Model string `json:"model,omitempty"`
}

const endpointFile = "image-endpoint.json"

func ReadEndpoint(home string) (Endpoint, error) {
	var endpoint Endpoint
	raw, err := os.ReadFile(filepath.Join(home, endpointFile))
	if err != nil {
		return endpoint, err
	}
	if err := json.Unmarshal(raw, &endpoint); err != nil {
		return endpoint, err
	}
	if _, err := hex.DecodeString(endpoint.Token); err != nil || len(endpoint.Token) != 64 || endpoint.Port < 1 || endpoint.Port > 65535 {
		return Endpoint{}, errors.New("invalid image CLI endpoint")
	}
	return endpoint, nil
}

func PublishEndpoint(home string, port int) (Endpoint, error) {
	endpoint, err := ReadEndpoint(home)
	if err != nil {
		var token [32]byte
		rand.Read(token[:])
		endpoint.Token = hex.EncodeToString(token[:])
	}
	endpoint.Port = port
	return endpoint, privatejson.Write(filepath.Join(home, endpointFile), endpoint)
}

func (e Endpoint) Address(operation string) string {
	return fmt.Sprintf("http://127.0.0.1:%d%s%s", e.Port, Route, operation)
}

func (e Endpoint) Session(conversation, stage string) string {
	scope := conversation + "." + stage
	key := hmac.New(sha256.New, []byte(e.Token))
	key.Write([]byte(scope))
	return scope + "." + hex.EncodeToString(key.Sum(nil))
}

func (e Endpoint) Authorize(r *http.Request) (conversation, stage string, allowed bool) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || e.Token == "" {
		return "", "", false
	}
	if hmac.Equal([]byte(token), []byte(e.Token)) {
		return "", "", true
	}
	conversation, tail, ok := strings.Cut(token, ".")
	stage, _, signed := strings.Cut(tail, ".")
	return conversation, stage, ok && signed && len(conversation) == 36 && len(stage) == 36 &&
		hmac.Equal([]byte(token), []byte(e.Session(conversation, stage)))
}
