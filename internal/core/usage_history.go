package core

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"time"

	"helico/internal/store"
)

type usageTotals struct {
	Requests     int      `json:"requests"`
	Input        int64    `json:"input"`
	Output       int64    `json:"output"`
	CacheRead    int64    `json:"cacheRead"`
	CacheWrite   int64    `json:"cacheWrite"`
	CostUSD      *float64 `json:"costUsd"`
	ReportedUSD  *float64 `json:"reportedUsd"`
	EstimatedUSD *float64 `json:"estimatedUsd"`
	Priced       int      `json:"priced"`
}

type usageDay struct {
	usageTotals
	Day string `json:"day"`
}

type usageModelGroup struct {
	usageTotals
	Agent string  `json:"agent"`
	Model *string `json:"model"`
}

type usageAccountGroup struct {
	usageTotals
	Agent    string  `json:"agent"`
	Account  *string `json:"account"`
	Identity *string `json:"identity"`
}

type usageSessionGroup struct {
	usageTotals
	Agent   string  `json:"agent"`
	Session *string `json:"session"`
	CWD     *string `json:"cwd"`
	At      int64   `json:"at"`
}

type usageHistory struct {
	Totals      usageTotals         `json:"totals"`
	Unallocated usageTotals         `json:"unallocated"`
	Days        []usageDay          `json:"days"`
	Models      []usageModelGroup   `json:"models"`
	Accounts    []usageAccountGroup `json:"accounts"`
	Sessions    []usageSessionGroup `json:"sessions"`
	Scan        usageScanStatus     `json:"scan"`
}

func (s *Server) usageHistory(ctx context.Context, params json.RawMessage, now time.Time) (usageHistory, error) {
	var issues taskParamIssues
	fields := issues.params(params)
	if err := issues.err(); err != nil {
		return usageHistory{}, err
	}
	daysCount := int(issues.integer(fields["range"], []any{"range"}, 1, 90))
	var location *time.Location
	zonePath := []any{"timeZone"}
	if zone := issues.text(fields["timeZone"], zonePath, 0, 0, false); zone != nil {
		location = loadClientTimeZone(*zone)
		if location == nil {
			issues = append(issues, taskParamIssue{Code: "custom", Path: zonePath, Message: "Invalid input"})
		}
	}
	var agent, source string
	if raw := fields["agent"]; raw != nil {
		agent = issues.enum(raw, []any{"agent"}, agentKinds)
	}
	var account, identity, model *string
	for _, field := range []struct {
		name  string
		value **string
	}{{"account", &account}, {"identity", &identity}, {"model", &model}} {
		if raw := fields[field.name]; raw != nil && string(raw) != "null" {
			*field.value = issues.text(raw, []any{field.name}, 0, 0, false)
		}
	}
	if raw := fields["source"]; raw != nil {
		source = issues.enum(raw, []any{"source"}, []string{"helico", "external"})
	}
	if err := issues.err(); err != nil {
		return usageHistory{}, err
	}
	today := now.In(location)
	start := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1-daysCount)
	events, err := s.db.UsageEvents(ctx, now.Add(-time.Duration(daysCount+2)*24*time.Hour).UnixMilli())
	if err != nil {
		return usageHistory{}, err
	}
	result := usageHistory{Days: make([]usageDay, daysCount), Models: []usageModelGroup{}, Accounts: []usageAccountGroup{},
		Sessions: []usageSessionGroup{}, Scan: s.usageScanStatus()}
	days := make(map[string]int, daysCount)
	for i := range result.Days {
		day := start.AddDate(0, 0, i).Format("2006-01-02")
		result.Days[i].Day, days[day] = day, i
	}
	models, accounts, sessions := make(map[string]int), make(map[string]int), make(map[string]int)
	for _, event := range canonicalUsageEvents(events) {
		day := time.UnixMilli(event.At).In(location).Format("2006-01-02")
		index, inRange := days[day]
		if !inRange || agent != "" && event.Agent != agent || source != "" && event.Source != source ||
			fields["account"] != nil && !sameText(account, event.Account) ||
			fields["identity"] != nil && !sameText(identity, event.Identity) ||
			fields["model"] != nil && !sameText(model, event.Model) {
			continue
		}
		if event.Precision == "session" {
			result.Unallocated.add(event)
			continue
		}
		result.Totals.add(event)
		result.Days[index].add(event)
		modelKey := string(encodeJSON([]any{event.Agent, event.Model}))
		if _, exists := models[modelKey]; !exists {
			models[modelKey] = len(result.Models)
			result.Models = append(result.Models, usageModelGroup{Agent: event.Agent, Model: event.Model})
		}
		result.Models[models[modelKey]].add(event)
		accountKey := string(encodeJSON([]any{event.Agent, event.Account, event.Identity}))
		if _, exists := accounts[accountKey]; !exists {
			accounts[accountKey] = len(result.Accounts)
			result.Accounts = append(result.Accounts, usageAccountGroup{Agent: event.Agent, Account: event.Account, Identity: event.Identity})
		}
		result.Accounts[accounts[accountKey]].add(event)
		sessionKey := string(encodeJSON([]any{event.Agent, event.Session}))
		if _, exists := sessions[sessionKey]; !exists {
			sessions[sessionKey] = len(result.Sessions)
			result.Sessions = append(result.Sessions, usageSessionGroup{Agent: event.Agent, Session: event.Session, CWD: event.CWD, At: event.At})
		}
		session := &result.Sessions[sessions[sessionKey]]
		session.add(event)
		session.At = max(session.At, event.At)
	}
	slices.SortStableFunc(result.Models, func(a, b usageModelGroup) int { return cmp.Compare(b.Input+b.Output, a.Input+a.Output) })
	slices.SortStableFunc(result.Accounts, func(a, b usageAccountGroup) int { return cmp.Compare(b.Input+b.Output, a.Input+a.Output) })
	slices.SortStableFunc(result.Sessions, func(a, b usageSessionGroup) int { return cmp.Compare(b.At, a.At) })
	result.Sessions = result.Sessions[:min(100, len(result.Sessions))]
	return result, nil
}

func (totals *usageTotals) add(event store.UsageEvent) {
	totals.Requests++
	totals.Input += event.Input
	totals.Output += event.Output
	if event.CacheRead != nil {
		totals.CacheRead += *event.CacheRead
	}
	if event.CacheWrite != nil {
		totals.CacheWrite += *event.CacheWrite
	}
	if event.CostUSD == nil {
		return
	}
	totals.Priced++
	addUsageCost(&totals.CostUSD, *event.CostUSD)
	switch derefText(event.CostKind) {
	case "reported":
		addUsageCost(&totals.ReportedUSD, *event.CostUSD)
	case "estimated":
		addUsageCost(&totals.EstimatedUSD, *event.CostUSD)
	}
}

func addUsageCost(total **float64, value float64) {
	if *total == nil {
		*total = new(value)
	} else {
		**total += value
	}
}

func canonicalUsageEvents(input []store.UsageEvent) []store.UsageEvent {
	canonical := make(map[string]int, len(input))
	events := make([]store.UsageEvent, 0, len(input))
	for _, event := range input {
		key := event.Agent + "/" + event.ID
		index, exists := canonical[key]
		if !exists {
			canonical[key] = len(events)
			events = append(events, event)
			continue
		}
		previous := events[index]
		owner, measured := previous, previous
		if previous.Account == nil && event.Account != nil {
			owner = event
		}
		if event.Input+event.Output > previous.Input+previous.Output {
			measured = event
		}
		model := owner.Model
		owner.UsageModelTokens, owner.CostKind = measured.UsageModelTokens, measured.CostKind
		if measured.Model == nil {
			owner.Model = model
		}
		events[index] = owner
	}
	native, live := make(map[string][]int), make(map[string][]int)
	for index, event := range events {
		if event.Session == nil {
			continue
		}
		scope := string(encodeJSON([]any{event.Agent, event.Session}))
		switch event.Origin {
		case "transcript", "cursor":
			native[scope] = append(native[scope], index)
		case "live":
			key := string(encodeJSON([]any{event.Agent, event.Session, event.Turn}))
			live[key] = append(live[key], index)
		}
	}
	for _, group := range native {
		slices.SortStableFunc(group, func(a, b int) int { return cmp.Compare(events[a].At, events[b].At) })
	}
	suppressed := make(map[int]bool)
	for _, group := range live {
		first := events[group[0]]
		start := first.At
		if first.StartedAt != nil {
			start = *first.StartedAt
		}
		candidates := native[string(encodeJSON([]any{first.Agent, first.Session}))]
		low, _ := slices.BinarySearchFunc(candidates, start, func(index int, at int64) int { return cmp.Compare(events[index].At, at) })
		var matching []int
		var measured, reported int64
		for _, index := range candidates[low:] {
			event := events[index]
			if event.At > first.At+2000 {
				break
			}
			if event.Precision != "session" {
				matching = append(matching, index)
				measured += event.Input + event.Output
			}
		}
		if len(matching) == 0 {
			continue
		}
		for _, index := range group {
			reported += events[index].Input + events[index].Output
		}
		if measured >= reported {
			matching = group
		}
		for _, index := range matching {
			suppressed[index] = true
		}
	}
	result := make([]store.UsageEvent, 0, len(events)-len(suppressed))
	for index, event := range events {
		if !suppressed[index] {
			result = append(result, event)
		}
	}
	return result
}
