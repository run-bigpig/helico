package core

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/google/uuid"

	"helico/internal/gateway"
	"helico/internal/privatejson"
)

type mobileRelayStatus struct {
	Server      string   `json:"server"`
	Port        int      `json:"port"`
	Address     string   `json:"address"`
	State       string   `json:"state"`
	Error       *string  `json:"error"`
	HandshakeAt *int64   `json:"handshakeAt"`
	Bandwidth   *float64 `json:"bandwidth"`
}

func validMobileRelay(config gateway.RelayConfig) bool {
	return mobileHostValid(config.Server) && config.Port > 0 && config.Port <= 65535 &&
		(config.Bandwidth == nil || *config.Bandwidth > 0 && *config.Bandwidth <= 100_000)
}

func (service *mobileService) loadRelay() {
	path := filepath.Join(service.server.dataHome, "mobile", "relay.json")
	var config gateway.RelayConfig
	if data, err := os.ReadFile(path); err == nil && json.Unmarshal(data, &config) == nil && validMobileRelay(config) && config.Keys.Valid() {
		service.relay = &config
	}
}

func (service *mobileService) setRelayLocked(config gateway.RelayConfig) error {
	if service.relay != nil {
		config.Keys = service.relay.Keys
	} else {
		keys, err := gateway.NewRelayKeys()
		if err != nil {
			return err
		}
		config.Keys = keys
	}
	dir := filepath.Join(service.server.dataHome, "mobile")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := privatejson.Write(filepath.Join(dir, "relay.json"), config); err != nil {
		return err
	}
	service.relay = &config
	service.refreshRelayLocked()
	service.sendLocked(gateway.Command{Type: "hosts", Hosts: service.addressesLocked()})
	return nil
}

func (service *mobileService) removeRelayLocked() error {
	dir := filepath.Join(service.server.dataHome, "mobile")
	if err := os.Remove(filepath.Join(dir, "relay.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	service.relay = nil
	service.refreshRelayLocked()
	if service.child == nil {
		_ = os.Remove(filepath.Join(dir, "relay-wireproxy.conf"))
	}
	service.sendLocked(gateway.Command{Type: "hosts", Hosts: service.addressesLocked()})
	return nil
}

func (service *mobileService) refreshRelayLocked() {
	service.relayID = uuid.NewString()
	service.relayState, service.relayError, service.handshakeAt = "off", nil, nil
	service.sendLocked(gateway.Command{Type: "relay", Relay: service.relay, RelayID: service.relayID})
}
