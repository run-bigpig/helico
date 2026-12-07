package core

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const codexUsageURL = "https://chatgpt.com/backend-api/wham/usage"
const codexResetCreditsURL = "https://chatgpt.com/backend-api/wham/rate-limit-reset-credits"

type codexUsageCredentials struct {
	AccessToken string `json:"access_token"`
	AccountID   string `json:"account_id"`
	IDToken     string `json:"id_token"`
}

func (credentials codexUsageCredentials) email() *string {
	parts := strings.SplitN(credentials.IDToken, ".", 3)
	if len(parts) < 2 {
		return nil
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil
	}
	var claims struct{ Email *string }
	_ = json.Unmarshal(payload, &claims)
	return claims.Email
}

func codexUsageToken(home string) (codexUsageCredentials, bool) {
	file, err := os.Open(filepath.Join(home, "auth.json"))
	if err != nil {
		return codexUsageCredentials{}, false
	}
	defer file.Close()
	var auth struct{ Tokens codexUsageCredentials }
	raw, err := io.ReadAll(io.LimitReader(file, 1<<20))
	if err != nil || json.Unmarshal(raw, &auth) != nil || strings.TrimSpace(auth.Tokens.AccessToken) == "" {
		return codexUsageCredentials{}, false
	}
	return auth.Tokens, true
}

type usageResetCredits struct {
	Available int                `json:"available"`
	Credits   []usageResetCredit `json:"credits"`
	BlockedBy *string            `json:"blockedBy"`
	Usable    bool               `json:"usable,omitempty"`
}

type usageResetCredit struct {
	ID        string   `json:"id,omitempty"`
	ExpiresAt *int64   `json:"expiresAt"`
	Label     *string  `json:"label"`
	Clears    []string `json:"clears"`
}

func parseUsageResetTime(raw json.RawMessage) *int64 {
	var input string
	if json.Unmarshal(raw, &input) != nil {
		input = string(raw)
	}
	if number, err := strconv.ParseFloat(strings.TrimSpace(input), 64); err == nil {
		if number <= 10_000_000_000 {
			number *= 1000
		}
		if number >= 0 && number < float64(math.MaxInt64) {
			return new(int64(number))
		}
	}
	if at, err := time.Parse(time.RFC3339Nano, input); err == nil {
		return new(at.UnixMilli())
	}
	return nil
}

func parseCodexResetCredits(raw json.RawMessage) *usageResetCredits {
	var input struct {
		Available *float64 `json:"available_count"`
		Credits   []struct {
			ID, Status, Title string
			ExpiresAt         json.RawMessage `json:"expires_at"`
		}
	}
	if json.Unmarshal(raw, &input) != nil || input.Available == nil && input.Credits == nil {
		return nil
	}
	credits := &usageResetCredits{Credits: []usageResetCredit{}, Usable: true}
	for _, credit := range input.Credits {
		if strings.EqualFold(credit.Status, "available") {
			credits.Credits = append(credits.Credits, usageResetCredit{credit.ID, parseUsageResetTime(credit.ExpiresAt),
				optionalText(strings.TrimSpace(credit.Title)), []string{"session", "weekly"}})
		}
	}
	credits.Available = len(credits.Credits)
	if input.Available != nil && *input.Available < float64(math.MaxInt) {
		credits.Available = int(max(0, *input.Available))
	}
	sortUsageCredits(credits.Credits)
	return credits
}

func sortUsageCredits(credits []usageResetCredit) {
	slices.SortStableFunc(credits, func(a, b usageResetCredit) int {
		switch {
		case b.ExpiresAt == nil && a.ExpiresAt == nil:
			return 0
		case a.ExpiresAt == nil:
			return 1
		case b.ExpiresAt == nil:
			return -1
		case *a.ExpiresAt < *b.ExpiresAt:
			return -1
		case *a.ExpiresAt > *b.ExpiresAt:
			return 1
		default:
			return 0
		}
	})
}

func codexUsageJSON(ctx context.Context, transport http.RoundTripper, address string, auth codexUsageCredentials) (json.RawMessage, string) {
	return requestUsageJSON(ctx, codexUsageTransport(transport), address, codexUsageHeaders(auth), nil)
}

func codexUsageTransport(transport http.RoundTripper) http.RoundTripper {
	if transport != nil {
		return transport
	}
	return defaultCodexUsageTransport
}

func codexUsageHeaders(auth codexUsageCredentials) http.Header {
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+auth.AccessToken)
	headers.Set("User-Agent", "codex-cli")
	headers.Set("OpenAI-Beta", "codex-1")
	headers.Set("originator", "Codex Desktop")
	if auth.AccountID != "" {
		headers.Set("ChatGPT-Account-Id", auth.AccountID)
	}
	return headers
}

func requestUsageJSON(ctx context.Context, transport http.RoundTripper, address string, headers http.Header, body io.Reader, authErrorStatuses ...int) (json.RawMessage, string) {
	return requestUsageJSONWithin(ctx, transport, address, headers, body, 10*time.Second, authErrorStatuses...)
}

func requestUsageJSONWithin(ctx context.Context, transport http.RoundTripper, address string, headers http.Header, body io.Reader, timeout time.Duration, authErrorStatuses ...int) (json.RawMessage, string) {
	client := http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
	}
	request, err := http.NewRequestWithContext(ctx, method, address, body)
	if err != nil {
		return nil, "request-failed"
	}
	request.Header = headers.Clone()
	response, err := client.Do(request)
	if err != nil {
		return nil, "request-failed"
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden || slices.Contains(authErrorStatuses, response.StatusCode) {
		return nil, "auth-expired"
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, "request-failed"
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil || !json.Valid(raw) {
		return nil, "request-failed"
	}
	return raw, ""
}

func consumeCodexCredit(ctx context.Context, transport http.RoundTripper, auth codexUsageCredentials, request, credit string) (string, error) {
	data := map[string]string{"redeem_request_id": request, "credit_type": "usage_limit"}
	if credit != "" {
		data["credit_id"] = credit
	}
	body, err := json.Marshal(data)
	if err != nil {
		return "", err
	}
	headers := codexUsageHeaders(auth)
	headers.Set("Content-Type", "application/json")
	raw, problem := requestUsageJSONWithin(ctx, codexUsageTransport(transport), codexResetCreditsURL+"/consume", headers, bytes.NewReader(body), 30*time.Second)
	switch problem {
	case "auth-expired":
		return "", errors.New("登录凭据已过期，运行一次 codex 刷新后再试")
	case "request-failed":
		return "", errors.New("没有连上 Codex 的服务，可以重试，同一次使用不会重复扣卡")
	}
	var result struct{ Code string }
	if err := json.Unmarshal(raw, &result); err == nil {
		switch result.Code {
		case "reset":
			return "reset", nil
		case "nothing_to_reset":
			return "nothing-to-reset", nil
		case "no_credit":
			return "no-credit", nil
		case "already_redeemed":
			return "already-used", nil
		}
	}
	return "", errors.New("Codex 返回了无法识别的用卡结果")
}

func codexHTTPWindow(raw json.RawMessage, fallback string) *usageWindow {
	var fields struct {
		UsedPercent *float64 `json:"used_percent"`
		Seconds     *float64 `json:"limit_window_seconds"`
		ResetAt     *int64   `json:"reset_at"`
	}
	if json.Unmarshal(raw, &fields) != nil {
		return nil
	}
	window := codexQuotaWindow{UsedPercent: fields.UsedPercent, ResetsAt: fields.ResetAt}
	if fields.Seconds != nil && *fields.Seconds != 0 {
		window.WindowDurationMins = new(math.Ceil(*fields.Seconds / 60))
	}
	return window.usage(fallback)
}

func readCodexUsage(ctx context.Context, transport http.RoundTripper, auth codexUsageCredentials, at int64) agentUsage {
	reading := agentUsage{Agent: "codex", Account: "default", Status: "ok", Windows: []usageWindow{}, UpdatedAt: at}
	raw, problem := codexUsageJSON(ctx, transport, codexUsageURL, auth)
	if problem != "" {
		reading.Status, reading.Error = "error", &problem
		return reading
	}
	var body struct {
		Plan       *string `json:"plan_type"`
		RateLimits struct {
			Primary   json.RawMessage `json:"primary_window"`
			Secondary json.RawMessage `json:"secondary_window"`
		} `json:"rate_limit"`
		ResetCredits json.RawMessage `json:"rate_limit_reset_credits"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		reading.Status, reading.Error = "error", new("request-failed")
		return reading
	}
	for _, window := range []*usageWindow{codexHTTPWindow(body.RateLimits.Primary, "session"), codexHTTPWindow(body.RateLimits.Secondary, "weekly")} {
		if window != nil {
			reading.Windows = append(reading.Windows, *window)
		}
	}
	reading.Plan = body.Plan
	reading.ResetCredits = parseCodexResetCredits(body.ResetCredits)
	if reading.ResetCredits == nil || reading.ResetCredits.Available > 0 && len(reading.ResetCredits.Credits) == 0 {
		if raw, problem := codexUsageJSON(ctx, transport, codexResetCreditsURL, auth); problem == "" {
			if supplemental := parseCodexResetCredits(raw); supplemental != nil {
				reading.ResetCredits = supplemental
			}
		}
	}
	return reading
}
