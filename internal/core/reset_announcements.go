package core

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

const resetStatusURL = "https://limitreset.net/api/v1/status"
const codexResetStatusURL = "https://codex-resets.com/api/v1/status"

var resetAnnouncementAgents = []string{"codex", "claude", "cursor"}

type usageGlobalReset struct {
	Kind         string  `json:"kind"`
	At           int64   `json:"at"`
	Text         *string `json:"text"`
	SourceURL    *string `json:"sourceUrl"`
	ScheduledFor *int64  `json:"scheduledFor"`
	ResetType    *string `json:"resetType"`
}

type usageGlobalResets struct {
	Latest    *usageGlobalReset `json:"latest"`
	Upcoming  *usageGlobalReset `json:"upcoming"`
	Chance48h *float64          `json:"chance48h"`
	CheckedAt int64             `json:"checkedAt"`
}

type resetAnnouncementTracker struct {
	wake      chan struct{}
	done      chan struct{}
	forget    atomic.Bool
	values    map[string]*usageGlobalResets
	transport http.RoundTripper
}

type trackerReset struct {
	Kind, AnnouncedAt string
	Text, SourceURL   string
	Metadata          struct{ ScheduledFor, ResetType string }
}

func trackerResetEvent(event trackerReset) *usageGlobalReset {
	at := quotaISOTime(event.AnnouncedAt)
	if at == nil {
		return nil
	}
	kind := event.Kind
	if kind != "upcoming" && event.Metadata.ResetType == "banked" {
		kind = "banked"
	}
	if kind != "upcoming" && kind != "banked" && kind != "reset" {
		return nil
	}
	reset := &usageGlobalReset{Kind: kind, At: *at, ScheduledFor: quotaISOTime(event.Metadata.ScheduledFor),
		Text: optionalText(strings.TrimSpace(event.Text))}
	if strings.HasPrefix(event.SourceURL, "https://") {
		reset.SourceURL = &event.SourceURL
	}
	switch {
	case kind == "banked" || event.Metadata.ResetType == "banked":
		reset.ResetType = new("banked")
	case kind == "reset" || event.Metadata.ResetType == "reset" || event.Metadata.ResetType == "regular":
		reset.ResetType = new("reset")
	}
	return reset
}

func trackedUsageResets(latest, announced *usageGlobalReset, probability *float64, now int64) *usageGlobalResets {
	result := &usageGlobalResets{Latest: latest, Chance48h: probability, CheckedAt: now}
	if announced != nil && (latest == nil || announced.At > latest.At) && now-announced.At < (3*24*time.Hour).Milliseconds() {
		result.Upcoming = announced
	}
	if result.Latest == nil && result.Upcoming == nil && result.Chance48h == nil {
		return nil
	}
	return result
}

func parseTrackerProduct(raw json.RawMessage, now int64) *usageGlobalResets {
	var product struct {
		LatestEvent, UpcomingEvent json.RawMessage
		Forecast                   struct {
			Basis string
			P48   *float64
		}
	}
	if json.Unmarshal(raw, &product) != nil {
		return nil
	}
	var latest, upcoming trackerReset
	_ = json.Unmarshal(product.LatestEvent, &latest)
	_ = json.Unmarshal(product.UpcomingEvent, &upcoming)
	var chance *float64
	if product.Forecast.P48 != nil && product.Forecast.Basis != "insufficient-data" {
		chance = new(min(1, max(0, *product.Forecast.P48)))
	}
	return trackedUsageResets(trackerResetEvent(latest), trackerResetEvent(upcoming), chance, now)
}

type codexTrackerReset struct {
	ResetType    string `json:"reset_type"`
	AnnouncedAt  string `json:"announced_at"`
	ScheduledFor string `json:"scheduled_for"`
	Text         string
	Source       struct{ URL string }
}

func (reset codexTrackerReset) event(kind string) *usageGlobalReset {
	event := trackerReset{Kind: kind, AnnouncedAt: reset.AnnouncedAt, Text: reset.Text, SourceURL: reset.Source.URL}
	event.Metadata.ScheduledFor, event.Metadata.ResetType = reset.ScheduledFor, reset.ResetType
	return trackerResetEvent(event)
}

func parseCodexTracker(raw json.RawMessage, now int64) *usageGlobalResets {
	var body struct {
		Data struct {
			Latest    codexTrackerReset `json:"latest_reset"`
			Scheduled codexTrackerReset `json:"scheduled_reset"`
		}
	}
	if json.Unmarshal(raw, &body) != nil {
		return nil
	}
	return trackedUsageResets(body.Data.Latest.event("reset"), body.Data.Scheduled.event("upcoming"), nil, now)
}

func (s *Server) readResetAnnouncements(ctx context.Context, now int64) map[string]*usageGlobalResets {
	tracker := &s.agentUsage.announcements
	headers := http.Header{"User-Agent": {"helico"}}
	raw, problem := requestUsageJSON(ctx, tracker.transport, resetStatusURL, headers, nil)
	var status struct {
		Products  map[string]json.RawMessage
		Discovery struct {
			LastSuccessAt string
			Failing       bool
		}
	}
	result := make(map[string]*usageGlobalResets)
	if problem == "" {
		_ = json.Unmarshal(raw, &status)
		for _, agent := range resetAnnouncementAgents {
			result[agent] = parseTrackerProduct(status.Products[agent], now)
		}
	}
	last := quotaISOTime(status.Discovery.LastSuccessAt)
	if status.Discovery.Failing || last == nil || now-*last > (6*time.Hour).Milliseconds() {
		if backup, problem := requestUsageJSON(ctx, tracker.transport, codexResetStatusURL, headers, nil); problem == "" {
			result["codex"] = parseCodexTracker(backup, now)
		}
	}
	return result
}

func (s *Server) updateResetAnnouncements(values map[string]*usageGlobalResets) {
	s.agentUsage.mu.Lock()
	defer s.agentUsage.mu.Unlock()
	tracker := &s.agentUsage.announcements
	if tracker.values == nil {
		tracker.values = make(map[string]*usageGlobalResets)
	}
	for agent, value := range values {
		if value == nil && tracker.values[agent] == nil {
			continue
		}
		tracker.values[agent] = value
		for key, reading := range s.agentUsage.list {
			if reading.Agent == agent {
				reading.GlobalResets = value
				s.agentUsage.list[key] = reading
				s.broadcast("usage.changed", agentUsageChanged{Usage: reading})
			}
		}
	}
}

func (s *Server) wakeResetAnnouncements() {
	s.agentUsage.mu.RLock()
	wake := s.agentUsage.announcements.wake
	s.agentUsage.mu.RUnlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (s *Server) pollResetAnnouncements(ctx context.Context, wake <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	tracker := &s.agentUsage.announcements
	path := filepath.Join(s.dataHome, "chat-settings.json")
	var last time.Time
	for ctx.Err() == nil {
		if tracker.forget.Swap(false) {
			last = time.Time{}
		}
		settings, _, _ := loadChatSettings(path)
		now := time.Now()
		if settings.ResetAnnouncements && now.Sub(last) >= 5*time.Minute {
			last = now
			values := s.readResetAnnouncements(ctx, now.UnixMilli())
			s.chatSettingsMu.Lock()
			current, _, _ := loadChatSettings(path)
			if ctx.Err() == nil && current.ResetAnnouncements && !tracker.forget.Load() {
				s.updateResetAnnouncements(values)
			}
			s.chatSettingsMu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-wake:
		}
	}
}
