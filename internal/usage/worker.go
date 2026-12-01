package usage

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"helico/internal/store"
)

// Request selects a source file and supplies its saved checkpoint, if any.
type Request struct {
	Agent    string          `json:"agent"`
	Path     string          `json:"path"`
	Previous json.RawMessage `json:"previous"`
}

// Result contains newly read events, the updated checkpoint, and any worker error.
type Result struct {
	Events     []store.UsageEvent `json:"events,omitempty"`
	Reset      bool               `json:"reset,omitempty"`
	Checkpoint json.RawMessage    `json:"checkpoint,omitempty"`
	Problem    string             `json:"problem,omitempty"`
}

// Serve reads JSON scan requests and writes one JSON result per request.
func Serve(ctx context.Context, input io.Reader, output io.Writer) error {
	decoder, encoder := json.NewDecoder(input), json.NewEncoder(output)
	for ctx.Err() == nil {
		var request Request
		if err := decoder.Decode(&request); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		result, err := Scan(ctx, request)
		if err != nil {
			result.Problem = err.Error()
		}
		if err := encoder.Encode(result); err != nil {
			return err
		}
	}
	return ctx.Err()
}
