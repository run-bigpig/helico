package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"helico/internal/protocol"
)

const providerRequestTimeout = 30 * time.Second

var providerHTTPClient = &http.Client{
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return errors.New("接口返回了重定向") },
}

type providerRequestTarget struct {
	Wire string
	Base string
	Auth string
}

type providerRequestResult struct {
	Wire    string  `json:"wire"`
	OK      bool    `json:"ok"`
	Status  *int    `json:"status"`
	Message *string `json:"message"`
}

type modelProviderCheck struct {
	providerRequestResult
	Model     string `json:"model"`
	LatencyMS int64  `json:"latencyMs"`
}

type modelProviderProbe struct {
	OK     bool                 `json:"ok"`
	Checks []modelProviderCheck `json:"checks"`
	At     int64                `json:"at"`
}

type listedProviderModels struct {
	providerRequestResult
	Count  int `json:"count"`
	models []providerModel
}

type modelProviderModels struct {
	Models    []providerModel        `json:"models"`
	Endpoints []listedProviderModels `json:"endpoints"`
}

func anthropicProviderBase(address string) string {
	return strings.TrimSuffix(strings.TrimSuffix(strings.TrimRight(address, "/"), "/v1/messages"), "/v1")
}

func providerRequestTargets(endpoints providerEndpoints) []providerRequestTarget {
	var targets []providerRequestTarget
	if endpoint := endpoints.Anthropic; endpoint != nil {
		targets = append(targets, providerRequestTarget{"anthropic", anthropicProviderBase(endpoint.BaseURL) + "/v1", endpoint.Auth})
	}
	if endpoint := endpoints.OpenAI; endpoint != nil {
		if endpoint.ResponsesURL != nil {
			targets = append(targets, providerRequestTarget{"openai-responses", strings.TrimRight(*endpoint.ResponsesURL, "/"), "auth_token"})
		}
		if endpoint.ChatURL != nil {
			targets = append(targets, providerRequestTarget{"openai-chat", strings.TrimRight(*endpoint.ChatURL, "/"), "auth_token"})
		}
	}
	return targets
}

func providerFailure(text, key string) *string {
	message := strings.TrimSpace(text)
	var response struct {
		Error   json.RawMessage
		Message string
	}
	if json.Unmarshal([]byte(message), &response) == nil {
		var nested struct{ Message string }
		var plain string
		switch {
		case json.Unmarshal(response.Error, &plain) == nil && strings.TrimSpace(plain) != "":
			message = strings.TrimSpace(plain)
		case json.Unmarshal(response.Error, &nested) == nil && strings.TrimSpace(nested.Message) != "":
			message = strings.TrimSpace(nested.Message)
		case strings.TrimSpace(response.Message) != "":
			message = strings.TrimSpace(response.Message)
		}
	}
	if key != "" {
		message = strings.ReplaceAll(message, key, "***")
	}
	units := utf16.Encode([]rune(message))
	if len(units) > 300 {
		message = string(utf16.Decode(units[:300])) + "…"
	}
	return &message
}

func callProvider(ctx context.Context, target providerRequestTarget, address, key string, headers map[string]string, body any) (providerRequestResult, []byte) {
	result := providerRequestResult{Wire: target.Wire}
	timeout := providerRequestTimeout
	if deadline, ok := ctx.Deadline(); ok {
		timeout = time.Until(deadline).Round(time.Second)
	}
	method := http.MethodGet
	var reader io.Reader
	if body != nil {
		method, reader = http.MethodPost, bytes.NewReader(encodeJSON(body))
	}
	req, err := http.NewRequestWithContext(ctx, method, address, reader)
	if err != nil {
		result.Message = providerFailure(err.Error(), key)
		return result, nil
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if target.Auth == "api_key" {
		req.Header.Set("X-API-Key", key)
	} else {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if target.Wire == "anthropic" {
		req.Header.Set("Anthropic-Version", "2023-06-01")
	}
	response, err := providerHTTPClient.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			result.Message = providerFailure(strconv.FormatInt(int64(timeout/time.Second), 10)+" 秒内没有回应", key)
		} else {
			result.Message = providerFailure("连不上 "+req.URL.Host+"："+err.Error(), key)
		}
		return result, nil
	}
	defer response.Body.Close()
	result.Status = &response.StatusCode
	const limit = 4 * 1024 * 1024
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		result.Message = providerFailure("读回应失败："+err.Error(), key)
	} else if len(data) > limit {
		result.Message = providerFailure("回应太大", key)
	} else if response.StatusCode < 200 || response.StatusCode >= 300 {
		message := strings.TrimSpace(string(data))
		if message == "" {
			message = http.StatusText(response.StatusCode)
		}
		result.Message = providerFailure(message, key)
	} else {
		result.OK = true
	}
	return result, data
}

func probeModelProvider(ctx context.Context, provider modelProviderView, key string) modelProviderProbe {
	targets := providerRequestTargets(provider.providerEndpoints)
	models := []string{*provider.DefaultModel}
	if provider.SmallJobs == "provider" && *provider.SmallModel != *provider.DefaultModel {
		models = append(models, *provider.SmallModel)
	}
	checks := make([]modelProviderCheck, 0, len(targets)*len(models))
	allPassed := len(targets) != 0
asking:
	for _, target := range targets {
		for _, model := range models {
			started := time.Now()
			requestCtx, cancel := context.WithTimeout(ctx, providerRequestTimeout)
			result, data := requestProviderPrompt(requestCtx, target, key, model, "Reply with: ok", provider.Headers, 16)
			cancel()
			if _, err := object(data); result.OK && err != nil {
				result.OK, result.Message = false, providerFailure("回应不是 JSON："+string(data), key)
			}
			checks = append(checks, modelProviderCheck{result, model, time.Since(started).Milliseconds()})
			allPassed = allPassed && result.OK
			if !result.OK {
				if result.Status == nil {
					break
				}
				if *result.Status == 401 || *result.Status == 403 || *result.Status == 429 {
					break asking
				}
			}
		}
	}
	return modelProviderProbe{allPassed, checks, time.Now().UnixMilli()}
}

func requestProviderPrompt(ctx context.Context, target providerRequestTarget, key, model, prompt string, headers map[string]string, maxTokens int) (providerRequestResult, []byte) {
	address := target.Base + "/messages"
	body := map[string]any{"model": model, "max_tokens": maxTokens, "messages": []map[string]string{{"role": "user", "content": prompt}}}
	switch target.Wire {
	case "openai-chat":
		address = target.Base + "/chat/completions"
	case "openai-responses":
		address = target.Base + "/responses"
		body = map[string]any{"model": model, "input": prompt, "max_output_tokens": maxTokens, "store": false}
	}
	return callProvider(ctx, target, address, key, headers, body)
}

func (s *Server) fetchModelProviderModels(ctx context.Context, input modelProviderInput) (modelProviderModels, error) {
	endpoints, err := normalizedProviderEndpoints(input.Preset, input.providerEndpoints)
	if err != nil {
		return modelProviderModels{}, err
	}
	var saved modelProviderView
	var key string
	if input.ID != nil {
		saved, key, err = s.resolveModelProvider(*input.ID)
		if err != nil {
			return modelProviderModels{}, err
		}
	}
	if input.APIKey != nil {
		key = *input.APIKey
	} else if key == "" {
		return modelProviderModels{}, protocol.Reject("model-provider-key-missing", "还没有填 API Key")
	} else if !slices.Equal(providerAddresses(saved.providerEndpoints), providerAddresses(endpoints)) {
		return modelProviderModels{}, protocol.Reject("model-provider-key-missing", "换了接口地址，要重新填 API Key")
	}
	headers := input.Headers
	if headers == nil {
		headers = saved.Headers
	}
	seen := make(map[string]bool)
	var targets []providerRequestTarget
	for _, target := range providerRequestTargets(endpoints) {
		if !seen[target.Base] {
			seen[target.Base] = true
			targets = append(targets, target)
		}
	}
	result := modelProviderModels{Models: []providerModel{}, Endpoints: make([]listedProviderModels, len(targets))}
	var waiting sync.WaitGroup
	for index, target := range targets {
		waiting.Go(func() { result.Endpoints[index] = listProviderModels(ctx, target, key, headers) })
	}
	waiting.Wait()
	positions := make(map[string]int)
	for _, endpoint := range result.Endpoints {
		for _, model := range endpoint.models {
			index, exists := positions[model.ID]
			if !exists {
				positions[model.ID] = len(result.Models)
				result.Models = append(result.Models, model)
				continue
			}
			known := &result.Models[index]
			if known.Label == nil {
				known.Label = model.Label
			}
			if known.ContextWindow == nil {
				known.ContextWindow = model.ContextWindow
			}
			if known.MaxOutput == nil {
				known.MaxOutput = model.MaxOutput
			}
			if model.Images != nil {
				known.Images = model.Images
			}
		}
	}
	return result, nil
}

func listProviderModels(parent context.Context, target providerRequestTarget, key string, headers map[string]string) listedProviderModels {
	ctx, cancel := context.WithTimeout(parent, providerRequestTimeout)
	defer cancel()
	var listed listedProviderModels
	var models []providerModel
	var after string
	cursors := make(map[string]bool)
	for range 10 {
		address := target.Base + "/models"
		if target.Wire == "anthropic" {
			query := url.Values{"limit": {"1000"}}
			if after != "" {
				query.Set("after_id", after)
			}
			address += "?" + query.Encode()
		}
		result, data := callProvider(ctx, target, address, key, headers, nil)
		listed.providerRequestResult = result
		if !result.OK {
			return listed
		}
		var page struct {
			Data    []json.RawMessage `json:"data"`
			Models  []json.RawMessage `json:"models"`
			HasMore bool              `json:"has_more"`
			LastID  string            `json:"last_id"`
		}
		if json.Unmarshal(data, &page) != nil || page.Data == nil && page.Models == nil {
			listed.OK, listed.Message = false, providerFailure("回应里没有模型列表："+string(data), key)
			return listed
		}
		items := page.Data
		if items == nil {
			items = page.Models
		}
		for _, item := range items {
			if model, found := parseListedProviderModel(item, target.Wire, key); found {
				models = append(models, model)
				if len(models) == 2000 {
					break
				}
			}
		}
		if target.Wire != "anthropic" || !page.HasMore || page.LastID == "" || cursors[page.LastID] || len(models) == 2000 {
			break
		}
		after = page.LastID
		cursors[after] = true
	}
	listed.models, listed.Count = models, len(models)
	return listed
}

func parseListedProviderModel(raw json.RawMessage, wire, key string) (providerModel, bool) {
	var value struct {
		ID           string         `json:"id"`
		Name         string         `json:"name"`
		DisplayName  string         `json:"display_name"`
		Inputs       []string       `json:"input_modalities"`
		TopProvider  map[string]any `json:"top_provider"`
		Architecture struct {
			Inputs []string `json:"input_modalities"`
		} `json:"architecture"`
		Modalities struct {
			Inputs []string `json:"input"`
		} `json:"modalities"`
	}
	var fields map[string]any
	if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(raw, &value) != nil {
		return providerModel{}, false
	}
	id := strings.TrimSpace(value.ID)
	if id == "" || textLength(id) > 200 || key != "" && strings.Contains(id, key) {
		return providerModel{}, false
	}
	model := providerModel{ID: id, Efforts: []string{}}
	for _, name := range []string{value.DisplayName, value.Name} {
		if label := strings.TrimSpace(name); label != "" && label != id {
			if key != "" {
				label = strings.ReplaceAll(label, key, "***")
			}
			units := utf16.Encode([]rune(label))
			limited := string(utf16.Decode(units[:min(200, len(units))]))
			model.Label = &limited
			break
		}
	}
	model.ContextWindow = providerTokenLimit(fields, "context_length", "context_window", "max_model_len", "max_input_tokens", "max_context_length", "inputTokenLimit")
	if model.ContextWindow == nil {
		model.ContextWindow = providerTokenLimit(value.TopProvider, "context_length")
	}
	model.MaxOutput = providerTokenLimit(fields, "max_completion_tokens", "max_output_tokens", "outputTokenLimit")
	if model.MaxOutput == nil {
		model.MaxOutput = providerTokenLimit(value.TopProvider, "max_completion_tokens")
	}
	if model.MaxOutput == nil && wire == "anthropic" {
		model.MaxOutput = providerTokenLimit(fields, "max_tokens")
	}
	for _, inputs := range [][]string{value.Architecture.Inputs, value.Inputs, value.Modalities.Inputs} {
		if inputs != nil {
			if slices.Contains(inputs, "image") {
				images := true
				model.Images = &images
			}
			break
		}
	}
	return model, true
}

func providerTokenLimit(fields map[string]any, names ...string) *int {
	const safeInteger = 1<<53 - 1
	for _, name := range names {
		var number int64
		switch raw := fields[name].(type) {
		case float64:
			if raw > 0 && raw <= safeInteger && raw == float64(int64(raw)) {
				number = int64(raw)
			}
		case string:
			number, _ = strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		}
		if number > 0 && number <= safeInteger && int64(int(number)) == number {
			limit := int(number)
			return &limit
		}
	}
	return nil
}
