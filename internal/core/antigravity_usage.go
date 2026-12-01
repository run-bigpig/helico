package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"time"

	"helico/internal/agents/antigravity"
	"helico/internal/privatejson"
)

const antigravityQuotaPath = "/v1internal:retrieveUserQuotaSummary"

type antigravityUsageCredentials struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	RefreshToken string `json:"refresh_token"`
	TokenURI     string `json:"token_uri"`
	Project      string `json:"project_id"`
}

func antigravityUsageWindows(raw json.RawMessage) []usageWindow {
	var data struct {
		Groups []struct {
			DisplayName *string
			Buckets     json.RawMessage
		}
	}
	windows := []usageWindow{}
	if json.Unmarshal(raw, &data) != nil {
		return windows
	}
	for _, group := range data.Groups {
		var buckets []json.RawMessage
		if json.Unmarshal(group.Buckets, &buckets) != nil {
			continue
		}
		for _, entry := range buckets {
			var bucket struct {
				BucketID, Window, ResetTime string
				RemainingFraction           *float64
				Disabled                    bool
			}
			if json.Unmarshal(entry, &bucket) != nil || bucket.Disabled || bucket.RemainingFraction == nil {
				continue
			}
			span := bucket.Window
			if span != "5h" && span != "weekly" {
				if index := strings.LastIndexByte(bucket.BucketID, '-'); index >= 0 {
					span = bucket.BucketID[index+1:]
				}
			}
			window := usageWindow{Model: group.DisplayName, UsedPercent: percentUsedFromRemaining(*bucket.RemainingFraction), ResetsAt: quotaISOTime(bucket.ResetTime)}
			switch span {
			case "5h":
				window.Kind, window.WindowMinutes = "session", 300
			case "weekly":
				window.Kind, window.WindowMinutes = "weekly", 10080
			default:
				continue
			}
			if strings.HasPrefix(bucket.BucketID, "gemini-") {
				window.Model = nil
			}
			windows = append(windows, window)
		}
	}
	return windows
}

func antigravityQuotaUserAgent() string {
	return fmt.Sprintf("antigravity/acp/%s (aidev_client; os_type=%s; arch=%s; host_path=helico/1; proxy_client=antigravity/sdk)", antigravity.Version, runtime.GOOS, runtime.GOARCH)
}

func (s *Server) readAntigravityUsage(ctx context.Context, poll *googleUsagePoll, credentials antigravityUsageCredentials, reading agentUsage) agentUsage {
	if credentials.Project == "" {
		return reading
	}
	// The vendor credential belongs to Google's OAuth service.
	if credentials.TokenURI != "" && credentials.TokenURI != googleUsageTokenURL {
		reading.Status, reading.Error = "error", new("request-failed")
		return reading
	}
	token := poll.refreshed.cached(credentials.RefreshToken, poll.lastRefresh)
	if token == "" {
		var problem string
		token, problem = poll.refreshed.refresh(ctx, s.agentUsage.transport, credentials.ClientID, credentials.ClientSecret, credentials.RefreshToken, poll.lastRefresh)
		if problem != "" {
			reading.Status, reading.Error = "error", &problem
			return reading
		}
	}
	headers := http.Header{"Authorization": {"Bearer " + token}, "Content-Type": {"application/json"}, "User-Agent": {antigravityQuotaUserAgent()}}
	input := encodeJSON(map[string]string{"project": credentials.Project})
	var failure string
	for _, origin := range []string{"https://daily-cloudcode-pa.googleapis.com", "https://cloudcode-pa.googleapis.com"} {
		raw, problem := requestUsageJSON(ctx, s.agentUsage.transport, origin+antigravityQuotaPath, headers, bytes.NewReader(input))
		if problem != "" {
			if problem == "auth-expired" {
				poll.refreshed = googleUsageAccess{}
			}
			failure = problem
			continue
		}
		if windows := antigravityUsageWindows(raw); len(windows) > 0 {
			reading.Windows = windows
			return reading
		}
	}
	if failure != "" {
		reading.Status, reading.Error = "error", &failure
	}
	return reading
}

func (s *Server) refreshAntigravityUsage(ctx context.Context) {
	poll := &s.agentUsage.antigravity
	poll.mu.Lock()
	defer poll.mu.Unlock()
	if ctx.Err() != nil || time.Since(poll.lastRefresh) < 30*time.Second {
		return
	}
	poll.lastRefresh = time.Now()
	reading := agentUsage{Agent: "antigravity", Account: "default", Status: "signed-out", Windows: []usageWindow{}, UpdatedAt: poll.lastRefresh.UnixMilli()}
	var credentials antigravityUsageCredentials
	raw := privatejson.Read(antigravityTokenFile(s.home))
	if json.Unmarshal(raw, &credentials) == nil && credentials.ClientID != "" && credentials.ClientSecret != "" && credentials.RefreshToken != "" {
		reading.Status = "ok"
		reading = s.readAntigravityUsage(ctx, poll, credentials, reading)
	} else if raw == nil && antigravity.Executable(s.dataHome) == "" {
		s.agentUsage.mu.RLock()
		_, existing := s.agentUsage.list["antigravity"]
		s.agentUsage.mu.RUnlock()
		if !existing {
			return
		}
	}
	if ctx.Err() == nil {
		s.updateAgentUsage(reading, false)
	}
}
