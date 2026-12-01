package backend

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"helico/internal/privatejson"
	"helico/internal/protocol"
)

const (
	HomeEnv      = "HELICO_HOME"
	EndpointFile = "core.json"
	DatabaseFile = "helico.db"
)

func Home() (string, error) {
	if path := os.Getenv(HomeEnv); path != "" {
		return filepath.Abs(path)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".helico"), nil
}

func ReadEndpoint(home string) (protocol.CoreEndpoint, error) {
	var endpoint protocol.CoreEndpoint
	body, err := os.ReadFile(filepath.Join(home, EndpointFile))
	if err != nil {
		return endpoint, err
	}
	if err := json.Unmarshal(body, &endpoint); err != nil {
		return endpoint, err
	}
	if endpoint.Port < 1 || endpoint.Port > 65535 || endpoint.PID < 1 || endpoint.Token == "" {
		return endpoint, errors.New("invalid core endpoint")
	}
	return endpoint, nil
}

func PublishEndpoint(home string, port int) (protocol.CoreEndpoint, error) {
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		return protocol.CoreEndpoint{}, err
	}
	endpoint := protocol.CoreEndpoint{
		Port: port, Token: hex.EncodeToString(token[:]), PID: os.Getpid(),
		ProtocolVersion: protocol.Version, Version: protocol.AppVersion, Product: "helico",
	}
	if err := writeEndpoint(home, endpoint); err != nil {
		return protocol.CoreEndpoint{}, err
	}
	return endpoint, nil
}

func writeEndpoint(home string, endpoint protocol.CoreEndpoint) error {
	err := privatejson.Write(filepath.Join(home, EndpointFile), endpoint)
	if err != nil {
		return fmt.Errorf("publish core endpoint: %w", err)
	}
	return nil
}
