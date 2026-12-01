package core

import (
	"cmp"
	"context"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"time"

	"helico/internal/store"
	"helico/internal/usage"
)

const dashboardHistoryDays = 371

type dashboardDay struct {
	Day           string `json:"day"`
	Runs          int    `json:"runs"`
	Accepted      int    `json:"accepted"`
	Turns         int    `json:"turns"`
	RunTokens     int64  `json:"runTokens"`
	TurnTokens    int64  `json:"turnTokens"`
	QuickTokens   *int64 `json:"quickTokens,omitempty"`
	QuickRequests int    `json:"quickRequests,omitempty"`
}

type dashboardTotals struct {
	Runs             int      `json:"runs"`
	Decided          int      `json:"decided"`
	Accepted         int      `json:"accepted"`
	Turns            int      `json:"turns"`
	FailedTurns      int      `json:"failedTurns"`
	InterruptedTurns int      `json:"interruptedTurns"`
	Tokens           int64    `json:"tokens"`
	MedianRunMS      *float64 `json:"medianRunMs"`
}

type dashboardModel struct {
	dashboardTotals
	Agent           string   `json:"agent"`
	Model           *string  `json:"model"`
	Continued       int      `json:"continued"`
	Redone          int      `json:"redone"`
	UsageLimitTurns int      `json:"usageLimitTurns"`
	MedianTurnMS    *float64 `json:"medianTurnMs"`
}

type dashboardStats struct {
	Days        []dashboardDay   `json:"days"`
	Current     dashboardTotals  `json:"current"`
	Previous    dashboardTotals  `json:"previous"`
	Models      []dashboardModel `json:"models"`
	SmallModels *smallModelStats `json:"smallModels,omitempty"`
}

type agentRunStats struct {
	Agent            string   `json:"agent"`
	Model            *string  `json:"model"`
	Runs             int      `json:"runs"`
	Decided          int      `json:"decided"`
	Accepted         int      `json:"accepted"`
	Continued        int      `json:"continued"`
	Redone           int      `json:"redone"`
	MedianDurationMS *float64 `json:"medianDurationMs"`
	MedianTokens     *float64 `json:"medianTokens"`
}

type agentTurnStats struct {
	Agent            string   `json:"agent"`
	Model            *string  `json:"model"`
	Conversations    int      `json:"conversations"`
	Turns            int      `json:"turns"`
	Failed           int      `json:"failed"`
	Interrupted      int      `json:"interrupted"`
	UsageLimits      int      `json:"usageLimits"`
	MedianTurnMS     *float64 `json:"medianTurnMs"`
	MedianTurnTokens *float64 `json:"medianTurnTokens"`
	TotalTokens      int64    `json:"totalTokens"`
}

type dashboardGroup struct {
	agent       string
	model       *string
	runs        []store.DashboardRun
	turns       []store.DashboardTurn
	quickTokens int64
}

func (s *Server) dashboardCall(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method != "dashboard.stats" {
		if err := validateEmptyObjectParams(raw); err != nil {
			return nil, err
		}
	}
	if method == "agents.stats" {
		runs, err := s.db.DashboardRuns(ctx, math.MinInt64)
		if err != nil {
			return nil, err
		}
		result := []agentRunStats{}
		for _, group := range dashboardGroups(runs, nil, nil) {
			result = append(result, summarizeAgentRuns(group))
		}
		slices.SortStableFunc(result, func(a, b agentRunStats) int {
			return cmp.Or(compareStatisticsAgent(a.Agent, b.Agent, a.Model, b.Model), cmp.Compare(b.Runs, a.Runs))
		})
		return result, nil
	}
	if method == "agents.conversationStats" {
		turns, err := s.db.DashboardTurns(ctx, math.MinInt64)
		if err != nil {
			return nil, err
		}
		result := []agentTurnStats{}
		for _, group := range dashboardGroups(nil, turns, nil) {
			result = append(result, summarizeAgentTurns(group))
		}
		slices.SortStableFunc(result, func(a, b agentTurnStats) int {
			return cmp.Or(compareStatisticsAgent(a.Agent, b.Agent, a.Model, b.Model), cmp.Compare(b.Turns, a.Turns))
		})
		return result, nil
	}
	var issues taskParamIssues
	fields := issues.params(raw)
	if err := issues.err(); err != nil {
		return nil, err
	}
	count := issues.integer(fields["range"], []any{"range"}, 1, 90)
	var includeSmallModels, includeTitleCosts *bool
	if value, present := fields["includeSmallModels"]; present {
		includeSmallModels = issues.boolean(value, []any{"includeSmallModels"})
	}
	if value, present := fields["includeTitleCosts"]; present {
		includeTitleCosts = issues.boolean(value, []any{"includeTitleCosts"})
	}
	var location *time.Location
	zonePath := []any{"timeZone"}
	if zone := issues.text(fields["timeZone"], zonePath, 0, 0, false); zone != nil {
		location = loadClientTimeZone(*zone)
		if location == nil {
			issues = append(issues, taskParamIssue{Code: "custom", Path: zonePath, Message: "unknown time zone"})
		}
	}
	if err := issues.err(); err != nil {
		return nil, err
	}
	now := time.Now()
	since := now.Add(-(dashboardHistoryDays + 1) * 24 * time.Hour).UnixMilli()
	runs, err := s.db.DashboardRuns(ctx, since)
	if err != nil {
		return nil, err
	}
	turns, err := s.db.DashboardTurns(ctx, since)
	if err != nil {
		return nil, err
	}
	var jobs []smallModelSummary
	if includeSmallModels != nil && *includeSmallModels {
		rows, err := s.db.SmallModelJobSummaries(ctx, since)
		if err != nil {
			return nil, err
		}
		jobs = make([]smallModelSummary, 0, len(rows))
		for _, raw := range rows {
			var job smallModelSummary
			if err := json.Unmarshal(raw, &job); err != nil {
				return nil, err
			}
			jobs = append(jobs, job)
		}
	}
	return summarizeDashboard(runs, turns, jobs, now.In(location), int(count), includeTitleCosts != nil && *includeTitleCosts), nil
}

func compareStatisticsAgent(a, b string, modelA, modelB *string) int {
	agentOrder := cmp.Compare(slices.Index(agentKinds, a), slices.Index(agentKinds, b))
	if agentOrder != 0 || (modelA == nil) == (modelB == nil) {
		return agentOrder
	}
	if modelA == nil {
		return 1
	}
	return -1
}

func summarizeDashboard(runs []store.DashboardRun, turns []store.DashboardTurn, jobs []smallModelSummary, now time.Time, count int, includeTitleCosts bool) dashboardStats {
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1-dashboardHistoryDays)
	result := dashboardStats{Days: make([]dashboardDay, dashboardHistoryDays), Models: []dashboardModel{}}
	index := make(map[string]int, dashboardHistoryDays)
	for i := range result.Days {
		day := start.AddDate(0, 0, i).Format("2006-01-02")
		result.Days[i].Day, index[day] = day, i
	}
	first, previousFirst := dashboardHistoryDays-count, dashboardHistoryDays-2*count
	var current, previous dashboardGroup
	for _, run := range runs {
		position, found := index[time.UnixMilli(run.EndedAt).In(now.Location()).Format("2006-01-02")]
		if !found {
			continue
		}
		day := &result.Days[position]
		day.Runs++
		day.RunTokens += usage.Counted(run.Tokens)
		if derefText(run.Outcome) == "accepted" {
			day.Accepted++
		}
		if position >= first {
			current.runs = append(current.runs, run)
		} else if position >= previousFirst {
			previous.runs = append(previous.runs, run)
		}
	}
	for _, turn := range turns {
		position, found := index[time.UnixMilli(turn.EndedAt).In(now.Location()).Format("2006-01-02")]
		if !found {
			continue
		}
		day := &result.Days[position]
		day.Turns++
		day.TurnTokens += usage.Counted(turn.Tokens)
		if position >= first {
			current.turns = append(current.turns, turn)
		} else if position >= previousFirst {
			previous.turns = append(previous.turns, turn)
		}
	}
	var currentJobs []smallModelSummary
	if jobs != nil {
		result.SmallModels = newSmallModelStats(includeTitleCosts)
		for _, job := range jobs {
			if job.EndedAt == nil || job.Kind == "title" && !includeTitleCosts {
				continue
			}
			position, found := index[time.UnixMilli(*job.EndedAt).In(now.Location()).Format("2006-01-02")]
			if !found {
				continue
			}
			if job.Kind != "helper" {
				day := &result.Days[position]
				day.QuickTokens = new(usage.Counted(day.QuickTokens) + usage.Counted(job.TotalTokens))
				day.QuickRequests++
			}
			switch {
			case position >= first:
				result.SmallModels.Current.add(job)
				for i := range result.SmallModels.Kinds {
					if entry := &result.SmallModels.Kinds[i]; entry.Kind == job.Kind {
						entry.add(job)
						break
					}
				}
				if job.Kind != "helper" {
					current.quickTokens += usage.Counted(job.TotalTokens)
					currentJobs = append(currentJobs, job)
				}
			case position >= previousFirst:
				result.SmallModels.Previous.add(job)
				if job.Kind != "helper" {
					previous.quickTokens += usage.Counted(job.TotalTokens)
				}
			}
		}
	}
	result.Current, result.Previous = summarizeDashboardTotals(&current), summarizeDashboardTotals(&previous)
	for _, group := range dashboardGroups(current.runs, current.turns, currentJobs) {
		turnStats, runStats := summarizeAgentTurns(group), summarizeAgentRuns(group)
		result.Models = append(result.Models, dashboardModel{dashboardTotals: summarizeDashboardTotals(group), Agent: group.agent, Model: group.model,
			Continued: runStats.Continued, Redone: runStats.Redone, UsageLimitTurns: turnStats.UsageLimits, MedianTurnMS: turnStats.MedianTurnMS})
	}
	slices.SortStableFunc(result.Models, func(a, b dashboardModel) int {
		return cmp.Or(cmp.Compare(slices.Index(agentKinds, a.Agent), slices.Index(agentKinds, b.Agent)),
			cmp.Compare(b.Tokens, a.Tokens), cmp.Compare(b.Runs+b.Turns, a.Runs+a.Turns))
	})
	return result
}

func dashboardGroups(runs []store.DashboardRun, turns []store.DashboardTurn, jobs []smallModelSummary) []*dashboardGroup {
	groups := []*dashboardGroup{}
	byModel := make(map[string]*dashboardGroup)
	group := func(agent string, model *string) *dashboardGroup {
		key := string(encodeJSON([]any{agent, model}))
		found := byModel[key]
		if found == nil {
			found = &dashboardGroup{agent: agent, model: model}
			groups = append(groups, found)
			byModel[key] = found
		}
		return found
	}
	for _, run := range runs {
		model := group(run.Agent, run.Model)
		model.runs = append(model.runs, run)
	}
	for _, turn := range turns {
		model := group(turn.Agent, turn.Model)
		model.turns = append(model.turns, turn)
	}
	for _, job := range jobs {
		if job.Metering == nil {
			group(job.Agent, job.Model).quickTokens += usage.Counted(job.TotalTokens)
			continue
		}
		for _, usage := range job.Metering.Models {
			group(job.Agent, usage.Model).quickTokens += usage.Input + usage.Output
		}
	}
	return groups
}

func summarizeDashboardTotals(group *dashboardGroup) dashboardTotals {
	runStats, turnStats := summarizeAgentRuns(group), summarizeAgentTurns(group)
	totals := dashboardTotals{Runs: runStats.Runs, Decided: runStats.Decided, Accepted: runStats.Accepted,
		Turns: turnStats.Turns, FailedTurns: turnStats.Failed, InterruptedTurns: turnStats.Interrupted, Tokens: turnStats.TotalTokens + group.quickTokens,
		MedianRunMS: runStats.MedianDurationMS}
	for _, run := range group.runs {
		totals.Tokens += usage.Counted(run.Tokens)
	}
	return totals
}

func summarizeAgentRuns(group *dashboardGroup) agentRunStats {
	stats := agentRunStats{Agent: group.agent, Model: group.model, Runs: len(group.runs)}
	var tokens, durations []int64
	for _, run := range group.runs {
		switch derefText(run.Outcome) {
		case "accepted":
			stats.Accepted++
		case "continued":
			stats.Continued++
		case "redone":
			stats.Redone++
		}
		durations = append(durations, run.EndedAt-run.StartedAt)
		if run.Tokens != nil {
			tokens = append(tokens, *run.Tokens)
		}
	}
	stats.Decided = stats.Accepted + stats.Continued + stats.Redone
	stats.MedianDurationMS, stats.MedianTokens = dashboardMedian(durations), dashboardMedian(tokens)
	return stats
}

func summarizeAgentTurns(group *dashboardGroup) agentTurnStats {
	stats := agentTurnStats{Agent: group.agent, Model: group.model, Turns: len(group.turns)}
	conversations := make(map[string]bool)
	var durations, tokens []int64
	for _, turn := range group.turns {
		conversations[turn.ConversationID] = true
		if turn.State == "failed" {
			stats.Failed++
		} else if turn.State == "interrupted" {
			stats.Interrupted++
		}
		if turn.UsageLimit {
			stats.UsageLimits++
		}
		if turn.Duration != nil {
			durations = append(durations, *turn.Duration)
		}
		if turn.Tokens != nil {
			tokens = append(tokens, *turn.Tokens)
			stats.TotalTokens += *turn.Tokens
		}
	}
	stats.Conversations, stats.MedianTurnMS, stats.MedianTurnTokens = len(conversations), dashboardMedian(durations), dashboardMedian(tokens)
	return stats
}

func dashboardMedian(values []int64) *float64 {
	if len(values) == 0 {
		return nil
	}
	slices.Sort(values)
	middle := len(values) / 2
	if len(values)%2 == 1 {
		return new(float64(values[middle]))
	}
	return new((float64(values[middle-1]) + float64(values[middle])) / 2)
}

func (s *Server) recordDashboardTurns(ctx context.Context, stage, conversation, agent, model string, items []chatItem) error {
	var turns []store.DashboardTurn
	var limits []string
	for _, item := range items {
		id, _ := item["id"].(string)
		if id == "" {
			continue
		}
		switch item["kind"] {
		case "turn":
			at, _ := item["at"].(int64)
			state, _ := item["state"].(string)
			if at == 0 || state == "" {
				continue
			}
			turn := store.DashboardTurn{ID: id, Agent: agent, State: state, Model: optionalText(model), EndedAt: at}
			_ = json.Unmarshal(encodeJSON(item["durationMs"]), &turn.Duration)
			var usage struct{ Input, Output, Total *int64 }
			if json.Unmarshal(encodeJSON(item["usage"]), &usage) == nil {
				turn.Input, turn.Output, turn.Tokens = usage.Input, usage.Output, usage.Total
				if turn.Tokens == nil && usage.Input != nil && usage.Output != nil {
					turn.Tokens = new(*usage.Input + *usage.Output)
				}
			}
			turns = append(turns, turn)
		case "usageLimit":
			limits = append(limits, "turn:"+strings.TrimPrefix(id, "limit:"))
		}
	}
	return s.db.RecordDashboardTurns(ctx, stage, conversation, turns, limits)
}

func (s *Server) rebuildDashboardTurns(ctx context.Context) error {
	stages, err := s.db.UncountedDashboardStages(ctx)
	if err != nil {
		return err
	}
	for _, stage := range stages {
		if err := ctx.Err(); err != nil {
			return err
		}
		driver := newChatDriver(stage.Agent, stage.ID)
		if _, err := readChatLog(s.chatLog(stage.ConversationID, stage.ID), driver); err != nil {
			return err
		}
		if err := s.recordDashboardTurns(ctx, stage.ID, stage.ConversationID, stage.Agent, driver.model, driver.page()); err != nil {
			return err
		}
		if err := s.db.MarkDashboardStageCounted(ctx, stage.ID); err != nil {
			return err
		}
	}
	return nil
}
