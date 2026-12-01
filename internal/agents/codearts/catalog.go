package codearts

import (
	"bytes"
	"encoding/json"
	"fmt"
)

type ProviderList struct {
	Default   Fields[string]
	Providers []struct {
		ID     string
		Models Fields[Model]
	}
}

type Model struct {
	ID, Name string
	Label    string `json:"model_name"`
	Limit    struct{ Context int }
	Options  struct{ CreditRatioDisplay string }
	Variants Fields[json.RawMessage]
}

func (model Model) DisplayName() string {
	if model.Label != "" {
		return model.Label
	}
	if model.Name != "" {
		return model.Name
	}
	return model.ID
}

type Configuration struct {
	Model        string
	DefaultAgent string `json:"default_agent"`
}

// CodeArts uses object insertion order in the model and reasoning pickers.
type Fields[V any] []struct {
	Name  string
	Value V
}

func (fields *Fields[V]) UnmarshalJSON(data []byte) error {
	if bytes.Equal(data, []byte("null")) {
		*fields = nil
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return fmt.Errorf("expected a CodeArts catalog object")
	}
	*fields = nil
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		var value V
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		*fields = append(*fields, struct {
			Name  string
			Value V
		}{Name: token.(string), Value: value})
	}
	_, err := decoder.Token()
	return err
}
