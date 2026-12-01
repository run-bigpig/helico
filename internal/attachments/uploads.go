package attachments

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"helico/internal/protocol"
)

const (
	maxUploads = 3
	uploadIdle = 2 * time.Minute
)

type upload struct {
	size     int
	data     []byte
	deadline time.Time
	timer    *time.Timer
}

// Uploads belongs to one RPC connection.
type Uploads struct {
	mu     sync.Mutex
	open   map[string]*upload
	closed bool
}

func (u *Uploads) Begin(size int) (string, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return "", missingUpload()
	}
	if len(u.open) >= maxUploads {
		return "", protocol.Reject("attachment-busy", "too many uploads at once")
	}
	id := uuid.NewString()
	state := &upload{size: size, deadline: time.Now().Add(uploadIdle)}
	if u.open == nil {
		u.open = make(map[string]*upload)
	}
	u.open[id] = state
	state.timer = time.AfterFunc(uploadIdle, func() {
		u.mu.Lock()
		defer u.mu.Unlock()
		if u.open[id] == state {
			if remaining := time.Until(state.deadline); remaining > 0 {
				state.timer.Reset(remaining)
			} else {
				delete(u.open, id)
			}
		}
	})
	return id, nil
}

func missingUpload() error {
	return protocol.Reject("attachment-upload-not-found", "no such upload in progress")
}

func (u *Uploads) Append(id string, offset int64, data []byte) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	state := u.open[id]
	if state == nil {
		return missingUpload()
	}
	received := len(state.data)
	if offset != int64(received) {
		return protocol.Reject("attachment-out-of-order", fmt.Sprintf("expected offset %d, got %d", received, offset))
	}
	if len(data) == 0 || len(data) > MaxChunk || received+len(data) > state.size {
		return protocol.Reject("attachment-bad-chunk", "chunk is empty, too large, or past the declared size")
	}
	state.data = append(state.data, data...)
	state.deadline = time.Now().Add(uploadIdle)
	return nil
}

func (u *Uploads) Take(id string) ([]byte, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	state := u.open[id]
	if state == nil {
		return nil, missingUpload()
	}
	delete(u.open, id)
	state.timer.Stop()
	if len(state.data) != state.size {
		return nil, protocol.Reject("attachment-incomplete", fmt.Sprintf("got %d of %d bytes", len(state.data), state.size))
	}
	return state.data, nil
}

func (u *Uploads) Close() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.closed = true
	for _, state := range u.open {
		state.timer.Stop()
	}
	clear(u.open)
}

// PutText stores UTF-8 text for a conversation and returns the file path.
func (s *Store) PutText(ctx context.Context, conversationID string, data []byte) (string, error) {
	if _, err := uuid.Parse(conversationID); err != nil || len(conversationID) != 36 {
		return "", protocol.Reject("conversation-not-found", "not a conversation id: "+conversationID)
	}
	if len(data) > MaxBytes {
		return "", protocol.Reject("attachment-too-large", fmt.Sprintf("pasted text is limited to %d bytes", MaxBytes))
	}
	if !utf8.Valid(data) {
		return "", protocol.Reject("attachment-not-text", "pasted text is not UTF-8")
	}
	if err := os.MkdirAll(s.path, 0700); err != nil {
		return "", err
	}
	lock, err := s.lockFiles(ctx)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	root, err := os.OpenRoot(s.path)
	if err != nil {
		return "", err
	}
	defer root.Close()
	dir := filepath.Join("pasted", conversationID)
	if err := root.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	target := filepath.Join(dir, fmt.Sprintf("pasted-%x.txt", sha256.Sum256(data)))
	if info, err := root.Lstat(target); err == nil && info.Mode().IsRegular() {
		return filepath.Join(s.path, target), nil
	}
	tmp := target + "." + uuid.NewString() + ".tmp"
	file, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	defer root.Remove(tmp)
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if writeErr != nil {
		return "", writeErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	if err := root.Rename(tmp, target); err != nil {
		// A concurrent commit can have published the same bytes.
		if info, statErr := root.Lstat(target); statErr != nil || !info.Mode().IsRegular() {
			return "", err
		}
	}
	return filepath.Join(s.path, target), nil
}
