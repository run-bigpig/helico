package core

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"helico/internal/agenthistory"
	"helico/internal/store"
	"helico/internal/usage"
)

func (s *Server) scanCursorUsage(ctx context.Context, now time.Time) error {
	if now.Sub(s.usageScan.cursorReadAt) < 5*time.Minute {
		return nil
	}
	token := cursorUsageToken(ctx, s.home)
	if token == "" {
		return nil
	}
	var identity *string
	parts := strings.SplitN(token, ".", 3)
	if len(parts) >= 2 {
		if raw, err := base64.RawURLEncoding.DecodeString(parts[1]); err == nil {
			var claims struct{ Email, Sub string }
			if json.Unmarshal(raw, &claims) == nil {
				identity = optionalText(claims.Email)
				if identity == nil && claims.Sub != "" {
					identity = new("cursor:" + usage.Fingerprint([]byte(claims.Sub))[:12])
				}
			}
		}
	}
	headers := http.Header{"Authorization": {"Bearer " + token}, "Content-Type": {"application/json"}, "Connect-Protocol-Version": {"1"}}
	start, end := strconv.FormatInt(now.Add(-92*24*time.Hour).UnixMilli(), 10), strconv.FormatInt(now.UnixMilli(), 10)
	events := []store.UsageEvent{}
	duplicates := make(map[string]int)
	for page := 1; page <= 40; page++ {
		data := encodeJSON(map[string]any{"teamId": 0, "startDate": start, "endDate": end, "page": page, "pageSize": 300})
		raw, problem := requestUsageJSON(ctx, s.agentUsage.transport, cursorDashboardURL+"/GetFilteredUsageEvents", headers, bytes.NewReader(data))
		if problem != "" {
			return errors.New(problem)
		}
		var result struct {
			UsageEventsDisplay    []json.RawMessage
			TotalUsageEventsCount *int
		}
		if json.Unmarshal(raw, &result) != nil || result.UsageEventsDisplay == nil {
			return errors.New("invalid Cursor history page")
		}
		for _, row := range result.UsageEventsDisplay {
			key := string(row)
			if event := parseCursorUsageEvent(row, duplicates[key], identity); event != nil {
				events = append(events, *event)
			}
			duplicates[key]++
		}
		if len(result.UsageEventsDisplay) < 300 || result.TotalUsageEventsCount != nil && len(events) >= *result.TotalUsageEventsCount {
			if err := s.attributeUsageEvents(ctx, events); err != nil {
				return err
			}
			if err := s.db.SaveUsageFile(ctx, "cursor:events", events, false, nil); err != nil {
				return err
			}
			s.usageScan.cursorReadAt = now
			return nil
		}
	}
	return errors.New("Cursor history exceeds pagination limit")
}

func parseCursorUsageEvent(raw json.RawMessage, duplicate int, identity *string) *store.UsageEvent {
	var row struct {
		Timestamp             json.RawMessage
		Model, ConversationID *string
		ID, RequestID         string
		ChargedCents          *float64
		TokenUsage            *struct {
			InputTokens, OutputTokens, CacheReadTokens, CacheWriteTokens *int64
			TotalCents                                                   *float64
		}
	}
	if json.Unmarshal(raw, &row) != nil || row.TokenUsage == nil {
		return nil
	}
	at := cursorBillingTime(row.Timestamp)
	if at == nil {
		return nil
	}
	tokens := row.TokenUsage
	for _, count := range []*int64{tokens.InputTokens, tokens.OutputTokens, tokens.CacheReadTokens, tokens.CacheWriteTokens} {
		if usage.Counted(count) < 0 {
			return nil
		}
	}
	var cost *float64
	if cents := tokens.TotalCents; cents != nil && *cents >= 0 {
		cost = new(*cents / 100)
	} else if row.ChargedCents != nil && *row.ChargedCents >= 0 {
		cost = new(*row.ChargedCents / 100)
	}
	id := agenthistory.FirstText(row.ID, row.RequestID)
	if id == "" {
		var fields agenthistory.Object
		_ = json.Unmarshal(raw, &fields)
		fingerprint := encodeJSON([]any{row.Timestamp, row.ConversationID, row.Model, fields["tokenUsage"]})
		id = usage.Fingerprint(append(fingerprint, "/"+strconv.Itoa(duplicate)...))
	}
	owner := "unknown"
	if identity != nil {
		owner = *identity
	}
	event := &store.UsageEvent{
		Agent: "cursor", ID: owner + "/" + id, At: *at, Session: row.ConversationID,
		Source: "external", Origin: "cursor", Precision: "request", Account: new("default"), Identity: identity,
		UsageModelTokens: store.UsageModelTokens{
			Model: row.Model, Input: usage.Counted(tokens.InputTokens) + usage.Counted(tokens.CacheReadTokens) + usage.Counted(tokens.CacheWriteTokens),
			Output: usage.Counted(tokens.OutputTokens), CacheRead: tokens.CacheReadTokens, CacheWrite: tokens.CacheWriteTokens,
			CacheWrite1h: new(int64(0)), CostUSD: cost,
		},
	}
	usage.ApplyPrice(event)
	return event
}
