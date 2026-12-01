package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	wireStageLimit = 50 << 20
	wireLineLimit  = 1 << 20
	wirePageBytes  = 4 << 20
	wirePageLines  = 500
	wireKeep       = 7 * 24 * time.Hour
)

type chatWireLog struct {
	enabled atomic.Bool
	mu      sync.Mutex
	capped  map[string]struct{}
}

type wireInput struct{ direction, text string }

type wireLine struct {
	At   int64  `json:"at"`
	Dir  string `json:"dir"`
	Text string `json:"text"`
	Cut  int    `json:"cut,omitempty"`
}

type wireEntry struct {
	Pos int64 `json:"pos"`
	wireLine
}

type wireUsage struct {
	Files int   `json:"files"`
	Bytes int64 `json:"bytes"`
}

func (s *Server) wireRoot() string { return filepath.Join(s.dataHome, "sessions") }

func (s *Server) recordWire(conversation, stage string, inputs ...wireInput) {
	if len(inputs) == 0 || !s.wire.enabled.Load() {
		return
	}
	s.wire.mu.Lock()
	defer s.wire.mu.Unlock()
	if !s.wire.enabled.Load() {
		return
	}
	entries, err := s.appendWire(conversation, stage, inputs)
	if err != nil {
		log.Printf("Record agent wire stage %s: %v", stage, err)
		return
	}
	if len(entries) > 0 {
		s.notifyWire(conversation, stage, entries)
	}
}

func (s *Server) appendWire(conversation, stage string, inputs []wireInput) ([]wireEntry, error) {
	if !wireComponent(conversation) || !wireComponent(stage) {
		return nil, errors.New("invalid wire log path")
	}
	dir := path.Join(conversation, "wire")
	name := path.Join(dir, stage+".jsonl")
	if _, capped := s.wire.capped[name]; capped {
		return nil, nil
	}
	if err := os.MkdirAll(s.wireRoot(), 0700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(s.wireRoot())
	if err != nil {
		return nil, err
	}
	defer root.Close()
	// Refuse to write through a legacy junction or symlink in the diagnostic path.
	for _, part := range []string{conversation, dir} {
		info, err := root.Lstat(part)
		if errors.Is(err, fs.ErrNotExist) {
			if err := root.Mkdir(part, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
				return nil, err
			}
			info, err = root.Lstat(part)
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, errors.New("wire log parent is not a directory")
		}
	}
	if info, err := root.Lstat(name); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("wire log is not a regular file")
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	file, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	if size >= wireStageLimit {
		s.capWireFile(name)
		return nil, nil
	}
	var block bytes.Buffer
	if size > 0 {
		var last [1]byte
		if _, err := file.ReadAt(last[:], size-1); err != nil {
			return nil, err
		}
		if last[0] != '\n' {
			block.WriteByte('\n')
			size++
		}
	}
	encoded := json.NewEncoder(&block)
	encoded.SetEscapeHTML(false)
	at := time.Now().UnixMilli()
	entries := make([]wireEntry, 0, len(inputs))
	capped := false
	for _, input := range inputs {
		text, cut := clipWireLine(input.text)
		line := wireLine{At: at, Dir: input.direction, Text: text, Cut: cut}
		start := block.Len()
		if err := encoded.Encode(line); err != nil {
			return nil, err
		}
		if size+int64(block.Len()-start) > wireStageLimit {
			block.Truncate(start)
			line = wireLine{At: at, Dir: "note", Text: "这一段的原始数据已经到了 50 MB 的上限，之后的不再记录"}
			if err := encoded.Encode(line); err != nil {
				return nil, err
			}
			capped = true
		}
		entries = append(entries, wireEntry{Pos: size, wireLine: line})
		size += int64(block.Len() - start)
		if capped {
			break
		}
	}
	if _, err := file.Write(block.Bytes()); err != nil {
		return nil, err
	}
	if capped {
		s.capWireFile(name)
	}
	return entries, nil
}

func wireComponent(name string) bool {
	return name != "." && fs.ValidPath(name) && !strings.ContainsAny(name, `/\:`)
}

func clipWireLine(text string) (string, int) {
	if len(text) <= wireLineLimit {
		return text, 0
	}
	end, units := len(text), 0
	for index, character := range text {
		units++
		if character > 0xffff {
			units++
		}
		if units > wireLineLimit && end == len(text) {
			end = index
		}
	}
	if end == len(text) {
		return text, 0
	}
	return text[:end], units
}

func (s *Server) capWireFile(name string) {
	if s.wire.capped == nil {
		s.wire.capped = make(map[string]struct{})
	}
	s.wire.capped[name] = struct{}{}
}

func (s *Server) maintainWireLogs() {
	defer close(s.wireDone)
	ticker := time.NewTicker(6 * time.Hour)
	defer ticker.Stop()
	for {
		if _, err := s.manageWireFiles(false, time.Now().Add(-wireKeep)); err != nil {
			log.Printf("Prune agent wire logs: %v", err)
		}
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) manageWireFiles(clearAll bool, cutoff time.Time) (wireUsage, error) {
	s.wire.mu.Lock()
	defer s.wire.mu.Unlock()
	var usage wireUsage
	root, err := os.OpenRoot(s.wireRoot())
	if errors.Is(err, fs.ErrNotExist) {
		if clearAll {
			clear(s.wire.capped)
		}
		return usage, nil
	}
	if err != nil {
		return usage, err
	}
	defer root.Close()
	conversations, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return usage, err
	}
	for _, conversation := range conversations {
		if !conversation.IsDir() {
			continue
		}
		dir := path.Join(conversation.Name(), "wire")
		info, err := root.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) || err == nil && !info.IsDir() {
			continue
		}
		if err != nil {
			return usage, err
		}
		if clearAll {
			if err := root.RemoveAll(dir); err != nil {
				return usage, err
			}
			s.forgetWireCaps(dir)
			continue
		}
		files, err := wireFiles(root, dir)
		if err != nil {
			return usage, err
		}
		for _, file := range files {
			if !cutoff.IsZero() && file.ModTime().Before(cutoff) {
				name := path.Join(dir, file.Name())
				if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return usage, err
				}
				delete(s.wire.capped, name)
				continue
			}
			usage.Files++
			usage.Bytes += file.Size()
		}
	}
	if clearAll {
		clear(s.wire.capped)
	}
	return usage, nil
}

func (s *Server) forgetWireCaps(dir string) {
	for name := range s.wire.capped {
		if strings.HasPrefix(name, dir+"/") {
			delete(s.wire.capped, name)
		}
	}
}

func wireFiles(root *os.Root, dir string) ([]fs.FileInfo, error) {
	entries, err := fs.ReadDir(root.FS(), dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var files []fs.FileInfo
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		files = append(files, info)
	}
	return files, nil
}

func readWirePage(file *os.File, limit int64) ([]wireEntry, *int64, error) {
	entries := []wireEntry{}
	data := wireTail{file: file}
	end, consumed := limit, int64(0)
	for end > 0 && len(entries) < wirePageLines {
		// The newline at end-1, if present, terminates the line being read.
		previous, err := data.newlineBefore(end - 1)
		if err != nil {
			return nil, nil, err
		}
		start := previous + 1
		length := end - start
		if len(entries) > 0 && consumed+length > wirePageBytes {
			break
		}
		if length <= wireStageLimit+4096 {
			line := io.NewSectionReader(file, start, length)
			if entry, ok := decodeWireEntry(line, start); ok {
				entries = append(entries, entry)
			}
		}
		end = start
		consumed += length
	}
	slices.Reverse(entries)
	if end == 0 {
		return entries, nil, nil
	}
	return entries, &end, nil
}

type wireTail struct {
	file       io.ReaderAt
	begin, end int64
	buffer     [64 << 10]byte
}

func (t *wireTail) newlineBefore(end int64) (int64, error) {
	for end > 0 {
		if end <= t.begin || end > t.end {
			t.begin, t.end = max(0, end-int64(len(t.buffer))), end
			if _, err := t.file.ReadAt(t.buffer[:t.end-t.begin], t.begin); err != nil {
				return 0, err
			}
		}
		if index := bytes.LastIndexByte(t.buffer[:end-t.begin], '\n'); index >= 0 {
			return t.begin + int64(index), nil
		}
		end = t.begin
	}
	return -1, nil
}

func decodeWireEntry(line io.Reader, pos int64) (wireEntry, bool) {
	var record struct {
		At   *int64  `json:"at"`
		Dir  string  `json:"dir"`
		Text *string `json:"text"`
		Cut  *int    `json:"cut"`
	}
	decoder := json.NewDecoder(line)
	if decoder.Decode(&record) != nil || record.At == nil || record.Text == nil {
		return wireEntry{}, false
	}
	if err := decoder.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		return wireEntry{}, false
	}
	switch record.Dir {
	case "spawn", "stdin", "stdout", "stderr", "exit", "note":
	default:
		return wireEntry{}, false
	}
	entry := wireEntry{Pos: pos, wireLine: wireLine{At: *record.At, Dir: record.Dir, Text: *record.Text}}
	if record.Cut != nil {
		entry.Cut = *record.Cut
	}
	return entry, true
}
