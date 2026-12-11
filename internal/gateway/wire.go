package gateway

import (
	"encoding/json"
	"time"
)

type Config struct {
	PrivateKey   string `json:"privateKey"`
	CoreURL      string `json:"coreUrl"`
	ComputerName string `json:"computerName"`
}

type Device struct {
	ID               string `json:"id"`
	PublicKey        string `json:"publicKey"`
	Access           string `json:"access"`
	FeishuAccountKey string `json:"feishuAccountKey,omitempty"`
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

type RemoteConfig struct {
	URL             string `json:"url"`
	ID              string `json:"id"`
	Secret          string `json:"secret"`
	EnrollmentToken string `json:"enrollmentToken,omitempty"`
}

type FeishuBinding struct {
	DeviceID   string `json:"deviceId"`
	PublicKey  string `json:"publicKey"`
	AccountKey string `json:"accountKey"`
	Access     string `json:"access"`
}

type FeishuNotification struct {
	ID             string    `json:"id"`
	Kind           string    `json:"kind"`
	ConversationID string    `json:"conversationId,omitempty"`
	RequestID      string    `json:"requestId,omitempty"`
	TaskID         string    `json:"taskId,omitempty"`
	OccurredAt     time.Time `json:"occurredAt"`
}

type Command struct {
	Type               string              `json:"type"`
	Config             *Config             `json:"config,omitempty"`
	Devices            []Device            `json:"devices,omitempty"`
	Pairing            *Pairing            `json:"pairing"`
	PairingID          string              `json:"pairingId,omitempty"`
	Answer             *PairingAnswer      `json:"answer,omitempty"`
	DeviceID           string              `json:"deviceId,omitempty"`
	PublicKey          string              `json:"publicKey,omitempty"`
	Remote             *RemoteConfig       `json:"feishu,omitempty"`
	FeishuNotification *FeishuNotification `json:"feishuNotification,omitempty"`
}

type Event struct {
	Type           string          `json:"type"`
	Reason         string          `json:"reason,omitempty"`
	Message        string          `json:"message,omitempty"`
	PairingID      string          `json:"pairingId,omitempty"`
	PublicKey      string          `json:"publicKey,omitempty"`
	Hello          *Hello          `json:"hello,omitempty"`
	Code           string          `json:"code,omitempty"`
	State          string          `json:"state,omitempty"`
	FeishuBindings []FeishuBinding `json:"feishuBindings"`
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
	AttemptsLeft  int             `json:"attemptsLeft,omitempty"`
	DeviceID      string          `json:"deviceId,omitempty"`
	Access        string          `json:"access,omitempty"`
	Computer      string          `json:"computer,omitempty"`
	ServerVersion string          `json:"serverVersion,omitempty"`
	Features      *[]string       `json:"features,omitempty"`
	Home          json.RawMessage `json:"home,omitempty"`
	Bridges       *[]string       `json:"bridges,omitempty"`
}
