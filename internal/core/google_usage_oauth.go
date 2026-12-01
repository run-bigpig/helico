package core

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const googleUsageTokenURL = "https://oauth2.googleapis.com/token"

type googleUsagePoll struct {
	usageRefreshGate
	refreshed googleUsageAccess
}

type googleUsageAccess struct {
	key   [sha256.Size]byte
	token string
	until time.Time
}

func (access googleUsageAccess) cached(refreshToken string, now time.Time) string {
	if refreshToken != "" && access.key == sha256.Sum256([]byte(refreshToken)) && access.until.After(now) {
		return access.token
	}
	return ""
}

func (access *googleUsageAccess) refresh(ctx context.Context, transport http.RoundTripper, id, secret, refreshToken string, now time.Time) (string, string) {
	form := url.Values{"client_id": {id}, "client_secret": {secret}, "refresh_token": {refreshToken}, "grant_type": {"refresh_token"}}
	headers := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}
	raw, problem := requestUsageJSON(ctx, transport, googleUsageTokenURL, headers, strings.NewReader(form.Encode()), http.StatusBadRequest)
	if problem != "" {
		return "", problem
	}
	var grant struct {
		Token     string   `json:"access_token"`
		ExpiresIn *float64 `json:"expires_in"`
	}
	if json.Unmarshal(raw, &grant) != nil || strings.TrimSpace(grant.Token) == "" {
		return "", "request-failed"
	}
	lifetime := time.Hour
	if grant.ExpiresIn != nil {
		if *grant.ExpiresIn <= 0 || *grant.ExpiresIn >= float64(math.MaxInt64/int64(time.Second)) {
			return "", "request-failed"
		}
		lifetime = time.Duration(*grant.ExpiresIn * float64(time.Second))
	}
	*access = googleUsageAccess{key: sha256.Sum256([]byte(refreshToken)), token: grant.Token, until: now.Add(lifetime - time.Minute)}
	return grant.Token, ""
}

func percentUsedFromRemaining(fraction float64) float64 {
	return math.Round((1-min(1, max(0, fraction)))*1000) / 10
}

func quotaISOTime(raw string) *int64 {
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return new(parsed.UnixMilli())
	}
	return nil
}
