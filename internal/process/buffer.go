// Package process provides helpers for running and capturing local child processes.
package process

import "bytes"

// LimitedBuffer retains the first Limit bytes while allowing the child to finish writing.
type LimitedBuffer struct {
	buffer   bytes.Buffer
	Limit    int
	Overflow bool
}

// Write records as much of p as fits and reports the entire input as consumed.
func (out *LimitedBuffer) Write(p []byte) (int, error) {
	remaining := max(0, out.Limit-out.buffer.Len())
	if len(p) > remaining {
		out.Overflow = true
		_, _ = out.buffer.Write(p[:remaining])
		return len(p), nil
	}
	return out.buffer.Write(p)
}

// Bytes returns the captured output.
func (out *LimitedBuffer) Bytes() []byte {
	return out.buffer.Bytes()
}

// String returns the captured output as text.
func (out *LimitedBuffer) String() string {
	return out.buffer.String()
}
