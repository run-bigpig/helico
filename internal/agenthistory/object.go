// Package agenthistory reads and decodes persisted Agent history.
package agenthistory

import (
	"encoding/json"
	"strconv"
	"time"
)

// Object holds the fields of a JSON record or a SQLite row before decoding.
type Object map[string]json.RawMessage

// Text returns a string field, or an empty string if it cannot be decoded.
func (object Object) Text(key string) string {
	var text string
	_ = json.Unmarshal(object[key], &text)
	return text
}

// Fields decodes a nested object.
func (object Object) Fields(key string) Object {
	var fields Object
	_ = json.Unmarshal(object[key], &fields)
	return fields
}

// List decodes an array of objects.
func (object Object) List(key string) []Object {
	var list []Object
	_ = json.Unmarshal(object[key], &list)
	return list
}

// FirstText returns the first nonempty value.
func FirstText(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// EmbeddedJSON unwraps a JSON value stored as a string, if present.
func EmbeddedJSON(raw json.RawMessage) json.RawMessage {
	var value string
	if json.Unmarshal(raw, &value) == nil && json.Valid([]byte(value)) {
		return json.RawMessage(value)
	}
	return raw
}

// ParseTime accepts a Unix millisecond timestamp or an RFC 3339 string.
func ParseTime(raw json.RawMessage, fallback int64) int64 {
	if raw == nil || string(raw) == "null" {
		return fallback
	}
	if stamp, err := strconv.ParseFloat(string(raw), 64); err == nil {
		return int64(stamp)
	}
	var date string
	if json.Unmarshal(raw, &date) == nil {
		if stamp, err := time.Parse(time.RFC3339Nano, date); err == nil {
			return stamp.UnixMilli()
		}
	}
	return fallback
}

// ParseObject decodes a JSON object from text, returning nil on invalid input.
func ParseObject(raw string) Object {
	var object Object
	_ = json.Unmarshal([]byte(raw), &object)
	return object
}
