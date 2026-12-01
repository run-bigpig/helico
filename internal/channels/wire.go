package channels

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
	"helico/internal/protocol"
)

type Channel struct {
	ID          string            `json:"id"`
	Platform    string            `json:"platform"`
	Revision    string            `json:"revision,omitempty"`
	Credentials map[string]string `json:"credentials"`
}

type Delivery struct {
	OutboxID string  `json:"outboxId"`
	Op       string  `json:"op"`
	Place    string  `json:"place"`
	Thread   *string `json:"thread"`
	Target   *string `json:"target"`
	Text     *string `json:"text"`
	Emoji    *string `json:"emoji"`
}

type ImageRef struct {
	Ref   string `json:"ref"`
	Name  string `json:"name"`
	MIME  string `json:"mime"`
	Bytes int64  `json:"bytes"`
}

type Incoming struct {
	EventKey   string     `json:"eventKey"`
	Kind       string     `json:"kind"`
	Tenant     string     `json:"tenant"`
	Place      string     `json:"place"`
	Thread     *string    `json:"thread"`
	MessageID  string     `json:"messageId"`
	User       string     `json:"user"`
	Ignorable  bool       `json:"ignorable"`
	Text       string     `json:"text"`
	Images     []ImageRef `json:"images"`
	OtherFiles int        `json:"otherFiles"`
}

type ChannelState struct {
	State      string  `json:"state"`
	Error      *string `json:"error"`
	Tenant     *string `json:"tenant,omitempty"`
	TenantName *string `json:"tenantName,omitempty"`
	BotUserID  *string `json:"botUserId,omitempty"`
}

type Image struct {
	RequestID string  `json:"requestId"`
	Ref       string  `json:"ref"`
	Data      []byte  `json:"data"`
	Done      bool    `json:"done"`
	Error     *string `json:"error"`
}

type DeliverResult struct {
	OutboxID     string  `json:"outboxId"`
	OK           bool    `json:"ok"`
	PlatformID   *string `json:"platformId"`
	RetryAfterMS *int64  `json:"retryAfterMs"`
	Error        *string `json:"error"`
}

type Command struct {
	Type      string    `json:"type"`
	ChannelID string    `json:"channelId,omitempty"`
	Channels  []Channel `json:"channels,omitempty"`
	EventKey  string    `json:"eventKey,omitempty"`
	RequestID string    `json:"requestId,omitempty"`
	Images    []string  `json:"images,omitempty"`
	*Delivery
}

type Event struct {
	Type      string `json:"type"`
	ChannelID string `json:"channelId,omitempty"`
	Revision  string `json:"revision,omitempty"`
	*ChannelState
	*Incoming
	*Image
	*DeliverResult
}

// All gateway variants use the baseline's flat IPC messages.
type eventHeader struct {
	Type      string `json:"type"`
	ChannelID string `json:"channelId,omitempty"`
	Revision  string `json:"revision,omitempty"`
}

func (event Event) MarshalJSON() ([]byte, error) {
	header := eventHeader{event.Type, event.ChannelID, event.Revision}
	switch event.Type {
	case "state":
		return json.Marshal(struct {
			eventHeader
			*ChannelState
		}{header, event.ChannelState})
	case "event":
		return json.Marshal(struct {
			eventHeader
			*Incoming
		}{header, event.Incoming})
	case "image":
		return json.Marshal(struct {
			eventHeader
			*Image
		}{header, event.Image})
	case "delivered":
		return json.Marshal(struct {
			eventHeader
			*DeliverResult
		}{header, event.DeliverResult})
	default:
		return json.Marshal(header)
	}
}

func (event *Event) UnmarshalJSON(data []byte) error {
	var header eventHeader
	if err := json.Unmarshal(data, &header); err != nil {
		return err
	}
	*event = Event{Type: header.Type, ChannelID: header.ChannelID, Revision: header.Revision}
	switch header.Type {
	case "state":
		return json.Unmarshal(data, &event.ChannelState)
	case "event":
		return json.Unmarshal(data, &event.Incoming)
	case "image":
		return json.Unmarshal(data, &event.Image)
	case "delivered":
		return json.Unmarshal(data, &event.DeliverResult)
	}
	return nil
}

type Connector interface {
	Accepted(eventKey string)
	Deliver(context.Context, Delivery) DeliverResult
	Fetch(context.Context, string, []string)
	Stop()
}

type Emit func(Event) error
type Factory func(context.Context, Channel, Emit) Connector

func validID(id string) bool { return len(id) == 36 && uuid.Validate(id) == nil }

func validRef(value string) bool { return value != "" && protocol.ClipText(value, 500) == value }

func (input Incoming) Valid() bool {
	if !validRef(input.EventKey) || !validRef(input.Tenant) || !validRef(input.Place) || !validRef(input.MessageID) || !validRef(input.User) ||
		(input.Thread != nil && !validRef(*input.Thread)) || input.Kind != "mention" && input.Kind != "direct" ||
		protocol.ClipText(input.Text, 40_000) != input.Text || input.OtherFiles < 0 || len(input.Images) > 32 {
		return false
	}
	for _, image := range input.Images {
		if !validRef(image.Ref) || protocol.ClipText(image.Name, 300) != image.Name || protocol.ClipText(image.MIME, 100) != image.MIME || image.Bytes < 0 {
			return false
		}
	}
	return true
}

func stringValue(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}
