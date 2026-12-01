package core

import (
	"cmp"
	"context"
	"encoding/json"
	"log"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/agents/accounts"
	"helico/internal/store"
	"helico/internal/usage"
)

type usageMetering struct {
	Models          []store.UsageModelTokens `json:"models"`
	Calls           *int                     `json:"calls"`
	CallsEstimated  bool                     `json:"callsEstimated"`
	ReportedCostUSD *float64                 `json:"reportedCostUsd"`
}

type codexWireUsageCounts struct {
	InputTokens, OutputTokens, CachedInputTokens, CacheWriteInputTokens *int64
	TotalTokens                                                         *int64
}

type codexTurnUsage struct {
	total    *codexWireUsageCounts
	requests []store.UsageModelTokens
	seen     map[string]bool
}

func (c *chatDriver) recordCodexTurnUsage(raw json.RawMessage) {
	var report struct {
		TurnID     string
		TokenUsage struct{ Total, Last *codexWireUsageCounts }
	}
	if json.Unmarshal(raw, &report) != nil || report.TokenUsage.Last == nil {
		return
	}
	usage := &c.codexMetering
	last, total, prior := report.TokenUsage.Last, report.TokenUsage.Total, usage.total
	if total != nil {
		usage.total = total
	}
	if c.turnRef == "" || report.TurnID != "" && c.turnID != report.TurnID {
		return
	}
	signature := string(encodeJSON(report.TokenUsage))
	if usage.seen == nil {
		usage.seen = make(map[string]bool)
	}
	if usage.seen[signature] {
		return
	}
	usage.seen[signature] = true
	value := func(field func(*codexWireUsageCounts) *int64) *int64 {
		if total != nil && prior != nil {
			after, before := field(total), field(prior)
			if after != nil && before != nil && *before >= 0 && *after >= *before {
				return new(*after - *before)
			}
		}
		value := field(last)
		if value == nil || *value < 0 {
			return nil
		}
		return value
	}
	input := value(func(counts *codexWireUsageCounts) *int64 { return counts.InputTokens })
	output := value(func(counts *codexWireUsageCounts) *int64 { return counts.OutputTokens })
	if input == nil || output == nil {
		return
	}
	if *input == 0 {
		if len(usage.requests) != 0 {
			usage.requests[len(usage.requests)-1].Output += *output
		}
		return
	}
	cacheRead := value(func(counts *codexWireUsageCounts) *int64 { return counts.CachedInputTokens })
	cacheWrite := value(func(counts *codexWireUsageCounts) *int64 { return counts.CacheWriteInputTokens })
	request := store.UsageModelTokens{Model: optionalText(c.model), Input: *input, Output: *output, CacheRead: cacheRead,
		CacheWrite: cacheWrite, CacheWrite1h: new(int64(0))}
	if last.InputTokens != nil && *input == *last.InputTokens {
		request.RequestInputs = []int64{*input}
	}
	usage.requests = append(usage.requests, request)
}

func (usage *codexTurnUsage) finish() *usageMetering {
	requests := usage.requests
	usage.requests, usage.seen = nil, nil
	if len(requests) == 0 {
		return nil
	}
	result := &usageMetering{Models: []store.UsageModelTokens{}, Calls: new(len(requests)), CallsEstimated: true}
	models := make(map[string]int)
	for _, request := range requests {
		key := derefText(request.Model)
		index, found := models[key]
		if !found {
			models[key] = len(result.Models)
			result.Models = append(result.Models, request)
			continue
		}
		model := &result.Models[index]
		model.Input += request.Input
		model.Output += request.Output
		model.CacheRead = totalKnownTokens(model.CacheRead, request.CacheRead)
		model.CacheWrite = totalKnownTokens(model.CacheWrite, request.CacheWrite)
		if len(model.RequestInputs) != 0 && len(request.RequestInputs) != 0 {
			model.RequestInputs = append(model.RequestInputs, request.RequestInputs...)
		} else {
			model.RequestInputs = nil
		}
	}
	return result
}

func totalKnownTokens(left, right *int64) *int64 {
	if left == nil || right == nil {
		return nil
	}
	return new(*left + *right)
}

func codexQuickMetering(printed string, model *string) (*usageMetering, bool) {
	var models []store.UsageModelTokens
	failed := false
	for line := range strings.SplitSeq(printed, "\n") {
		var frame struct {
			Type  string
			Usage *usage.CodexTokenCounts
		}
		if json.Unmarshal([]byte(line), &frame) != nil || frame.Type != "turn.completed" && frame.Type != "turn.failed" {
			continue
		}
		failed = failed || frame.Type == "turn.failed"
		tokens := frame.Usage
		if tokens == nil || tokens.Input == nil || tokens.Output == nil || !tokens.Valid() {
			continue
		}
		models = append(models, store.UsageModelTokens{Model: model, Input: *tokens.Input, Output: *tokens.Output,
			CacheRead: tokens.Read, CacheWrite: new(usage.Counted(tokens.Write)), CacheWrite1h: new(int64(0))})
	}
	if len(models) == 0 {
		return nil, failed
	}
	return &usageMetering{Models: models, Calls: new(len(models)), CallsEstimated: true}, failed
}

func parseClaudeMetering(raw []byte, model *string) *usageMetering {
	var frame struct {
		Model *string
		Usage *struct {
			Input    *int64 `json:"input_tokens"`
			Output   *int64 `json:"output_tokens"`
			Read     *int64 `json:"cache_read_input_tokens"`
			Write    *int64 `json:"cache_creation_input_tokens"`
			Creation struct {
				Hour *int64 `json:"ephemeral_1h_input_tokens"`
			} `json:"cache_creation"`
		}
		ModelUsage map[string]struct {
			InputTokens, OutputTokens, CacheReadInputTokens, CacheCreationInputTokens *int64
			CostUSD                                                                   *float64
		}
		NumTurns *int     `json:"num_turns"`
		TotalUSD *float64 `json:"total_cost_usd"`
	}
	if json.Unmarshal(raw, &frame) != nil {
		return nil
	}
	models := []store.UsageModelTokens{}
	for _, name := range slices.Sorted(maps.Keys(frame.ModelUsage)) {
		model := frame.ModelUsage[name]
		read, write := model.CacheReadInputTokens, model.CacheCreationInputTokens
		if model.InputTokens == nil || model.OutputTokens == nil || read == nil || write == nil ||
			*model.InputTokens < 0 || *model.OutputTokens < 0 || *read < 0 || *write < 0 {
			continue
		}
		models = append(models, store.UsageModelTokens{Model: &name, Input: *model.InputTokens + *read + *write,
			Output: *model.OutputTokens, CacheRead: read, CacheWrite: write, CostUSD: model.CostUSD})
	}
	if u := frame.Usage; len(models) == 0 && u != nil && u.Input != nil && u.Output != nil &&
		*u.Input >= 0 && *u.Output >= 0 && usage.Counted(u.Read) >= 0 && usage.Counted(u.Write) >= 0 {
		if frame.Model != nil {
			model = frame.Model
		}
		models = append(models, store.UsageModelTokens{Model: model, Input: *u.Input + usage.Counted(u.Read) + usage.Counted(u.Write),
			Output: *u.Output, CacheRead: u.Read, CacheWrite: u.Write})
	}
	if len(models) == 0 {
		return nil
	}
	for index := range models {
		model := &models[index]
		if model.CacheWrite != nil && *model.CacheWrite == 0 {
			model.CacheWrite1h = new(int64(0))
		}
		if model.CostUSD != nil && *model.CostUSD < 0 {
			model.CostUSD = nil
		}
	}
	if len(models) == 1 {
		if frame.Usage != nil && frame.Usage.Creation.Hour != nil && *frame.Usage.Creation.Hour >= 0 {
			models[0].CacheWrite1h = frame.Usage.Creation.Hour
		}
		if frame.NumTurns != nil && *frame.NumTurns == 1 {
			models[0].RequestInputs = []int64{models[0].Input}
		}
	}
	if frame.NumTurns != nil && *frame.NumTurns < 0 {
		frame.NumTurns = nil
	}
	if frame.TotalUSD != nil && *frame.TotalUSD < 0 {
		frame.TotalUSD = nil
	}
	return &usageMetering{Models: models, Calls: frame.NumTurns, CallsEstimated: frame.NumTurns == nil, ReportedCostUSD: frame.TotalUSD}
}

func usageMeteringEvents(file string, base store.UsageEvent, metering *usageMetering, unpriced bool) []store.UsageEvent {
	if metering == nil || len(metering.Models) == 0 {
		return nil
	}
	events := make([]store.UsageEvent, 0, len(metering.Models))
	for index, model := range metering.Models {
		event := base
		event.ID, event.UsageModelTokens = file+"/"+strconv.Itoa(index), model
		event.Source, event.Precision = "helico", "request"
		if !unpriced {
			if len(metering.Models) == 1 && model.CostUSD == nil {
				event.CostUSD = metering.ReportedCostUSD
			}
			usage.ApplyPrice(&event)
		} else {
			event.CostUSD = nil
		}
		events = append(events, event)
	}
	return events
}

func (s *Server) recordUsageMetering(ctx context.Context, file string, base store.UsageEvent, usage *usageMetering, unpriced bool) error {
	events := usageMeteringEvents(file, base, usage, unpriced)
	if len(events) == 0 {
		return nil
	}
	return s.db.SaveUsageFile(ctx, file, events, true, nil)
}

func (s *Server) recordQuickUsage(ctx context.Context, id string, ref accounts.Ref, identity *string, startedAt time.Time, endedAt int64, origin string, usage *usageMetering, unpriced bool) {
	if usage == nil {
		return
	}
	event := store.UsageEvent{Agent: ref.Agent, Account: optionalText(ref.ID), Identity: identity, Origin: origin,
		At: endedAt, StartedAt: new(startedAt.UnixMilli())}
	if id == "" {
		id = uuid.NewString()
	}
	if err := s.recordUsageMetering(ctx, origin+":"+id, event, usage, unpriced); err == nil {
		s.broadcast("usage.analyticsChanged", struct{}{})
	} else if ctx.Err() == nil {
		log.Printf("Record %s usage: %v", origin, err)
	}
}

func (s *Server) observeLiveUsage(ctx context.Context, stage store.ConversationStage, items []chatItem, started *int64, unpriced bool) (bool, error) {
	wrote := false
	for _, item := range items {
		at, _ := item["at"].(int64)
		switch item["kind"] {
		case "user":
			if at > 0 {
				*started = at
			}
		case "turn":
			if item["metering"] == nil {
				continue
			}
			id, _ := item["id"].(string)
			if id == "" || at <= 0 {
				continue
			}
			var usage usageMetering
			if json.Unmarshal(encodeJSON(item["metering"]), &usage) != nil {
				continue
			}
			var duration *int64
			_ = json.Unmarshal(encodeJSON(item["durationMs"]), &duration)
			start := *started
			if duration != nil && *duration >= 0 {
				start = at - *duration
			} else if start == 0 {
				start = stage.StartedAt
			}
			ref := &id
			switch value := item["providerRef"].(type) {
			case *string:
				if value != nil {
					ref = value
				}
			case string:
				ref = optionalText(value)
			}
			identity, err := s.usageStageIdentity(ctx, stage)
			if err == nil {
				event := store.UsageEvent{Agent: stage.Agent, At: at, StartedAt: &start, Origin: "live", Account: stage.Account,
					Session: stage.ProviderSessionID, Identity: identity, Turn: ref}
				err = s.recordUsageMetering(ctx, "live:"+stage.ID+"/"+id, event, &usage, unpriced)
			}
			if err != nil {
				return wrote, err
			}
			wrote = true
			*started = 0
		}
	}
	return wrote, nil
}

func (s *Server) rebuildUsageHistory(ctx context.Context) error {
	stages, err := s.db.UnrebuiltUsageStages(ctx)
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
		items := driver.page()
		slices.SortStableFunc(items, func(a, b chatItem) int {
			left, _ := a["at"].(int64)
			right, _ := b["at"].(int64)
			return cmp.Compare(left, right)
		})
		var started int64
		if _, err := s.observeLiveUsage(ctx, stage, items, &started, len(stage.ProviderRoute) != 0 && string(stage.ProviderRoute) != "null"); err != nil {
			return err
		}
		if err := s.db.MarkUsageStageRebuilt(ctx, stage.ID); err != nil {
			return err
		}
	}
	jobs, err := s.db.UnrebuiltUsageSmallModelJobs(ctx)
	if err != nil {
		return err
	}
	for _, row := range jobs {
		var job struct {
			ID, Agent          string
			StartedAt, EndedAt int64
			Metering           *usageMetering
		}
		if json.Unmarshal(row.Data, &job) != nil || job.ID == "" || job.Agent == "" || job.EndedAt <= 0 || job.Metering == nil {
			continue
		}
		event := store.UsageEvent{Agent: job.Agent, Origin: "quick", At: job.EndedAt, StartedAt: &job.StartedAt}
		file := "quick:" + job.ID
		if err := s.db.BackfillUsageFile(ctx, file, usageMeteringEvents(file, event, job.Metering, !row.HasPrices)); err != nil {
			return err
		}
	}
	return nil
}

func parseCursorQuickMetering(raw []byte, model *string) *usageMetering {
	var reply struct {
		Model *string
		Usage *struct {
			InputTokens, OutputTokens, CacheReadTokens, CacheWriteTokens *int64
		}
	}
	if json.Unmarshal(raw, &reply) != nil || reply.Usage == nil {
		return nil
	}
	usage := reply.Usage
	for _, tokens := range []*int64{usage.InputTokens, usage.OutputTokens, usage.CacheReadTokens, usage.CacheWriteTokens} {
		if tokens == nil || *tokens < 0 {
			return nil
		}
	}
	if reply.Model != nil {
		model = reply.Model
	}
	tokens := store.UsageModelTokens{Model: model, Input: *usage.InputTokens + *usage.CacheReadTokens + *usage.CacheWriteTokens,
		Output: *usage.OutputTokens, CacheRead: usage.CacheReadTokens, CacheWrite: usage.CacheWriteTokens}
	if *usage.CacheWriteTokens == 0 {
		tokens.CacheWrite1h = new(int64(0))
	}
	return &usageMetering{Models: []store.UsageModelTokens{tokens}, Calls: new(1), CallsEstimated: true}
}
