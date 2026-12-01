package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"helico/internal/daemon"
	"helico/internal/privatejson"
)

const (
	awakeLeaseMS     = 90000
	awakeRenewPeriod = 30 * time.Second
)

type computerAwakeStatus struct {
	daemon.AwakeStatus
	Mode          string `json:"mode"`
	WorkingAgents int    `json:"workingAgents"`
	ScheduledRuns int    `json:"scheduledRuns"`
}

type awakeConfig struct {
	Version int    `json:"version"`
	Mode    string `json:"mode"`
}

type computerAwake struct {
	mu        sync.Mutex
	status    computerAwakeStatus
	wake      chan struct{}
	done      chan struct{}
	conn      *daemon.Client
	requested bool
}

func validAwakeMode(mode string) bool {
	return mode == "auto" || mode == "on" || mode == "off"
}

func newComputerAwake(dataHome string) *computerAwake {
	mode := "auto"
	if data, err := os.ReadFile(filepath.Join(dataHome, "awake.json")); err == nil {
		var config awakeConfig
		if json.Unmarshal(data, &config) == nil && config.Version == 1 && validAwakeMode(config.Mode) {
			mode = config.Mode
		}
	}
	return &computerAwake{
		status: computerAwakeStatus{Mode: mode, AwakeStatus: daemon.AwakeStatus{Supported: true}},
		wake:   make(chan struct{}, 1),
	}
}

func (s *Server) StartAwake() {
	awake := s.awake
	awake.mu.Lock()
	defer awake.mu.Unlock()
	if awake.done != nil {
		return
	}
	done := make(chan struct{})
	awake.done = done
	go s.runAwake(done)
}

func (s *Server) runAwake(done chan struct{}) {
	defer close(done)
	ticker := time.NewTicker(awakeRenewPeriod)
	defer ticker.Stop()

	s.refreshAwake(true)
	for {
		select {
		case <-s.ctx.Done():
			s.releaseAwake()
			return
		case <-ticker.C:
			s.refreshAwake(true)
		case <-s.awake.wake:
			s.refreshAwake(false)
		}
	}
}

func (s *Server) awakeCall(ctx context.Context, method string, raw json.RawMessage) (computerAwakeStatus, error) {
	if method == "system.awakeStatus" {
		if err := validateEmptyObjectParams(raw); err != nil {
			return computerAwakeStatus{}, err
		}
	} else if _, err := object(raw); err != nil {
		return computerAwakeStatus{}, invalid("expected awake parameters")
	}
	awake := s.awake
	awake.mu.Lock()
	defer awake.mu.Unlock()
	if method == "system.setAwakeMode" {
		if err := s.ctx.Err(); err != nil {
			return computerAwakeStatus{}, err
		}
		var config awakeConfig
		if json.Unmarshal(raw, &config) != nil || !validAwakeMode(config.Mode) {
			return computerAwakeStatus{}, invalid("invalid awake mode")
		}
		config.Version = 1
		if err := privatejson.Write(filepath.Join(s.dataHome, "awake.json"), config); err != nil {
			return computerAwakeStatus{}, err
		}
		awake.status.Mode = config.Mode
		awake.status.WorkingAgents = s.workingAgents()
		awake.status.ScheduledRuns = s.countAwakeSchedules(ctx)
		s.syncAwakeLocked(ctx)
	}
	return awake.status, nil
}

func (s *Server) wakeAwake() {
	if s.awake == nil {
		return
	}
	select {
	case s.awake.wake <- struct{}{}:
	default:
	}
}

func (s *Server) workingAgents() int {
	working := map[string]struct{}{}
	s.chatSessions.Range(func(_, value any) bool {
		stage := value.(*chatSession)
		stage.mu.Lock()
		defer stage.mu.Unlock()
		if !stage.starting && !stage.exited && stage.activity() == "running" {
			working[stage.conversationID] = struct{}{}
		}
		return true
	})
	return len(working)
}

func (s *Server) refreshAwake(renew bool) {
	if s.ctx.Err() != nil {
		return
	}
	awake := s.awake
	awake.mu.Lock()
	defer awake.mu.Unlock()
	if awake.conn != nil {
		select {
		case <-awake.conn.Done():
			renew = true
		default:
		}
	}
	count, scheduled := s.workingAgents(), s.countAwakeSchedules(s.ctx)
	if renew || count != awake.status.WorkingAgents || scheduled != awake.status.ScheduledRuns || !awake.status.Supported {
		awake.status.WorkingAgents, awake.status.ScheduledRuns = count, scheduled
		s.syncAwakeLocked(s.ctx)
	}
}

func (s *Server) countAwakeSchedules(ctx context.Context) int {
	count, err := s.db.OpenScheduleCount(ctx)
	if err != nil {
		return s.awake.status.ScheduledRuns
	}
	return count
}

func (s *Server) syncAwakeLocked(ctx context.Context) {
	awake := s.awake
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := s.sessionDaemon(ctx)
	if err == nil {
		// Restore work already hosted by a new or reconnected daemon before counting.
		_ = s.recoverChats(ctx, conn)
		awake.status.WorkingAgents = s.workingAgents()
		awake.conn = conn
		active := awake.status.Mode == "on" || awake.status.Mode == "auto" && (awake.status.WorkingAgents > 0 || awake.status.ScheduledRuns > 0)
		awake.requested = awake.requested || active
		var backend daemon.AwakeStatus
		err = conn.Call(ctx, "awakeSet", map[string]any{"active": active, "leaseMs": awakeLeaseMS}, &backend)
		if err == nil {
			awake.status.AwakeStatus = backend
			awake.requested = active
		}
	}
	if err != nil {
		awake.status.AwakeStatus = daemon.AwakeStatus{Problem: new(err.Error())}
	}
	s.broadcast("system.awakeChanged", map[string]any{"status": awake.status})
}

func (s *Server) releaseAwake() {
	s.awake.mu.Lock()
	defer s.awake.mu.Unlock()
	if !s.awake.requested {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if conn, err := daemon.Dial(ctx, s.dataHome); err == nil {
		defer conn.Close()
		_ = conn.Call(ctx, "awakeSet", map[string]any{"active": false, "leaseMs": awakeLeaseMS}, nil)
	}
}
