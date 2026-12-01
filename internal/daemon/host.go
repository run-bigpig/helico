package daemon

import (
	"errors"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	ProtocolVersion = 3
	processOwnerEnv = "HELICO_OWNER"
	ptyScrollback   = 512 * 1024
	pipeScrollback  = 8 * 1024 * 1024
	pipeStderr      = 64 * 1024
)

type SessionInfo struct {
	SessionID  string `json:"sessionId"`
	Exited     bool   `json:"exited"`
	ExitCode   *int   `json:"exitCode"`
	IO         string `json:"io"`
	Agent      string `json:"agent,omitempty"`
	Owner      string `json:"owner,omitempty"`
	UpgradeID  string `json:"upgradeId,omitempty"`
	StopReason string `json:"stopReason,omitempty"`
}

type Snapshot struct {
	SessionInfo
	Buffer      string         `json:"buffer"`
	BufferStart int64          `json:"bufferStart"`
	EndOffset   int64          `json:"endOffset"`
	Stderr      *string        `json:"stderr,omitempty"`
	Sizes       []TerminalSize `json:"sizes,omitempty"`
}

// TerminalSize identifies the PTY geometry in effect from a UTF-16 output offset.
type TerminalSize struct {
	Offset int64 `json:"offset"`
	Cols   int   `json:"cols"`
	Rows   int   `json:"rows"`
}

func (s Snapshot) ReplayFrom(offset *int64) Snapshot {
	if offset != nil {
		start := max(s.BufferStart, min(*offset, s.EndOffset))
		buffer, dropped := trimUTF16(s.Buffer, start-s.BufferStart)
		s.Buffer, s.BufferStart = buffer, s.BufferStart+dropped
		s.Sizes = replaySizesFrom(s.Sizes, s.BufferStart)
	}
	return s
}

func replaySizesFrom(sizes []TerminalSize, offset int64) []TerminalSize {
	if len(sizes) == 0 {
		return nil
	}
	next := sort.Search(len(sizes), func(i int) bool { return sizes[i].Offset > offset })
	sizes = slices.Clone(sizes[max(0, next-1):])
	sizes[0].Offset = offset
	return sizes
}

type Event struct {
	Event     string `json:"event"`
	SessionID string `json:"sessionId"`
	Data      string `json:"data,omitempty"`
	Offset    *int64 `json:"offset,omitempty"`
	ExitCode  *int   `json:"exitCode,omitempty"`
}

type session struct {
	info         SessionInfo
	output       outputBuffer
	stderr       outputBuffer
	process      hostedProcess
	writeMu      sync.Mutex
	resizeMu     sync.Mutex
	sizes        []TerminalSize
	upgradeTimer *time.Timer
}

type sessionHost struct {
	mu       sync.Mutex
	sessions map[string]*session
	order    []string
	emit     func(Event)
	retiring bool
	wg       sync.WaitGroup
}

var errSessionNotFound = errors.New("session-not-found")

func (h *sessionHost) spawn(launch Launch, terminal, clean bool) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.retiring {
		return "", errors.New("daemon-retiring")
	}
	if launch.UpgradeID != "" {
		for _, live := range h.sessions {
			if launch.UpgradeID == live.info.UpgradeID && launch.Agent == live.info.Agent {
				return live.info.SessionID, nil
			}
		}
	}
	for _, live := range h.sessions {
		info := live.info
		if info.Exited {
			continue
		}
		if info.UpgradeID != "" && (launch.UpgradeID != "" || info.Agent == launch.Agent || !terminal && !clean && launch.Agent == "") {
			return "", errors.New("agent-cli-maintenance-running")
		}
		if launch.UpgradeID != "" && (info.Agent == launch.Agent || info.IO == "pipe" && info.Agent == "") {
			return "", errors.New("agent-cli-active")
		}
	}

	id := uuid.NewString()
	entry := &session{info: SessionInfo{SessionID: id, IO: "pipe", Agent: launch.Agent}, output: outputBuffer{limit: pipeScrollback}}
	entry.info.UpgradeID = launch.UpgradeID
	if terminal {
		entry.info.IO = "pty"
		entry.output.limit = ptyScrollback
		entry.sizes = []TerminalSize{{Cols: launch.Cols, Rows: launch.Rows}}
	} else {
		entry.info.Owner = launch.Env[processOwnerEnv]
		entry.stderr.limit = pipeStderr
	}
	stdout := &streamWriter{emit: func(text string) {
		h.mu.Lock()
		defer h.mu.Unlock()
		offset := entry.output.append(text)
		h.emit(Event{Event: "data", SessionID: id, Data: text, Offset: &offset})
	}}
	stderr := &streamWriter{emit: func(text string) {
		h.mu.Lock()
		defer h.mu.Unlock()
		entry.stderr.append(text)
		h.emit(Event{Event: "stderr", SessionID: id, Data: text})
	}}
	process, err := startProcess(launch, terminal, clean, stdout, stderr)
	if err != nil {
		return "", err
	}
	entry.process = process
	h.sessions[id] = entry
	h.order = append(h.order, id)
	if launch.UpgradeID != "" {
		entry.upgradeTimer = time.AfterFunc(5*time.Minute, func() { _ = h.stopSession(id, false, "timed-out") })
	}
	h.wg.Go(func() {
		code := process.wait()
		h.mu.Lock()
		defer h.mu.Unlock()
		entry.info.Exited, entry.info.ExitCode = true, &code
		if entry.upgradeTimer != nil {
			entry.upgradeTimer.Stop()
		}
		h.emit(Event{Event: "exit", SessionID: id, ExitCode: &code})
	})
	return id, nil
}

func (h *sessionHost) stopSession(id string, force bool, reason string) error {
	h.mu.Lock()
	entry := h.sessions[id]
	if entry == nil || entry.info.Exited {
		h.mu.Unlock()
		if entry == nil {
			return errSessionNotFound
		}
		return nil
	}
	if entry.info.UpgradeID != "" && !force {
		if entry.info.StopReason != "" {
			h.mu.Unlock()
			return nil
		}
		entry.info.StopReason = reason
		entry.upgradeTimer.Stop()
		entry.upgradeTimer = time.AfterFunc(2*time.Second, func() { _ = h.stopSession(id, true, reason) })
	}
	h.mu.Unlock()
	return entry.process.stop(force)
}

func (h *sessionHost) attach(id string) (Snapshot, error) {
	h.mu.Lock()
	entry := h.sessions[id]
	h.mu.Unlock()
	if entry == nil {
		return Snapshot{}, errSessionNotFound
	}
	entry.resizeMu.Lock()
	defer entry.resizeMu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sessions[id] != entry {
		return Snapshot{}, errSessionNotFound
	}
	buffer, start, end := entry.output.snapshot()
	snapshot := Snapshot{SessionInfo: entry.info, Buffer: buffer, BufferStart: start, EndOffset: end,
		Sizes: replaySizesFrom(entry.sizes, start)}
	if entry.info.IO == "pipe" {
		stderr, _, _ := entry.stderr.snapshot()
		snapshot.Stderr = &stderr
	}
	return snapshot, nil
}

func (h *sessionHost) resize(id string, cols, rows int) error {
	h.mu.Lock()
	entry := h.sessions[id]
	h.mu.Unlock()
	if entry == nil {
		return errSessionNotFound
	}
	entry.resizeMu.Lock()
	defer entry.resizeMu.Unlock()
	h.mu.Lock()
	if entry.info.Exited || len(entry.sizes) == 0 {
		h.mu.Unlock()
		return nil
	}
	last := entry.sizes[len(entry.sizes)-1]
	offset := entry.output.end
	h.mu.Unlock()
	if last.Cols == cols && last.Rows == rows {
		return nil
	}
	// A resize can cause the shell to redraw immediately. Capture the offset
	// before the call and leave the output reader free to drain the PTY.
	if err := entry.process.resize(cols, rows); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	size := TerminalSize{Offset: offset, Cols: cols, Rows: rows}
	if last.Offset == offset {
		entry.sizes[len(entry.sizes)-1] = size
	} else {
		entry.sizes = append(entry.sizes, size)
	}
	// Keep room for the output itself in an attach response even under a client
	// that resizes repeatedly while the PTY is producing data.
	const maxReplaySizes = 2048
	sizes := entry.sizes[max(0, len(entry.sizes)-maxReplaySizes):]
	entry.sizes = replaySizesFrom(sizes, entry.output.end-entry.output.size)
	return nil
}

func (h *sessionHost) list() []SessionInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	found := make([]SessionInfo, 0, len(h.sessions))
	for _, id := range h.order {
		found = append(found, h.sessions[id].info)
	}
	return found
}

func (h *sessionHost) release(id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	entry := h.sessions[id]
	if entry == nil {
		return errSessionNotFound
	}
	if !entry.info.Exited {
		return errors.New("session-running")
	}
	delete(h.sessions, id)
	for i, value := range h.order {
		if value == id {
			h.order = append(h.order[:i], h.order[i+1:]...)
			break
		}
	}
	return nil
}

func (h *sessionHost) control(id string, run func(hostedProcess) error) error {
	h.mu.Lock()
	entry := h.sessions[id]
	live := entry != nil && !entry.info.Exited
	h.mu.Unlock()
	if entry == nil {
		return errSessionNotFound
	}
	if !live {
		return nil
	}
	return run(entry.process)
}

func (h *sessionHost) write(id, data string) error {
	h.mu.Lock()
	entry := h.sessions[id]
	h.mu.Unlock()
	if entry == nil {
		return errSessionNotFound
	}
	entry.writeMu.Lock()
	defer entry.writeMu.Unlock()
	return h.control(id, func(process hostedProcess) error {
		_, err := process.input.Write([]byte(data))
		return err
	})
}

type blocker struct {
	SessionID string `json:"sessionId"`
	Agent     string `json:"agent,omitempty"`
}

type retirement struct {
	Retired  bool      `json:"retired"`
	Live     int       `json:"live"`
	Blockers []blocker `json:"blockers"`
}

func (h *sessionHost) retire() retirement {
	h.mu.Lock()
	defer h.mu.Unlock()
	blockers := []blocker{}
	for _, id := range h.order {
		entry := h.sessions[id]
		if !entry.info.Exited {
			blockers = append(blockers, blocker{id, entry.info.Agent})
		}
	}
	h.retiring = len(blockers) == 0
	return retirement{Retired: h.retiring, Live: len(blockers), Blockers: blockers}
}

func (h *sessionHost) shutdown() {
	h.mu.Lock()
	h.retiring = true
	for _, entry := range h.sessions {
		if !entry.info.Exited {
			_ = entry.process.stop(true)
		}
	}
	h.mu.Unlock()
	h.wg.Wait()
}
