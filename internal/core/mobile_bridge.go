package core

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"helico/internal/gateway"
	"helico/internal/privatejson"
)

type mobileBridgeStatus struct {
	Address string  `json:"address"`
	State   string  `json:"state"`
	Error   *string `json:"error"`
}

func (service *mobileService) bridgePath() string {
	return filepath.Join(service.server.dataHome, "mobile", "bridge.json")
}

func validMobileBridge(address string) bool {
	host := address
	if strings.Contains(address, ":") {
		var port string
		var err error
		host, port, err = net.SplitHostPort(address)
		number, portErr := strconv.Atoi(port)
		if err != nil || portErr != nil || len(port) > 5 || number < 1 || number > 65535 {
			return false
		}
	}
	return !strings.Contains(host, ":") && mobileHostValid(host)
}

func (service *mobileService) loadBridge() {
	var config gateway.BridgeConfig
	if data, err := os.ReadFile(service.bridgePath()); err == nil && json.Unmarshal(data, &config) == nil &&
		validMobileBridge(config.Address) && config.ID != "" && config.Secret != "" {
		service.bridge = &config
	}
}

func (service *mobileService) setBridgeLocked(address string) error {
	if !validMobileBridge(address) {
		return invalid("a bridge requires a host name or IPv4 address with an optional port")
	}
	var config gateway.BridgeConfig
	if current := service.bridge; current != nil {
		if address == current.Address {
			return nil
		}
		config = *current
	} else {
		var id [16]byte
		var secret [32]byte
		_, _ = rand.Read(id[:])
		_, _ = rand.Read(secret[:])
		config.ID = base64.RawURLEncoding.EncodeToString(id[:])
		config.Secret = base64.RawURLEncoding.EncodeToString(secret[:])
	}
	config.Address = address
	path := service.bridgePath()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if err := privatejson.Write(path, config); err != nil {
		return err
	}
	service.bridge = &config
	if service.child != nil {
		service.bridgeState, service.bridgeError = "connecting", nil
		service.sendLocked(gateway.Command{Type: "bridge", Bridge: &config})
	}
	return nil
}

func (service *mobileService) removeBridgeLocked() error {
	if err := os.Remove(service.bridgePath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	service.bridge = nil
	service.bridgeState, service.bridgeError = "off", nil
	service.sendLocked(gateway.Command{Type: "bridge"})
	return nil
}
