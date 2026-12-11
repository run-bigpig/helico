package feishubot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const apiTimeout = 10 * time.Second

type feishuAPI struct {
	baseURL, appID, secret string
	client                 http.Client
	token                  string
	expires                time.Time
}

type apiResult struct {
	status     int
	code       *int
	retryAfter time.Duration
	messageID  string
	token      string
	expire     int64
}

type privateMessage struct {
	ReceiveID string `json:"receive_id"`
	Type      string `json:"msg_type"`
	Content   string `json:"content"`
	UUID      string `json:"uuid"`
}

func newFeishuAPI(config Config) (feishuAPI, error) {
	base := config.APIBaseURL
	if base == "" {
		base = "https://open.feishu.cn"
	}
	parsed, err := parseURL(base)
	if err != nil || (parsed.Path != "" && parsed.Path != "/") {
		return feishuAPI{}, errors.New("invalid Feishu API origin")
	}
	if parsed.Scheme != "https" {
		ip := net.ParseIP(parsed.Hostname())
		if parsed.Scheme != "http" || (parsed.Hostname() != "localhost" && !ip.IsLoopback()) {
			return feishuAPI{}, errors.New("Feishu API requires HTTPS outside local tests")
		}
	}
	client := http.Client{}
	if config.HTTPClient != nil {
		client = *config.HTTPClient
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client.Jar = nil
	return feishuAPI{baseURL: strings.TrimSuffix(parsed.String(), "/"), appID: config.AppID, secret: config.AppSecret, client: client}, nil
}

func (api *feishuAPI) post(ctx context.Context, path string, token string, body any) apiResult {
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	payload, err := json.Marshal(body)
	if err != nil {
		return apiResult{}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, api.baseURL+path, bytes.NewReader(payload))
	if err != nil {
		return apiResult{}
	}
	request.Header.Set("Content-Type", "application/json; charset=utf-8")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := api.client.Do(request)
	if err != nil {
		return apiResult{}
	}
	defer response.Body.Close()
	result := apiResult{status: response.StatusCode, retryAfter: retryDelay(response.Header)}
	var reply struct {
		Code   *int   `json:"code"`
		Token  string `json:"tenant_access_token"`
		Expire int64  `json:"expire"`
		Data   struct {
			MessageID string `json:"message_id"`
		} `json:"data"`
	}
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err == nil && len(data) <= limit && json.Unmarshal(data, &reply) == nil {
		result.code = reply.Code
		result.messageID = reply.Data.MessageID
		result.token = reply.Token
		result.expire = reply.Expire
	}
	return result
}

func retryDelay(headers http.Header) time.Duration {
	var delay time.Duration
	for _, name := range []string{"Retry-After", "X-Ogw-Ratelimit-Reset"} {
		value := strings.TrimSpace(headers.Get(name))
		if seconds, err := strconv.ParseInt(value, 10, 64); err == nil && seconds >= 0 {
			const maxSeconds = int64(time.Duration(1<<63-1) / time.Second)
			delay = max(delay, time.Duration(min(seconds, maxSeconds))*time.Second)
		} else if name == "Retry-After" {
			if timestamp, err := http.ParseTime(value); err == nil {
				delay = max(delay, time.Until(timestamp))
			}
		}
	}
	return delay
}

func (result apiResult) ok() bool {
	return result.status >= 200 && result.status < 300 && result.code != nil && *result.code == 0
}

func (result apiResult) invalidToken() bool {
	if result.status == http.StatusUnauthorized {
		return true
	}
	if result.code != nil {
		switch *result.code {
		case 99991661, 99991663, 99991665, 99991668:
			return true
		}
	}
	return false
}

func (result apiResult) rateLimited() bool {
	return result.status == http.StatusTooManyRequests ||
		result.code != nil && (*result.code == 230020 || *result.code == 99991400)
}

func (result apiResult) uncertain() bool {
	return result.status == 0 || result.status >= 500 || result.status == http.StatusRequestTimeout ||
		result.status >= 200 && result.status < 300 && (result.code == nil || *result.code == 0) ||
		result.code != nil && *result.code == 230049
}

func (result apiResult) reason(operation string) string {
	if result.status == 0 {
		return operation + ": Feishu request timed out or could not connect"
	}
	if result.code != nil {
		var detail string
		switch *result.code {
		case 230013, 230029, 230053:
			detail = " (recipient cannot receive messages from this bot)"
		case 230027, 230035, 99991672, 99991676:
			detail = " (permission denied)"
		}
		return fmt.Sprintf("%s: Feishu HTTP %d, code %d%s", operation, result.status, *result.code, detail)
	}
	return fmt.Sprintf("%s: Feishu HTTP %d without valid API response code", operation, result.status)
}

func (api *feishuAPI) tenantToken(ctx context.Context) (string, apiResult) {
	if api.token != "" && time.Now().Before(api.expires) {
		return api.token, apiResult{}
	}
	reply := api.post(ctx, "/open-apis/auth/v3/tenant_access_token/internal", "",
		map[string]string{"app_id": api.appID, "app_secret": api.secret})
	if !reply.ok() || reply.token == "" || reply.expire <= 0 {
		return "", reply
	}
	expiry := time.Duration(min(reply.expire, 7200)) * time.Second
	api.token = reply.token
	api.expires = time.Now().Add(expiry - min(5*time.Minute, expiry/10))
	return api.token, reply
}

func (api *feishuAPI) send(ctx context.Context, token string, message privateMessage) apiResult {
	return api.post(ctx, "/open-apis/im/v1/messages?receive_id_type=open_id", token, message)
}
