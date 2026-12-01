package gateway

import "encoding/json"

type Config struct {
	Port         int    `json:"port"`
	PrivateKey   string `json:"privateKey"`
	CoreURL      string `json:"coreUrl"`
	ComputerName string `json:"computerName"`
	DataDir      string `json:"dataDir"`
}

type Device struct {
	ID        string `json:"id"`
	PublicKey string `json:"publicKey"`
	Access    string `json:"access"`
}

type Pairing struct {
	ID        string `json:"id"`
	PSK       string `json:"psk"`
	ExpiresAt int64  `json:"expiresAt"`
}

type PairingAnswer struct {
	DeviceID string `json:"deviceId,omitempty"`
	Access   string `json:"access,omitempty"`
	Rejected string `json:"rejected,omitempty"`
}

type BridgeConfig struct {
	Address string `json:"address"`
	ID      string `json:"id"`
	Secret  string `json:"secret"`
}

type Command struct {
	Type      string         `json:"type"`
	Config    *Config        `json:"config,omitempty"`
	Devices   []Device       `json:"devices,omitempty"`
	Pairing   *Pairing       `json:"pairing"`
	PairingID string         `json:"pairingId,omitempty"`
	Answer    *PairingAnswer `json:"answer,omitempty"`
	DeviceID  string         `json:"deviceId,omitempty"`
	Hosts     []string       `json:"hosts,omitempty"`
	Bridge    *BridgeConfig  `json:"bridge,omitempty"`
	Relay     *RelayConfig   `json:"relay,omitempty"`
	RelayID   string         `json:"relayId,omitempty"`
}

type Event struct {
	Type        string `json:"type"`
	Port        int    `json:"port,omitempty"`
	Reason      string `json:"reason,omitempty"`
	Message     string `json:"message,omitempty"`
	PairingID   string `json:"pairingId,omitempty"`
	PublicKey   string `json:"publicKey,omitempty"`
	Hello       *Hello `json:"hello,omitempty"`
	Code        string `json:"code,omitempty"`
	Address     string `json:"address,omitempty"`
	State       string `json:"state,omitempty"`
	RelayID     string `json:"relayId,omitempty"`
	HandshakeAt *int64 `json:"handshakeAt,omitempty"`
}

type rpcFrame struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

type coreHello struct {
	ServerVersion string          `json:"serverVersion"`
	Features      []string        `json:"features"`
	Home          json.RawMessage `json:"home"`
}

type mobileControl struct {
	Type          string          `json:"type"`
	State         string          `json:"state,omitempty"`
	Reason        string          `json:"reason,omitempty"`
	Code          string          `json:"code,omitempty"`
	DeviceID      string          `json:"deviceId,omitempty"`
	Access        string          `json:"access,omitempty"`
	Computer      string          `json:"computer,omitempty"`
	ServerVersion string          `json:"serverVersion,omitempty"`
	Features      *[]string       `json:"features,omitempty"`
	Home          json.RawMessage `json:"home,omitempty"`
	Hosts         *[]string       `json:"hosts,omitempty"`
	Bridges       *[]string       `json:"bridges,omitempty"`
}
