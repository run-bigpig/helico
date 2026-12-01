package core

import (
	"context"
	"encoding/json"
	"log"
	"slices"
	"time"

	"github.com/google/uuid"

	"helico/internal/agents/accounts"
	"helico/internal/usage"
)

type smallModelBaseline struct {
	Model   *string           `json:"model"`
	Context *int64            `json:"context"`
	Price   *usage.ModelPrice `json:"price"`
}

type smallModelAmounts struct {
	CostUSD  *float64 `json:"costUsd"`
	SavedUSD *float64 `json:"savedUsd"`
}

type smallModelCost struct {
	smallModelAmounts
	ModelDifferenceUSD *float64           `json:"modelDifferenceUsd"`
	ContextSavedUSD    *float64           `json:"contextSavedUsd"`
	Baseline           smallModelBaseline `json:"baseline"`
	Calls              *int               `json:"calls"`
	CallsEstimated     bool               `json:"callsEstimated"`
	Prices             []usage.ModelPrice `json:"prices"`
	Completed          bool               `json:"completed"`
}

type smallModelJob struct {
	ID             string             `json:"id"`
	Kind           string             `json:"kind"`
	ConversationID *string            `json:"conversationId"`
	Agent          string             `json:"agent"`
	Model          *string            `json:"model"`
	StartedAt      int64              `json:"startedAt"`
	EndedAt        *int64             `json:"endedAt"`
	State          string             `json:"state"`
	Baseline       smallModelBaseline `json:"baseline"`
	Metering       *usageMetering     `json:"metering"`
	TotalTokens    *int64             `json:"totalTokens"`
	Cost           *smallModelCost    `json:"cost"`
}

type smallModelUsage struct {
	Model  *string `json:"model"`
	Input  int64   `json:"input"`
	Output int64   `json:"output"`
}

type smallModelSummary struct {
	Kind        string             `json:"kind"`
	Agent       string             `json:"agent"`
	Model       *string            `json:"model"`
	EndedAt     *int64             `json:"endedAt"`
	TotalTokens *int64             `json:"totalTokens"`
	Cost        *smallModelAmounts `json:"cost"`
	Metering    *struct {
		Models []smallModelUsage `json:"models"`
	} `json:"metering"`
}

func (job smallModelJob) summary() smallModelSummary {
	summary := smallModelSummary{Kind: job.Kind, Agent: job.Agent, Model: job.Model, EndedAt: job.EndedAt, TotalTokens: job.TotalTokens}
	if job.Cost != nil {
		summary.Cost = &job.Cost.smallModelAmounts
	}
	if job.Metering != nil {
		summary.Metering = &struct {
			Models []smallModelUsage `json:"models"`
		}{Models: []smallModelUsage{}}
		groups := make(map[string]int)
		for _, usage := range job.Metering.Models {
			key := string(encodeJSON(usage.Model))
			index, found := groups[key]
			if !found {
				index = len(summary.Metering.Models)
				groups[key] = index
				summary.Metering.Models = append(summary.Metering.Models, smallModelUsage{Model: usage.Model})
			}
			summary.Metering.Models[index].Input += usage.Input
			summary.Metering.Models[index].Output += usage.Output
		}
	}
	return summary
}

func estimateSmallModel(job smallModelJob, prices []usage.ModelPrice) smallModelCost {
	metering, baseline := job.Metering, job.Baseline
	cost := smallModelCost{Baseline: baseline, Completed: job.State == "completed", CallsEstimated: true, Prices: []usage.ModelPrice{}}
	if job.Kind == "translation" {
		cost.ContextSavedUSD = new(0.0)
	}
	if metering == nil {
		return cost
	}
	cost.Calls = metering.Calls
	cost.CallsEstimated = metering.CallsEstimated || metering.Calls == nil
	if cost.Calls == nil {
		cost.Calls = new(1)
	}
	if job.Kind != "translation" && baseline.Price != nil && baseline.Context != nil {
		contextSaved := float64(*baseline.Context) * float64(*cost.Calls) * baseline.Price.RatesAt(*baseline.Context).CacheRead / 1_000_000
		cost.ContextSavedUSD = &contextSaved
	}
	actualKnown, allPriced := len(metering.Models) > 0, len(metering.Models) > 0
	baselineKnown := allPriced && baseline.Price != nil
	var actual, equivalent float64
	for _, model := range metering.Models {
		price := usage.FindModelPrice(prices, derefText(model.Model), job.StartedAt)
		if price == nil {
			allPriced = false
			continue
		}
		if !slices.ContainsFunc(cost.Prices, func(existing usage.ModelPrice) bool {
			return existing.Model == price.Model && existing.ValidFrom == price.ValidFrom
		}) {
			cost.Prices = append(cost.Prices, *price)
		}
		amount := model.CostUSD
		if amount == nil {
			amount = usage.ModelTokenCost(model, *price, 0)
		}
		if amount == nil {
			actualKnown = false
		} else {
			actual += *amount
		}
		if baselineKnown {
			amount := usage.ModelTokenCost(model, *baseline.Price, usage.Counted(baseline.Context))
			if amount == nil {
				baselineKnown = false
			} else {
				equivalent += *amount
			}
		}
	}
	if allPriced {
		cost.CostUSD = metering.ReportedCostUSD
		if cost.CostUSD == nil && actualKnown {
			cost.CostUSD = &actual
		}
	}
	if allPriced && baselineKnown && cost.CostUSD != nil {
		difference := equivalent - *cost.CostUSD
		cost.ModelDifferenceUSD = &difference
		if cost.Completed {
			saved := difference
			if cost.ContextSavedUSD != nil {
				saved += *cost.ContextSavedUSD
			}
			cost.SavedUSD = new(max(0, saved))
		}
	}
	return cost
}

func (s *Server) conversationCostBaseline(ctx context.Context, id string, started time.Time) smallModelBaseline {
	conversation, err := s.db.Conversation(ctx, id)
	if err != nil {
		return smallModelBaseline{}
	}
	if conversation.HelperOf != nil {
		conversation, err = s.db.Conversation(ctx, *conversation.HelperOf)
		if err != nil {
			return smallModelBaseline{}
		}
	}
	baseline := smallModelBaseline{Model: conversation.ChatOptions.Model}
	stages, err := s.db.Stages(ctx, conversation.ID)
	provider := false
	if err == nil && len(stages) != 0 {
		stage := stages[len(stages)-1]
		provider = len(stage.ProviderRoute) != 0 && string(stage.ProviderRoute) != "null"
		items, err := s.stageChatItems(ctx, stage)
		if err == nil {
			for _, item := range slices.Backward(items) {
				if item["kind"] != "state" {
					continue
				}
				var state struct {
					Model, BillingModel *string
					Context             *struct{ Used *int64 }
				}
				if json.Unmarshal(encodeJSON(item), &state) == nil {
					baseline.Model = state.Model
					if state.BillingModel != nil {
						baseline.Model = state.BillingModel
					}
					if state.Context != nil {
						baseline.Context = state.Context.Used
					}
				}
				break
			}
		}
	}
	if !provider {
		baseline.Price = usage.FindModelPrice(usage.ModelPrices(conversation.Agent), derefText(baseline.Model), started.UnixMilli())
	}
	return baseline
}

func (s *Server) beginSmallModelJob(ctx context.Context, job smallModelJob, unpriced bool) error {
	prices := usage.ModelPrices(job.Agent)
	if unpriced {
		prices, job.Baseline = nil, smallModelBaseline{}
	}
	job.State = "running"
	return s.db.BeginSmallModelJob(ctx, job.ID, job.ConversationID, encodeJSON(job), encodeJSON(append([]usage.ModelPrice{}, prices...)))
}

func (s *Server) finishSmallModelJob(ctx context.Context, id, state string, metering *usageMetering, total *int64, endedAt int64) error {
	raw, catalog, err := s.db.OpenSmallModelJob(ctx, id)
	if err != nil || raw == nil {
		return err
	}
	var job smallModelJob
	if err := json.Unmarshal(raw, &job); err != nil {
		return err
	}
	var prices []usage.ModelPrice
	if err := json.Unmarshal(catalog, &prices); err != nil {
		return err
	}
	job.State, job.EndedAt, job.Metering, job.TotalTokens = state, &endedAt, metering, total
	if metering != nil {
		var tokens int64
		for _, model := range metering.Models {
			tokens += model.Input + model.Output
		}
		job.TotalTokens = &tokens
		if len(metering.Models) > 0 && metering.Models[0].Model != nil {
			job.Model = metering.Models[0].Model
		}
	}
	cost := estimateSmallModel(job, prices)
	job.Cost = &cost
	return s.db.FinishSmallModelJob(ctx, id, endedAt, encodeJSON(job), encodeJSON(job.summary()))
}

type quickTracking struct {
	kind           string
	conversationID *string
}

func (s *Server) beginQuickJob(ctx context.Context, tracking quickTracking, agent string, model *string, started time.Time, unpriced bool) (string, error) {
	if tracking.kind == "" {
		return "", nil
	}
	job := smallModelJob{ID: uuid.NewString(), Kind: tracking.kind, ConversationID: tracking.conversationID, Agent: agent, Model: model, StartedAt: started.UnixMilli()}
	if !unpriced && tracking.conversationID != nil {
		job.Baseline = s.conversationCostBaseline(ctx, *tracking.conversationID, started)
	}
	return job.ID, s.beginSmallModelJob(ctx, job, unpriced)
}

func (s *Server) finishQuickJob(id string, account accounts.Ref, identity *string, started time.Time, usage *usageMetering, unpriced bool, result error) {
	state := "completed"
	if result != nil {
		state = "failed"
	}
	ended := time.Now().UnixMilli()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), 5*time.Second)
	defer cancel()
	if id != "" {
		if err := s.finishSmallModelJob(ctx, id, state, usage, nil, ended); err != nil {
			log.Printf("Finish small-model job: %v", err)
		}
	}
	s.recordQuickUsage(ctx, id, account, identity, started, ended, "quick", usage, unpriced)
}

func (s *Server) recoverSmallModelJobs(ctx context.Context) error {
	rows, err := s.db.OpenSmallModelJobs(ctx)
	if err != nil {
		return err
	}
	for _, raw := range rows {
		var job smallModelJob
		if err := json.Unmarshal(raw, &job); err != nil {
			return err
		}
		if job.Kind == "helper" {
			err = s.recoverHelperJob(ctx, job)
		} else {
			err = s.finishSmallModelJob(ctx, job.ID, "interrupted", nil, nil, time.Now().UnixMilli())
		}
		if err != nil {
			return err
		}
	}
	return nil
}

type smallModelTotals struct {
	smallModelAmounts
	Count     int   `json:"count"`
	Tokens    int64 `json:"tokens"`
	Measured  int   `json:"measured"`
	Priced    int   `json:"priced"`
	Estimated int   `json:"estimated"`
}

type smallModelKindTotals struct {
	smallModelTotals
	Kind string `json:"kind"`
}

type smallModelStats struct {
	Current  smallModelTotals       `json:"current"`
	Previous smallModelTotals       `json:"previous"`
	Kinds    []smallModelKindTotals `json:"kinds"`
}

func newSmallModelStats(includeTitleCosts bool) *smallModelStats {
	stats := &smallModelStats{Kinds: []smallModelKindTotals{
		{Kind: "translation"}, {Kind: "commitMessage"}, {Kind: "pullRequest"}, {Kind: "helper"},
	}}
	if includeTitleCosts {
		stats.Kinds = append(stats.Kinds, smallModelKindTotals{Kind: "title"})
	}
	return stats
}

func (totals *smallModelTotals) add(job smallModelSummary) {
	totals.Count++
	if job.TotalTokens != nil {
		totals.Measured++
		totals.Tokens += *job.TotalTokens
	}
	if job.Cost == nil {
		return
	}
	if job.Cost.CostUSD != nil {
		if totals.CostUSD == nil {
			totals.CostUSD = new(0.0)
		}
		*totals.CostUSD += *job.Cost.CostUSD
		totals.Priced++
	}
	if job.Cost.SavedUSD != nil {
		if totals.SavedUSD == nil {
			totals.SavedUSD = new(0.0)
		}
		*totals.SavedUSD += *job.Cost.SavedUSD
		totals.Estimated++
	}
}
