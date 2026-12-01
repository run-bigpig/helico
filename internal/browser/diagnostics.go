package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/google/uuid"
	"helico/internal/protocol"
)

const diagnosticLimit = 100

var (
	diagnosticSecret = regexp.MustCompile(`(?i)authorization|cookie|token|password|passwd|secret|api[-_]?key|csrf`)
	formSecret       = regexp.MustCompile(`(?i)((?:password|passwd|secret|token|api[_-]?key|csrf)[\w-]*=)[^&\s]*`)
)

type consoleMessage struct {
	Level string `json:"level"`
	Text  string `json:"text"`
	At    int64  `json:"at"`
}

type networkSummary struct {
	ID           string  `json:"id"`
	Method       string  `json:"method"`
	URL          string  `json:"url"`
	ResourceType string  `json:"resourceType"`
	Status       *int64  `json:"status"`
	StatusText   string  `json:"statusText"`
	StartedAt    int64   `json:"startedAt"`
	Duration     *int64  `json:"durationMs"`
	Failure      *string `json:"failure"`
}

type networkEntry struct {
	networkSummary
	cdpID    network.RequestID
	request  map[string]string
	response map[string]string
	mime     string
	post     bool
	length   float64
}

type browserDiagnostics struct {
	mu         sync.Mutex
	start      int64
	loader     cdp.LoaderID
	messages   []consoleMessage
	exceptions []consoleMessage
	network    []networkEntry
}

type consoleReport struct {
	Messages       []consoleMessage    `json:"messages"`
	Errors         []string            `json:"errors"`
	FailedRequests []map[string]string `json:"failedRequests"`
	Network        []networkSummary    `json:"network"`
	Request        *requestDetail      `json:"request,omitempty"`
}

type requestDetail struct {
	ID              string            `json:"id"`
	RequestHeaders  map[string]string `json:"requestHeaders"`
	RequestBody     *string           `json:"requestBody"`
	ResponseHeaders map[string]string `json:"responseHeaders"`
	ResponseBody    *string           `json:"responseBody"`
	BodyNote        *string           `json:"bodyNote"`
}

func (diagnostics *browserDiagnostics) observe(event any, frame cdp.FrameID) {
	now := time.Now().UnixMilli()
	diagnostics.mu.Lock()
	defer diagnostics.mu.Unlock()
	switch event := event.(type) {
	case *page.EventFrameNavigated:
		if event.Frame != nil && event.Frame.ParentID == "" && diagnostics.loader != event.Frame.LoaderID {
			diagnostics.loader, diagnostics.start = event.Frame.LoaderID, now
		}
	case *runtime.EventConsoleAPICalled:
		parts := make([]string, 0, len(event.Args))
		for _, arg := range event.Args {
			if arg == nil || len(parts) >= 20 {
				continue
			}
			value := arg.Description
			if len(arg.Value) > 0 && json.Unmarshal(arg.Value, &value) != nil {
				value = string(arg.Value)
			}
			parts = append(parts, protocol.ClipText(value, 4000))
		}
		level := string(event.Type)
		if level == "warning" {
			level = "warn"
		}
		diagnostics.messages = keepLatest(diagnostics.messages, consoleMessage{protocol.ClipText(level, 20), protocol.ClipText(strings.Join(parts, " "), 4000), now})
	case *runtime.EventExceptionThrown:
		if details := event.ExceptionDetails; details != nil {
			message := details.Text
			if details.Exception != nil && details.Exception.Description != "" {
				message = details.Exception.Description
			}
			diagnostics.exceptions = keepLatest(diagnostics.exceptions, consoleMessage{"error", protocol.ClipText(message, 4000), now})
		}
	case *network.EventRequestWillBeSent:
		if event.Request == nil {
			return
		}
		if event.Type == network.ResourceTypeDocument && event.FrameID == frame && event.LoaderID != diagnostics.loader {
			diagnostics.loader, diagnostics.start = event.LoaderID, now
		}
		if previous := diagnostics.findNetwork(event.RequestID); previous != nil && event.RedirectResponse != nil {
			diagnostics.responseReceived(previous, event.RedirectResponse)
			previous.Duration = new(max(0, now-previous.StartedAt))
		}
		diagnostics.network = keepLatest(diagnostics.network, networkEntry{
			networkSummary: networkSummary{ID: uuid.NewString(), Method: protocol.ClipText(event.Request.Method, 20), URL: diagnosticURL(event.Request.URL),
				ResourceType: protocol.ClipText(strings.ToLower(string(event.Type)), 50), StartedAt: now},
			cdpID: event.RequestID, request: diagnosticHeaders(event.Request.Headers), post: event.Request.HasPostData,
		})
	case *network.EventResponseReceived:
		if row := diagnostics.findNetwork(event.RequestID); row != nil && event.Response != nil {
			diagnostics.responseReceived(row, event.Response)
		}
	case *network.EventLoadingFinished:
		if row := diagnostics.findNetwork(event.RequestID); row != nil {
			row.Duration, row.length = new(max(0, now-row.StartedAt)), event.EncodedBodyLength
		}
	case *network.EventLoadingFailed:
		if row := diagnostics.findNetwork(event.RequestID); row != nil {
			row.Duration, row.Failure = new(max(0, now-row.StartedAt)), new(protocol.ClipText(event.ErrorText, 500))
		}
	}
}

func keepLatest[T any](items []T, item T) []T {
	if len(items) >= diagnosticLimit {
		items = items[1:]
	}
	return append(items, item)
}

func (diagnostics *browserDiagnostics) findNetwork(id network.RequestID) *networkEntry {
	for i := len(diagnostics.network) - 1; i >= 0; i-- {
		if diagnostics.network[i].cdpID == id {
			return &diagnostics.network[i]
		}
	}
	return nil
}

func (diagnostics *browserDiagnostics) responseReceived(row *networkEntry, response *network.Response) {
	row.Status, row.StatusText = &response.Status, protocol.ClipText(response.StatusText, 200)
	row.mime, row.response = response.MimeType, diagnosticHeaders(response.Headers)
}

func diagnosticURL(raw string) string {
	address, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	address.User = nil
	query := address.Query()
	for key := range query {
		if diagnosticSecret.MatchString(key) {
			query.Set(key, "[redacted]")
		}
	}
	address.RawQuery = query.Encode()
	return protocol.ClipText(address.String(), 4096)
}

func diagnosticHeaders(headers network.Headers) map[string]string {
	clean := make(map[string]string)
	for key, value := range headers {
		if len(clean) == 50 {
			break
		}
		if diagnosticSecret.MatchString(key) {
			clean[key] = "[redacted]"
		} else {
			clean[key] = protocol.ClipText(fmt.Sprint(value), 2000)
		}
	}
	return clean
}

func diagnosticBody(body []byte, maxRunes int) string {
	var parsed any
	if json.Unmarshal(body, &parsed) == nil {
		clean, _ := json.MarshalIndent(redactJSON(parsed, 0), "", "  ")
		return protocol.ClipText(string(clean), maxRunes)
	}
	return protocol.ClipText(formSecret.ReplaceAllString(string(body), "${1}[redacted]"), maxRunes)
}

func redactJSON(value any, depth int) any {
	if depth > 12 {
		return "[truncated]"
	}
	switch value := value.(type) {
	case []any:
		for i := range value[:min(200, len(value))] {
			value[i] = redactJSON(value[i], depth+1)
		}
		return value[:min(200, len(value))]
	case map[string]any:
		for key, item := range value {
			if diagnosticSecret.MatchString(key) {
				value[key] = "[redacted]"
			} else {
				value[key] = redactJSON(item, depth+1)
			}
		}
		return value
	default:
		return value
	}
}

func (tab *Tab) console(ctx context.Context, sinceNavigation bool, requestID string) (consoleReport, error) {
	report := consoleReport{Messages: []consoleMessage{}, Errors: []string{}, FailedRequests: []map[string]string{}, Network: []networkSummary{}}
	diagnostics := &tab.diagnostics
	diagnostics.mu.Lock()
	start := int64(0)
	if sinceNavigation {
		start = diagnostics.start
	}
	for _, message := range diagnostics.messages {
		if message.At >= start {
			report.Messages = append(report.Messages, message)
		}
	}
	for _, problem := range diagnostics.exceptions {
		if problem.At >= start {
			report.Errors = append(report.Errors, problem.Text)
		}
	}
	for _, row := range diagnostics.network {
		if row.StartedAt >= start {
			report.Network = append(report.Network, row.networkSummary)
			if row.Failure != nil {
				report.FailedRequests = append(report.FailedRequests, map[string]string{"method": row.Method, "url": row.URL, "failure": *row.Failure})
			}
		}
	}
	var detail *networkEntry
	if requestID != "" {
		index := slices.IndexFunc(diagnostics.network, func(row networkEntry) bool { return row.ID == requestID })
		if index >= 0 {
			detail = new(diagnostics.network[index])
		}
	}
	diagnostics.mu.Unlock()
	if requestID != "" && detail == nil {
		return report, &HostError{Reason: "browser-request-not-found", Message: "the request is no longer in the diagnostics"}
	}
	if detail != nil {
		data, err := tab.networkDetail(ctx, *detail)
		if err != nil {
			return report, err
		}
		report.Request = &data
	}
	return report, nil
}

func (tab *Tab) networkDetail(ctx context.Context, row networkEntry) (requestDetail, error) {
	return runTab(ctx, tab, func(ctx context.Context, target *chromedp.Target) (requestDetail, error) {
		data := requestDetail{ID: row.ID, RequestHeaders: row.request, ResponseHeaders: row.response}
		if data.ResponseHeaders == nil {
			data.ResponseHeaders = map[string]string{}
		}
		if row.post {
			if request, err := cdp.Call(ctx, target, network.GetRequestPostData, network.GetRequestPostDataParams{RequestID: row.cdpID}); err == nil {
				data.RequestBody = new(diagnosticBody(request.PostData, 8192))
			}
		}
		switch {
		case row.Status == nil || row.Failure != nil:
			data.BodyNote = new("unavailable")
		case row.Duration == nil:
			data.BodyNote = new("pending")
		case row.length > 128<<10:
			data.BodyNote = new("large")
		case !strings.HasPrefix(row.mime, "text/") && !strings.Contains(row.mime, "json") && !strings.Contains(row.mime, "xml") && !strings.Contains(row.mime, "javascript"):
			data.BodyNote = new("binary")
		default:
			body, err := cdp.Call(ctx, target, network.GetResponseBody, network.GetResponseBodyParams{RequestID: row.cdpID})
			if err != nil {
				data.BodyNote = new("unavailable")
			} else {
				data.ResponseBody = new(diagnosticBody(body.Body, 16_384))
				if len(body.Body) > 16_384 {
					data.BodyNote = new("truncated")
				}
			}
		}
		return data, nil
	})
}
