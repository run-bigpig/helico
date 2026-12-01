package core

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"helico/internal/agents/cli"
	"helico/internal/privatejson"
)

const geminiUsageURL = "https://cloudcode-pa.googleapis.com/v1internal"

var geminiOAuthID = regexp.MustCompile(`\bOAUTH_CLIENT_ID\s*=\s*["']([^"']+)["']`)
var geminiOAuthSecret = regexp.MustCompile(`\bOAUTH_CLIENT_SECRET\s*=\s*["']([^"']+)["']`)

type geminiUsageCredentials struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresAt    int64  `json:"expiry_date"`
}

func geminiOAuthClient(launcher string) (string, string) {
	if launcher == "" {
		return "", ""
	}
	absolute, err := filepath.Abs(launcher)
	if err != nil {
		return "", ""
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", ""
	}
	for dir := filepath.Dir(resolved); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		for _, root := range []string{dir, filepath.Join(dir, "node_modules", "@google", "gemini-cli")} {
			var manifest struct{ Name string }
			if json.Unmarshal(privatejson.Read(filepath.Join(root, "package.json")), &manifest) != nil || manifest.Name != "@google/gemini-cli" {
				continue
			}
			bundle := filepath.Join(root, "bundle")
			chunks, _ := os.ReadDir(bundle)
			var candidates []string
			for _, chunk := range chunks {
				if !chunk.IsDir() && strings.HasPrefix(chunk.Name(), "chunk-") && strings.HasSuffix(chunk.Name(), ".js") {
					candidates = append(candidates, filepath.Join(bundle, chunk.Name()))
				}
			}
			oauthFile := filepath.Join("gemini-cli-core", "dist", "src", "code_assist", "oauth2.js")
			candidates = append(candidates, filepath.Join(root, "node_modules", "@google", oauthFile), filepath.Join(filepath.Dir(root), oauthFile))
			for _, candidate := range candidates {
				if id, secret := geminiOAuthClientFile(candidate); id != "" && secret != "" {
					return id, secret
				}
			}
			return "", ""
		}
	}
	return "", ""
}

func geminiOAuthClientFile(path string) (string, string) {
	file, err := os.Open(path)
	if err != nil {
		return "", ""
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 32<<20))
	if err != nil {
		return "", ""
	}
	id, secret := geminiOAuthID.FindSubmatch(data), geminiOAuthSecret.FindSubmatch(data)
	if id == nil || secret == nil {
		return "", ""
	}
	return string(id[1]), string(secret[1])
}

func geminiQuotaWindows(raw json.RawMessage) ([]usageWindow, bool) {
	var data struct{ Buckets []json.RawMessage }
	if json.Unmarshal(raw, &data) != nil || data.Buckets == nil {
		return nil, false
	}
	windows := []usageWindow{}
	for _, bucket := range data.Buckets {
		var field struct {
			ModelID           *string
			RemainingFraction *float64
			ResetTime         string
		}
		if json.Unmarshal(bucket, &field) == nil && field.RemainingFraction != nil {
			windows = append(windows, usageWindow{Kind: "daily", Model: field.ModelID, WindowMinutes: 1440,
				UsedPercent: percentUsedFromRemaining(*field.RemainingFraction), ResetsAt: quotaISOTime(field.ResetTime)})
		}
	}
	return windows, true
}

func readGeminiUsage(ctx context.Context, transport http.RoundTripper, token string, reading agentUsage) agentUsage {
	headers := http.Header{"Authorization": {"Bearer " + token}, "Content-Type": {"application/json"}}
	project := os.Getenv("GOOGLE_CLOUD_PROJECT")
	if project == "" {
		project = os.Getenv("GOOGLE_CLOUD_PROJECT_ID")
	}
	load := map[string]any{"metadata": map[string]string{"ideType": "IDE_UNSPECIFIED", "platform": "PLATFORM_UNSPECIFIED", "pluginType": "GEMINI"}}
	if project != "" {
		load["cloudaicompanionProject"] = project
	}
	raw, problem := requestUsageJSON(ctx, transport, geminiUsageURL+":loadCodeAssist", headers, bytes.NewReader(encodeJSON(load)))
	if problem != "" {
		reading.Status, reading.Error = "error", &problem
		return reading
	}
	var info struct {
		Project     json.RawMessage `json:"cloudaicompanionProject"`
		CurrentTier struct{ Name *string }
	}
	if json.Unmarshal(raw, &info) == nil {
		var resolved string
		if json.Unmarshal(info.Project, &resolved) != nil {
			var named struct{ ID string }
			if json.Unmarshal(info.Project, &named) == nil {
				resolved = named.ID
			}
		}
		if resolved != "" {
			project = resolved
		}
	}
	if project == "" {
		reading.Status, reading.Error = "error", new("request-failed")
		return reading
	}
	raw, problem = requestUsageJSON(ctx, transport, geminiUsageURL+":retrieveUserQuota", headers,
		bytes.NewReader(encodeJSON(map[string]string{"project": project})))
	if problem != "" {
		reading.Status, reading.Error = "error", &problem
		return reading
	}
	windows, ok := geminiQuotaWindows(raw)
	if !ok {
		reading.Status, reading.Error = "error", new("request-failed")
		return reading
	}
	reading.Windows, reading.Plan = windows, info.CurrentTier.Name
	return reading
}

func (s *Server) refreshGeminiUsage(ctx context.Context) {
	poll := &s.agentUsage.gemini
	poll.mu.Lock()
	defer poll.mu.Unlock()
	if ctx.Err() != nil || time.Since(poll.lastRefresh) < 30*time.Second {
		return
	}
	poll.lastRefresh = time.Now()
	reading := agentUsage{Agent: "gemini", Account: "default", Status: "signed-out", Windows: []usageWindow{}, UpdatedAt: poll.lastRefresh.UnixMilli()}
	dir := geminiConfigDir(s.home)
	auth := geminiAuthType(dir)
	if auth == "oauth-personal" {
		var credentials geminiUsageCredentials
		raw := privatejson.Read(filepath.Join(dir, "oauth_creds.json"))
		if json.Unmarshal(raw, &credentials) == nil && (credentials.AccessToken != "" || credentials.RefreshToken != "") {
			reading = s.readGeminiAccount(ctx, poll, credentials, reading)
		}
	} else if geminiSignedInWithAuth(dir, auth) {
		reading.Status = "ok"
	} else if auth == "" && cli.Find("gemini", filepath.SplitList(os.Getenv("PATH"))) == "" {
		s.agentUsage.mu.RLock()
		_, existing := s.agentUsage.list["gemini"]
		s.agentUsage.mu.RUnlock()
		if !existing {
			return
		}
	}
	if ctx.Err() == nil {
		s.updateAgentUsage(reading, false)
	}
}

func (s *Server) readGeminiAccount(ctx context.Context, poll *googleUsagePoll, credentials geminiUsageCredentials, reading agentUsage) agentUsage {
	now := poll.lastRefresh
	token := poll.refreshed.cached(credentials.RefreshToken, now)
	if token == "" && credentials.ExpiresAt > now.Add(time.Minute).UnixMilli() {
		token = credentials.AccessToken
	}
	if token == "" {
		problem := "auth-expired"
		if credentials.RefreshToken != "" {
			problem = "request-failed"
			launcher := cli.Find("gemini", filepath.SplitList(os.Getenv("PATH")))
			if id, secret := geminiOAuthClient(launcher); id != "" && secret != "" {
				token, problem = poll.refreshed.refresh(ctx, s.agentUsage.transport, id, secret, credentials.RefreshToken, now)
			}
		}
		if problem != "" {
			reading.Status, reading.Error = "error", &problem
			return reading
		}
	}
	reading.Status = "ok"
	reading = readGeminiUsage(ctx, s.agentUsage.transport, token, reading)
	if reading.Error != nil && *reading.Error == "auth-expired" {
		poll.refreshed = googleUsageAccess{}
	}
	return reading
}
