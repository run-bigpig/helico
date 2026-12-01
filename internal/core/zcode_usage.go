package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"helico/internal/agents/cli"
	"helico/internal/privatejson"
)

type zcodeUsageKey struct {
	origin string
	key    string
}

func zcodeUsageOrigin(address string) string {
	parsed, err := url.Parse(address)
	if err != nil || parsed.Scheme != "https" || parsed.Port() != "" && parsed.Port() != "443" {
		return ""
	}
	switch host := strings.ToLower(parsed.Hostname()); host {
	case "api.z.ai", "open.bigmodel.cn", "dev.bigmodel.cn":
		return "https://" + host
	}
	return ""
}

func zcodeUsagePlanKey(providers, legacy json.RawMessage) zcodeUsageKey {
	var data struct {
		Config struct {
			ProviderConfigRules   struct{ ProviderRules []json.RawMessage }
			DefaultModelSelection struct{ ProviderID string }
		}
	}
	type providerRule struct {
		ProviderID, TemplateID string
		Enabled                *bool
		Config                 json.RawMessage
	}
	var rules []providerRule
	if json.Unmarshal(providers, &data) == nil {
		for _, raw := range data.Config.ProviderConfigRules.ProviderRules {
			var candidate providerRule
			if json.Unmarshal(raw, &candidate) == nil && candidate.ProviderID != "" {
				rules = append(rules, candidate)
			}
		}
	}
	if chosen := data.Config.DefaultModelSelection.ProviderID; len(rules) > 0 && chosen != "" {
		for _, rule := range rules {
			if rule.ProviderID != chosen || rule.Enabled != nil && !*rule.Enabled {
				continue
			}
			var config struct {
				Access struct{ APIKey string }
				API    struct{ BaseURL string }
			}
			if json.Unmarshal(rule.Config, &config) != nil {
				return zcodeUsageKey{}
			}
			origin := zcodeUsageOrigin(config.API.BaseURL)
			if origin == "" {
				switch rule.TemplateID {
				case "zai-api":
					origin = "https://api.z.ai"
				case "bigmodel-api":
					origin = "https://open.bigmodel.cn"
				}
			}
			return makeZCodeUsageKey(origin, config.Access.APIKey)
		}
		return zcodeUsageKey{}
	}
	var old struct {
		Model    json.RawMessage
		Provider map[string]struct {
			Options struct{ APIKey, BaseURL string }
		}
	}
	if json.Unmarshal(legacy, &old) != nil {
		return zcodeUsageKey{}
	}
	var model string
	if json.Unmarshal(old.Model, &model) != nil {
		var selected struct{ Main string }
		if json.Unmarshal(old.Model, &selected) == nil {
			model = selected.Main
		}
	}
	if provider, _, ok := strings.Cut(model, "/"); ok && provider != "" {
		options := old.Provider[provider].Options
		return makeZCodeUsageKey(zcodeUsageOrigin(options.BaseURL), options.APIKey)
	}
	return zcodeUsageKey{}
}

func makeZCodeUsageKey(origin, key string) zcodeUsageKey {
	if strings.ContainsAny(key, "\r\n") || strings.TrimSpace(key) == "" || origin == "" {
		return zcodeUsageKey{}
	}
	return zcodeUsageKey{origin: origin, key: strings.TrimSpace(key)}
}

func zcodeQuotaWindow(raw json.RawMessage) *usageWindow {
	var limit struct {
		Type                     string
		Unit, Number             *int
		Usage, Remaining         *float64
		CurrentValue, Percentage *float64
		NextResetTime            *int64
	}
	if json.Unmarshal(raw, &limit) != nil {
		return nil
	}
	window := usageWindow{}
	switch {
	case limit.Type == "TIME_LIMIT":
		window.Kind, window.WindowMinutes = "monthly", 43200
	case limit.Unit != nil && limit.Number != nil && *limit.Number > 0 && *limit.Number <= 10080:
		window.WindowMinutes = map[int]int{1: 1440, 3: 60, 5: 1, 6: 10080}[*limit.Unit] * *limit.Number
		switch window.WindowMinutes {
		case 300:
			window.Kind = "session"
		case 10080:
			window.Kind = "weekly"
		}
	}
	if window.Kind == "" {
		return nil
	}
	used := limit.Percentage
	if limit.Usage != nil && *limit.Usage > 0 {
		switch {
		case limit.CurrentValue != nil:
			used = new(*limit.CurrentValue / *limit.Usage * 100)
		case limit.Remaining != nil:
			used = new((1 - *limit.Remaining / *limit.Usage) * 100)
		}
	}
	if used == nil {
		return nil
	}
	window.UsedPercent = min(100, max(0, *used))
	if limit.NextResetTime != nil && *limit.NextResetTime > 0 {
		window.ResetsAt = limit.NextResetTime
	}
	return &window
}

func readZCodeUsage(ctx context.Context, transport http.RoundTripper, key zcodeUsageKey, reading agentUsage) agentUsage {
	headers := http.Header{}
	headers.Set("Authorization", key.key)
	headers.Set("Accept-Language", "en-US,en")
	raw, problem := requestUsageJSON(ctx, transport, key.origin+"/api/monitor/usage/quota/limit", headers, nil)
	if problem != "" {
		reading.Status, reading.Error = "error", &problem
		return reading
	}
	var body struct {
		Success *bool
		Code    *int
		Data    *struct {
			Level  *string
			Limits []json.RawMessage
		}
	}
	if json.Unmarshal(raw, &body) != nil || body.Data == nil || body.Success != nil && !*body.Success ||
		body.Code != nil && *body.Code != 0 && *body.Code != 200 {
		reading.Status, reading.Error = "error", new("request-failed")
		return reading
	}
	reading.Plan = body.Data.Level
	for _, limit := range body.Data.Limits {
		if window := zcodeQuotaWindow(limit); window != nil {
			reading.Windows = append(reading.Windows, *window)
		}
	}
	return reading
}

func (s *Server) refreshZCodeUsage(ctx context.Context) {
	poll := &s.agentUsage.zcode
	poll.mu.Lock()
	defer poll.mu.Unlock()
	if ctx.Err() != nil || time.Since(poll.lastRefresh) < 30*time.Second {
		return
	}
	poll.lastRefresh = time.Now()
	home := filepath.Join(s.home, ".zcode")
	providersPath := strings.TrimSpace(os.Getenv("ZCODE_PERSONAL_PROVIDER_CONFIG_FILE"))
	if providersPath == "" {
		providersPath = filepath.Join(home, "v2", "provider_config.json")
	}
	providers, legacy := privatejson.Read(providersPath), privatejson.Read(filepath.Join(home, "cli", "config.json"))
	key := zcodeUsagePlanKey(providers, legacy)
	reading := agentUsage{Agent: "zcode", Account: "default", Status: "signed-out", Windows: []usageWindow{}, UpdatedAt: poll.lastRefresh.UnixMilli()}
	if key.key != "" {
		reading.Status = "ok"
		reading = readZCodeUsage(ctx, s.agentUsage.transport, key, reading)
	} else if providers == nil && legacy == nil && cli.Find("zcode", filepath.SplitList(os.Getenv("PATH"))) == "" {
		s.agentUsage.mu.RLock()
		_, existing := s.agentUsage.list["zcode"]
		s.agentUsage.mu.RUnlock()
		if !existing {
			return
		}
	}
	if ctx.Err() == nil {
		s.updateAgentUsage(reading, false)
	}
}
