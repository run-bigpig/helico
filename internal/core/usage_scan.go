package core

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"helico/internal/agents/accounts"
	"helico/internal/store"
	"helico/internal/usage"
)

type usageScanController struct {
	mu           sync.Mutex
	status       usageScanStatus
	scanDone     chan struct{}
	pollDone     chan struct{}
	cursorReadAt time.Time
}

func (controller *usageScanController) wait() {
	controller.mu.Lock()
	scanDone, scanPollDone := controller.scanDone, controller.pollDone
	controller.mu.Unlock()
	if scanDone != nil {
		<-scanDone
	}
	if scanPollDone != nil {
		<-scanPollDone
	}
}

type usageScanStatus struct {
	Running   bool     `json:"running"`
	UpdatedAt *int64   `json:"updatedAt"`
	Files     int      `json:"files"`
	Errors    []string `json:"errors"`
}

func (s *Server) usageScanStatus() usageScanStatus {
	s.usageScan.mu.Lock()
	defer s.usageScan.mu.Unlock()
	status := s.usageScan.status
	if status.Errors == nil {
		status.Errors = []string{}
	}
	return status
}

func (s *Server) startUsageScans() {
	scan := &s.usageScan
	scan.mu.Lock()
	defer scan.mu.Unlock()
	if scan.pollDone != nil || s.ctx.Err() != nil {
		return
	}
	scan.pollDone = make(chan struct{})
	go func() {
		defer close(scan.pollDone)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for s.ctx.Err() == nil {
			_, _ = s.runUsageScan(s.ctx)
			select {
			case <-s.ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (s *Server) runUsageScan(ctx context.Context) (usageScanStatus, error) {
	scan := &s.usageScan
	scan.mu.Lock()
	done := scan.scanDone
	if done == nil && s.ctx.Err() == nil {
		done = make(chan struct{})
		scan.status.Running, scan.scanDone = true, done
		go func(done chan struct{}) {
			s.broadcast("usage.analyticsChanged", struct{}{})
			files, problems := s.scanUsageFiles(s.ctx)
			scan.mu.Lock()
			scan.status = usageScanStatus{UpdatedAt: new(time.Now().UnixMilli()), Files: files, Errors: problems}
			s.broadcast("usage.analyticsChanged", struct{}{})
			close(done)
			scan.scanDone = nil
			scan.mu.Unlock()
		}(done)
	}
	scan.mu.Unlock()
	if done == nil {
		return s.usageScanStatus(), s.ctx.Err()
	}
	select {
	case <-ctx.Done():
		return usageScanStatus{}, ctx.Err()
	case <-done:
		return s.usageScanStatus(), nil
	}
}

func (s *Server) scanUsageFiles(ctx context.Context) (int, []string) {
	seen := make(map[string]bool)
	files := 0
	problems := []string{}
	report := func(agent, path string) {
		if ctx.Err() == nil && len(problems) < 20 {
			problems = append(problems, agent+": "+filepath.Base(path))
		}
	}
	worker, err := startUsageScanWorker(ctx)
	if err != nil {
		report("helico", "usage scan helper unavailable")
	}
	if worker != nil {
		defer worker.close()
	}
	for _, account := range s.knownAccounts() {
		if account.Agent != "claude" && account.Agent != "codex" {
			continue
		}
		home := s.accountHomes().Path(account.Agent, account.ID)
		if home == "" {
			home = s.cliHistoryHome(account.Agent)
		} else if s.accountHomes().Check(home, false) != nil {
			continue
		}
		folders := []string{"sessions", "archived_sessions"}
		if account.Agent == "claude" {
			folders = []string{"projects", "transcripts"}
		}
		for _, folder := range folders {
			root, err := filepath.EvalSymlinks(filepath.Join(home, folder))
			if err != nil {
				continue
			}
			_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err != nil {
					report(account.Agent, path)
					return nil
				}
				if entry.IsDir() {
					if path != root && strings.Count(strings.TrimPrefix(path, root), string(filepath.Separator)) > 8 {
						return filepath.SkipDir
					}
					return nil
				}
				if !entry.Type().IsRegular() || seen[path] || !strings.HasSuffix(path, ".jsonl") && !strings.HasSuffix(path, ".jsonl.zst") {
					return nil
				}
				seen[path] = true
				files++
				if err := s.scanUsageInput(ctx, worker, account.Agent, path); err != nil {
					report(account.Agent, path)
				}
				return nil
			})
		}
	}
	if ctx.Err() == nil {
		path := s.openCodeHistoryDatabase()
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			path = resolved
		}
		if _, err := os.Stat(path); err == nil {
			files++
			if err := s.scanUsageInput(ctx, worker, "opencode", path); err != nil {
				report("opencode", path)
			}
		}
		if err := s.scanCursorUsage(ctx, time.Now()); err != nil {
			report("cursor", "usage unavailable")
		}
		if err := s.rebuildUsageHistory(ctx); err != nil {
			report("helico", "usage history unavailable")
		}
		if err := s.rebuildDashboardTurns(ctx); err != nil {
			report("helico", "conversation turn history unavailable")
		}
	}
	return files, problems
}

func (s *Server) scanUsageInput(ctx context.Context, worker *usageScanWorker, agent, path string) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	previous, err := s.db.UsageCheckpoint(ctx, path)
	if err != nil {
		return err
	}
	input := usage.Request{Agent: agent, Path: path, Previous: previous}
	var result usage.Result
	if worker == nil {
		result, err = usage.Scan(ctx, input)
	} else {
		result, err = worker.scan(input)
	}
	if err != nil || result.Checkpoint == nil {
		return err
	}
	if err := s.attributeUsageEvents(ctx, result.Events); err != nil {
		return err
	}
	return s.db.SaveUsageFile(ctx, path, result.Events, result.Reset, result.Checkpoint)
}

func (s *Server) attributeUsageEvents(ctx context.Context, events []store.UsageEvent) error {
	bySession := make(map[string][]store.ConversationStage)
	identities := make(map[string]*string)
	for i := range events {
		event := &events[i]
		if event.Session == nil {
			continue
		}
		stages, found := bySession[*event.Session]
		if !found {
			var err error
			stages, err = s.db.UsageTranscriptStages(ctx, *event.Session)
			if err != nil {
				return err
			}
			bySession[*event.Session] = stages
		}
		var stage *store.ConversationStage
		for _, candidate := range stages {
			if candidate.Agent != event.Agent || event.At < candidate.StartedAt || candidate.EndedAt != nil && event.At > *candidate.EndedAt {
				continue
			}
			if stage != nil {
				stage = nil
				break
			}
			stage = &candidate
		}
		if stage == nil {
			continue
		}
		identity, found := identities[stage.ID]
		if !found {
			var err error
			identity, err = s.usageStageIdentity(ctx, *stage)
			if err != nil {
				return err
			}
			identities[stage.ID] = identity
		}
		event.Source, event.Account = "helico", stage.Account
		if event.Account == nil && event.Origin == "cursor" {
			event.Account = new("default")
		}
		if identity != nil {
			event.Identity = identity
		}
		if len(stage.ProviderRoute) > 0 && string(stage.ProviderRoute) != "null" {
			event.CostUSD, event.CostKind = nil, nil
		}
	}
	return nil
}

func (s *Server) usageStageIdentity(ctx context.Context, stage store.ConversationStage) (*string, error) {
	var identity *string
	if stage.EndedAt == nil && stage.Account != nil {
		ref := accounts.Ref{Agent: stage.Agent, ID: *stage.Account}
		if account, found := s.usageAutomationAccount(ref); found {
			identity = account.Email
			if stage.Agent == "codex" {
				if auth, signedIn := s.usageCreditCredentials(ref); signedIn {
					identity = auth.email()
				}
			}
		}
	}
	return s.db.UsageStageIdentity(ctx, stage.ID, identity)
}
