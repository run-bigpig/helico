package core

import (
	"context"
	"log"
	"maps"
	"slices"
	"time"

	"helico/internal/store"
)

type usageRecentRate struct {
	PercentPerHour float64 `json:"percentPerHour"`
	MeasuredAt     int64   `json:"measuredAt"`
}

type usageForecast struct {
	Window         usageWindow          `json:"window"`
	Agent          string               `json:"agent"`
	Account        string               `json:"account"`
	Basis          string               `json:"basis"`
	PercentPerHour *float64             `json:"percentPerHour"`
	RunsOutAt      *float64             `json:"runsOutAt"`
	BeforeReset    bool                 `json:"beforeReset"`
	ScheduledReset *scheduledQuotaReset `json:"scheduledReset,omitempty"`
}

type scheduledQuotaReset struct {
	At   int64  `json:"at"`
	Kind string `json:"kind"`
}

func quotaSampleScope(reading agentUsage, window usageWindow) string {
	return string(encodeJSON([]any{reading.Agent, defaultAccountID(reading.Account), window.Kind, window.Model}))
}

func defaultAccountID(account string) string {
	if account == "" {
		return "default"
	}
	return account
}

func (s *Server) withQuotaForecastRates(ctx context.Context, reading agentUsage, identity *string) agentUsage {
	if len(reading.Windows) == 0 {
		return reading
	}
	reading.Windows = slices.Clone(reading.Windows)
	for i := range reading.Windows {
		reading.Windows[i].RecentRate = nil
	}
	if reading.Status != "ok" {
		return reading
	}
	now := time.Now().UnixMilli()
	samples := make(map[string]store.UsageQuotaSample, len(reading.Windows))
	for _, window := range reading.Windows {
		samples[quotaSampleScope(reading, window)] = store.UsageQuotaSample{At: reading.UpdatedAt, Used: window.UsedPercent,
			Reset: window.ResetsAt, Identity: identity}
	}
	if err := s.db.ObserveQuotaSamples(ctx, samples, now-(2*time.Hour).Milliseconds()); err != nil {
		if ctx.Err() == nil {
			log.Printf("Observe usage quota: %v", err)
		}
		return reading
	}
	for i, window := range reading.Windows {
		forecast, err := s.forecastUsageWindow(ctx, reading, window, now)
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("Read usage quota samples: %v", err)
			}
			continue
		}
		if forecast.PercentPerHour != nil && (forecast.Basis == "recent" || forecast.Basis == "idle") {
			reading.Windows[i].RecentRate = &usageRecentRate{*forecast.PercentPerHour, reading.UpdatedAt}
		}
	}
	return reading
}

func (s *Server) usageForecasts(ctx context.Context) ([]usageForecast, error) {
	s.agentUsage.mu.RLock()
	readings := maps.Clone(s.agentUsage.list)
	s.agentUsage.mu.RUnlock()
	result := []usageForecast{}
	now := time.Now().UnixMilli()
	for _, key := range slices.Sorted(maps.Keys(readings)) {
		reading := readings[key]
		for _, window := range reading.Windows {
			forecast, err := s.forecastUsageWindow(ctx, reading, window, now)
			if err != nil {
				return nil, err
			}
			result = append(result, forecast)
		}
	}
	return result, nil
}

func (s *Server) forecastUsageWindow(ctx context.Context, reading agentUsage, window usageWindow, now int64) (usageForecast, error) {
	forecast := usageForecast{Window: window, Agent: reading.Agent, Account: defaultAccountID(reading.Account), Basis: "stale",
		ScheduledReset: predictedServiceReset(reading.GlobalResets, window, now)}
	if reading.Status != "ok" || now-reading.UpdatedAt > (30*time.Minute).Milliseconds() ||
		window.ResetsAt == nil || *window.ResetsAt <= now {
		return forecast, nil
	}
	if window.UsedPercent >= 100 {
		forecast.Basis, forecast.RunsOutAt, forecast.BeforeReset = "recent", new(float64(now)), true
		return forecast, nil
	}
	const hourMillis = 3600_000
	recent, err := s.db.UsageQuotaSamples(ctx, quotaSampleScope(reading, window), now-hourMillis, now)
	if err != nil {
		return forecast, err
	}
	recent = slices.DeleteFunc(recent, func(sample store.UsageQuotaSample) bool {
		return sample.Reset == nil || *sample.Reset != *window.ResetsAt
	})
	forecast.Basis = "insufficient"
	var rate float64
	if len(recent) >= 3 && recent[len(recent)-1].At-recent[0].At >= (15*time.Minute).Milliseconds() {
		first, last := recent[0], recent[len(recent)-1]
		rate = (last.Used - first.Used) / float64(last.At-first.At)
		if rate <= 0 {
			forecast.Basis, forecast.PercentPerHour = "idle", new(0.0)
			return forecast, nil
		}
		forecast.Basis = "recent"
	} else {
		length := float64(window.WindowMinutes) * 60_000
		elapsed := length - float64(*window.ResetsAt-now)
		if elapsed >= length*0.1 && elapsed > 0 && window.UsedPercent > 0 {
			rate, forecast.Basis = window.UsedPercent/elapsed, "window"
		}
	}
	if rate > 0 {
		runsOut := float64(now) + (100-window.UsedPercent)/rate
		resetAt := *window.ResetsAt
		if forecast.ScheduledReset != nil && forecast.ScheduledReset.Kind == "reset" {
			resetAt = forecast.ScheduledReset.At
		}
		forecast.PercentPerHour, forecast.RunsOutAt, forecast.BeforeReset = new(rate*hourMillis), &runsOut, runsOut < float64(resetAt)
	}
	return forecast, nil
}

func predictedServiceReset(resets *usageGlobalResets, window usageWindow, now int64) *scheduledQuotaReset {
	if resets == nil || resets.Upcoming == nil || window.Model != nil || window.Kind != "session" && window.Kind != "weekly" {
		return nil
	}
	upcoming := resets.Upcoming
	if upcoming.Kind != "upcoming" || upcoming.ScheduledFor == nil || *upcoming.ScheduledFor <= now ||
		upcoming.At > now || now-upcoming.At >= (3*24*time.Hour).Milliseconds() ||
		resets.CheckedAt > now || now-resets.CheckedAt > (6*time.Hour).Milliseconds() ||
		resets.Latest != nil && resets.Latest.At >= upcoming.At ||
		window.ResetsAt != nil && *upcoming.ScheduledFor >= *window.ResetsAt {
		return nil
	}
	kind := "unknown"
	if upcoming.ResetType != nil {
		kind = *upcoming.ResetType
	}
	return &scheduledQuotaReset{At: *upcoming.ScheduledFor, Kind: kind}
}
