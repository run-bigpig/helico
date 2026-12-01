package core

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"helico/internal/privatejson"
)

const cursorDashboardURL = "https://api2.cursor.sh/aiserver.v1.DashboardService"

func cursorUsageToken(ctx context.Context, home string) string {
	directory := filepath.Join(home, ".cursor")
	if runtime.GOOS == "darwin" {
		if userHome, err := os.UserHomeDir(); err == nil && home == userHome {
			if token := strings.TrimSpace(string(readGenericKeychainPassword(ctx, "cursor-access-token", "cursor-user"))); token != "" {
				return token
			}
		}
	} else {
		config, set := os.LookupEnv("XDG_CONFIG_HOME")
		if !set {
			config = filepath.Join(home, ".config")
		}
		directory = filepath.Join(config, "cursor")
	}
	var auth struct{ AccessToken string }
	_ = json.Unmarshal(privatejson.Read(filepath.Join(directory, "auth.json")), &auth)
	return strings.TrimSpace(auth.AccessToken)
}

func cursorBillingTime(raw json.RawMessage) *int64 {
	var encoded json.Number
	if json.Unmarshal(raw, &encoded) != nil {
		return nil
	}
	number, err := encoded.Float64()
	if err != nil || math.IsNaN(number) || number <= float64(math.MinInt64) || number >= float64(math.MaxInt64) {
		return nil
	}
	return new(int64(number))
}

func cursorUsageWindows(raw json.RawMessage) []usageWindow {
	var data struct {
		BillingCycleStart, BillingCycleEnd json.RawMessage
		PlanUsage                          struct{ TotalPercentUsed, APIPercentUsed json.RawMessage }
	}
	output := []usageWindow{}
	if json.Unmarshal(raw, &data) != nil {
		return output
	}
	start, end := cursorBillingTime(data.BillingCycleStart), cursorBillingTime(data.BillingCycleEnd)
	minutes := 43200
	if start != nil && end != nil && *end > *start {
		minutes = max(1, int(math.Round((float64(*end)-float64(*start))/60000)))
	}
	add := func(raw json.RawMessage, model *string) {
		var percent *float64
		if json.Unmarshal(raw, &percent) == nil && percent != nil {
			output = append(output, usageWindow{Kind: "monthly", Model: model, UsedPercent: min(100, max(0, *percent)),
				WindowMinutes: minutes, ResetsAt: end})
		}
	}
	add(data.PlanUsage.TotalPercentUsed, nil)
	add(data.PlanUsage.APIPercentUsed, new("API"))
	return output
}

func readCursorUsage(ctx context.Context, transport http.RoundTripper, token string, reading agentUsage) agentUsage {
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+token)
	headers.Set("Content-Type", "application/json")
	headers.Set("Connect-Protocol-Version", "1")
	var pending sync.WaitGroup
	var plan struct{ PlanInfo struct{ PlanName string } }
	pending.Go(func() {
		body, problem := requestUsageJSON(ctx, transport, cursorDashboardURL+"/GetPlanInfo", headers, strings.NewReader("{}"))
		if problem == "" {
			_ = json.Unmarshal(body, &plan)
		}
	})
	usage, problem := requestUsageJSON(ctx, transport, cursorDashboardURL+"/GetCurrentPeriodUsage", headers, strings.NewReader("{}"))
	pending.Wait()
	if problem != "" {
		reading.Status, reading.Error = "error", &problem
		return reading
	}
	reading.Windows = cursorUsageWindows(usage)
	reading.Plan = optionalText(plan.PlanInfo.PlanName)
	return reading
}

func (s *Server) refreshCursorUsage(ctx context.Context) {
	poll := &s.agentUsage.cursor
	poll.mu.Lock()
	defer poll.mu.Unlock()
	if ctx.Err() != nil || time.Since(poll.lastRefresh) < 30*time.Second {
		return
	}
	poll.lastRefresh = time.Now()
	reading := agentUsage{Agent: "cursor", Account: "default", Status: "signed-out", Windows: []usageWindow{}, UpdatedAt: poll.lastRefresh.UnixMilli()}
	if token := cursorUsageToken(ctx, s.home); token != "" {
		reading.Status = "ok"
		reading = readCursorUsage(ctx, s.agentUsage.transport, token, reading)
	} else {
		s.agentUsage.mu.RLock()
		_, existing := s.agentUsage.list["cursor"]
		s.agentUsage.mu.RUnlock()
		if !existing {
			return
		}
	}
	if ctx.Err() == nil {
		s.updateAgentUsage(reading, false)
	}
}
