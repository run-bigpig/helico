package attachments

import (
	"container/list"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/gofrs/flock"

	"helico/internal/protocol"
)

const (
	MaxBytes = 10 * 1024 * 1024
	MaxChunk = 512 * 1024
	maxHeld  = 64 * 1024 * 1024
)

var (
	ID   = regexp.MustCompile(`^[0-9a-f]{64}\.(png|jpg|gif|webp)$`)
	mime = map[string]string{"png": "image/png", "jpg": "image/jpeg", "gif": "image/gif", "webp": "image/webp"}
)

type Info struct {
	ID     string `json:"id"`
	MIME   string `json:"mime"`
	Size   int    `json:"size"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

type heldImage struct {
	info Info
	data []byte
}

type Store struct {
	path    string
	sweepMu sync.Mutex
	mu      sync.Mutex
	held    map[string]*list.Element
	order   list.List
	bytes   int
}

func New(home string) *Store {
	return &Store{path: filepath.Join(home, "attachments"), held: make(map[string]*list.Element)}
}

// Put validates and stores an image or holds it in the preview cache.
func (s *Store) Put(ctx context.Context, data []byte, preview bool) (Info, error) {
	if len(data) > MaxBytes {
		return Info{}, protocol.Reject("attachment-too-large", "images are limited to 10 MiB")
	}
	config, format, data, err := inspect(data)
	if err != nil {
		return Info{}, err
	}
	id := fmt.Sprintf("%x.%s", sha256.Sum256(data), format)
	info := Info{ID: id, MIME: mime[format], Size: len(data), Width: config.Width, Height: config.Height}
	if preview {
		if file, err := s.open(id); err == nil {
			file.Close()
			return info, nil
		}
		s.hold(heldImage{info: info, data: data})
		return info, nil
	}
	if err := os.MkdirAll(s.path, 0700); err != nil {
		return Info{}, err
	}
	lock, err := s.lockFiles(ctx)
	if err != nil {
		return Info{}, err
	}
	defer lock.Close()
	target := filepath.Join(s.path, id)
	if file, err := s.open(id); err == nil {
		file.Close()
		now := time.Now()
		_ = os.Chtimes(target, now, now)
		return info, nil
	}
	tmp, err := os.CreateTemp(s.path, ".image-*")
	if err != nil {
		return Info{}, err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return Info{}, err
	}
	if err := os.Rename(tmp.Name(), target); err != nil {
		return Info{}, err
	}
	return info, nil
}

func (s *Store) lockFiles(ctx context.Context) (*flock.Flock, error) {
	lock := flock.New(s.path + ".lock")
	if held, err := lock.TryLockContext(ctx, 20*time.Millisecond); err != nil || !held {
		_ = lock.Close()
		return nil, errors.Join(errors.New("attachment store is busy"), err)
	}
	return lock, nil
}

func (s *Store) hold(image heldImage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing := s.held[image.info.ID]; existing != nil {
		s.order.MoveToBack(existing)
		return
	}
	s.held[image.info.ID] = s.order.PushBack(image)
	s.bytes += len(image.data)
	for s.bytes > maxHeld {
		first := s.order.Front()
		expired := s.order.Remove(first).(heldImage)
		delete(s.held, expired.info.ID)
		s.bytes -= len(expired.data)
	}
}

func (s *Store) heldImage(id string) (heldImage, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if element := s.held[id]; element != nil {
		return element.Value.(heldImage), true
	}
	return heldImage{}, false
}

func missing(id string) error { return protocol.Reject("attachment-not-found", "no image "+id) }

func (s *Store) open(id string) (*os.File, error) {
	if !ID.MatchString(id) {
		return nil, missing(id)
	}
	root, err := os.OpenRoot(s.path)
	if err != nil {
		return nil, missing(id)
	}
	defer root.Close()
	stat, err := root.Lstat(id)
	if err != nil || !stat.Mode().IsRegular() || stat.Size() > MaxBytes {
		return nil, missing(id)
	}
	return root.Open(id)
}

func (s *Store) Stat(id string) (Info, error) {
	file, err := s.open(id)
	if err != nil {
		if image, found := s.heldImage(id); found {
			return image.info, nil
		}
		return Info{}, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, MaxBytes+1))
	if err != nil || len(data) > MaxBytes {
		return Info{}, missing(id)
	}
	config, format, data, err := inspect(data)
	if err != nil {
		return Info{}, missing(id)
	}
	return Info{ID: id, MIME: mime[format], Size: len(data), Width: config.Width, Height: config.Height}, nil
}

func (s *Store) StoredPath(id string) (string, error) {
	file, err := s.open(id)
	if err != nil {
		return "", err
	}
	file.Close()
	return filepath.Join(s.path, id), nil
}

func (s *Store) Read(id string, offset int64, length int) ([]byte, error) {
	if offset < 0 || length < 1 || length > MaxChunk {
		return nil, protocol.Reject("invalid-params", "invalid attachment range")
	}
	file, err := s.open(id)
	if err != nil {
		if image, found := s.heldImage(id); found {
			start := min(offset, int64(len(image.data)))
			end := min(int(start)+length, len(image.data))
			return image.data[start:end], nil
		}
		return nil, err
	}
	defer file.Close()
	data := make([]byte, length)
	read, err := file.ReadAt(data, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return data[:read], nil
}
