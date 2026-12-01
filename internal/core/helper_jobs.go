package core

import (
	"context"
	"encoding/json"
	"log"
	"maps"
	"strings"
	"time"
)

func (s *Server) beginHelperTurn(ctx context.Context, stage *chatSession, at int64) error {
	helper, err := s.db.Conversation(ctx, stage.conversationID)
	if err != nil || helper.HelperOf == nil {
		return err
	}
	job := smallModelJob{ID: stage.chat.stageID + "/turn:" + stage.chat.turnRef, Kind: "helper", ConversationID: &helper.ID,
		Agent: stage.chat.agent, Model: helper.ChatOptions.Model, StartedAt: at}
	if !stage.usesModelProvider {
		job.Baseline = s.conversationCostBaseline(ctx, *helper.HelperOf, time.UnixMilli(at))
	}
	return s.beginSmallModelJob(ctx, job, stage.usesModelProvider)
}

func (s *Server) observeHelperTurns(ctx context.Context, items []chatItem) error {
	for _, item := range items {
		if item["kind"] != "turn" {
			continue
		}
		key := helperTurnKey(item)
		state, _ := item["state"].(string)
		at, _ := item["at"].(int64)
		if key == "" || at == 0 || state != "completed" && state != "failed" && state != "interrupted" {
			continue
		}
		var usage *usageMetering
		_ = json.Unmarshal(encodeJSON(item["metering"]), &usage)
		var tokens struct{ Input, Output, Total *int64 }
		_ = json.Unmarshal(encodeJSON(item["usage"]), &tokens)
		if tokens.Total == nil && tokens.Input != nil && tokens.Output != nil {
			tokens.Total = new(*tokens.Input + *tokens.Output)
		}
		if err := s.finishSmallModelJob(ctx, key, state, usage, tokens.Total, at); err != nil {
			return err
		}
	}
	return nil
}

func helperTurnKey(item chatItem) string {
	stage, _ := item["stageId"].(string)
	id, _ := item["id"].(string)
	if stage == "" || id == "" {
		return ""
	}
	return stage + "/" + id
}

func (s *Server) decorateHelperCosts(ctx context.Context, items []chatItem) []chatItem {
	var keys []string
	for _, item := range items {
		if item["kind"] == "turn" {
			if key := helperTurnKey(item); key != "" {
				keys = append(keys, key)
			}
		}
	}
	if len(keys) == 0 {
		return items
	}
	costs, err := s.db.SmallModelJobCosts(ctx, keys)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("Read helper turn costs: %v", err)
		}
		return items
	}
	if len(costs) == 0 {
		return items
	}
	decorated := make([]chatItem, len(items))
	for index, item := range items {
		decorated[index] = item
		if item["kind"] == "turn" {
			if cost := costs[helperTurnKey(item)]; cost != nil {
				decorated[index] = maps.Clone(item)
				decorated[index]["smallModelCost"] = cost
			}
		}
	}
	return decorated
}

func (s *Server) recoverHelperJob(ctx context.Context, job smallModelJob) error {
	if job.ConversationID != nil {
		stageID, _, _ := strings.Cut(job.ID, "/")
		stages, err := s.db.Stages(ctx, *job.ConversationID)
		if err != nil {
			return err
		}
		for _, stage := range stages {
			if stage.ID != stageID {
				continue
			}
			items, err := s.stageChatItems(ctx, stage)
			if err != nil {
				return err
			}
			if err := s.observeHelperTurns(ctx, items); err != nil {
				return err
			}
			if stage.EndedAt == nil {
				return nil
			}
			break
		}
	}
	return s.finishSmallModelJob(ctx, job.ID, "interrupted", nil, nil, time.Now().UnixMilli())
}

func (s *Server) interruptRemovedHelperJobs(ctx context.Context, ids []string) error {
	for _, id := range ids {
		rows, err := s.db.OpenConversationHelperJobs(ctx, id)
		if err != nil {
			return err
		}
		for _, job := range rows {
			if err := s.finishSmallModelJob(ctx, job, "interrupted", nil, nil, time.Now().UnixMilli()); err != nil {
				return err
			}
		}
	}
	return nil
}
