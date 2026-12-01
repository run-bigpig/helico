package usage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"helico/internal/agenthistory"
	"helico/internal/store"
)

func scanOpenCodeUsage(ctx context.Context, path string, file *os.File, info fs.FileInfo, raw json.RawMessage) (Result, error) {
	var result Result
	wal, _ := os.Stat(path + "-wal")
	walID := "0/0"
	if wal != nil {
		walID = fmt.Sprintf("%d/%v", wal.Size(), usageFileMTime(wal))
	}
	checkpoint := usageCheckpoint{Size: info.Size(), MTime: usageFileMTime(info), FileID: usageFileID(file, info) + "/" + walID}
	var previous usageCheckpoint
	if len(raw) != 0 && json.Unmarshal(raw, &previous) == nil && previous.FileID == checkpoint.FileID &&
		previous.MTime == checkpoint.MTime && previous.Size == checkpoint.Size {
		return result, nil
	}
	events, err := openCodeUsageEvents(ctx, path)
	if err != nil {
		return result, err
	}
	checkpointJSON, err := json.Marshal(checkpoint)
	return Result{Events: events, Reset: true, Checkpoint: checkpointJSON}, err
}

func openCodeUsageEvents(ctx context.Context, path string) ([]store.UsageEvent, error) {
	db, err := agenthistory.OpenDatabase(path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	sessions := map[string]agenthistory.Object{}
	columns := func(table string) (map[string]bool, error) {
		rows, err := agenthistory.Rows(ctx, tx, "PRAGMA table_info("+table+")")
		result := make(map[string]bool, len(rows))
		for _, row := range rows {
			result[row.Text("name")] = true
		}
		return result, err
	}
	// The newer session supplies metadata. Counters may still be written to the older table.
	for _, table := range []string{"session", "session_v2"} {
		fields, err := columns(table)
		if err != nil {
			return nil, err
		}
		if !fields["id"] {
			continue
		}
		rows, err := agenthistory.Rows(ctx, tx, "SELECT * FROM "+table)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			id := row.Text("id")
			if old, found := sessions[id]; found {
				for key, value := range old {
					if row[key] == nil || string(row[key]) == "null" ||
						(strings.HasPrefix(key, "tokens_") || key == "cost") && historyUsageNumber(value) > historyUsageNumber(row[key]) {
						row[key] = value
					}
				}
			}
			sessions[id] = row
		}
	}
	seen, covered := map[string]bool{}, map[string]bool{}
	events := []store.UsageEvent{}
	for _, table := range []string{"session_message", "message"} {
		fields, err := columns(table)
		if err != nil {
			return nil, err
		}
		if !fields["id"] || !fields["session_id"] || !fields["data"] || !fields["time_created"] {
			continue
		}
		rows, err := agenthistory.Rows(ctx, tx, "SELECT id,session_id,data,time_created FROM "+table)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			id, session := row.Text("id"), row.Text("session_id")
			if _, found := sessions[session]; !found || seen[id] || id == "" {
				continue
			}
			var message struct {
				Role, ModelID, ProviderID string
				Model                     json.RawMessage
				Cost                      *float64
				Tokens                    *struct {
					Input, Output *int64
					Cache         struct{ Read, Write *int64 }
				}
			}
			if json.Unmarshal([]byte(row.Text("data")), &message) != nil || message.Role != "" && message.Role != "assistant" ||
				message.Tokens == nil || message.Tokens.Input == nil || message.Tokens.Output == nil {
				continue
			}
			at := agenthistory.ParseTime(row["time_created"], 0)
			tokens := message.Tokens
			if at <= 0 || *tokens.Input < 0 || *tokens.Output < 0 || Counted(tokens.Cache.Read) < 0 ||
				Counted(tokens.Cache.Write) < 0 || message.Cost != nil && *message.Cost < 0 {
				continue
			}
			named := agenthistory.Object{}
			model := message.Model
			if len(model) == 0 {
				model = sessions[session]["model"]
			}
			_ = json.Unmarshal(agenthistory.EmbeddedJSON(model), &named)
			modelID, providerID := agenthistory.FirstText(message.ModelID, named.Text("modelID"), named.Text("id")),
				agenthistory.FirstText(message.ProviderID, named.Text("providerID"))
			if modelID != "" && providerID != "" {
				modelID = providerID + "/" + modelID
			}
			parser := usageParserState{Model: optionalText(modelID), Session: &session, CWD: optionalText(sessions[session].Text("directory"))}
			event := parser.event("opencode", id, at, store.UsageModelTokens{Input: *tokens.Input + Counted(tokens.Cache.Read) + Counted(tokens.Cache.Write),
				Output: *tokens.Output, CacheRead: tokens.Cache.Read, CacheWrite: tokens.Cache.Write, CostUSD: message.Cost})
			events = append(events, *event)
			seen[id], covered[session] = true, true
		}
	}
	for id, session := range sessions {
		if covered[id] || id == "" {
			continue
		}
		input, output := int64(historyUsageNumber(session["tokens_input"])), int64(historyUsageNumber(session["tokens_output"]))
		at := agenthistory.ParseTime(session["time_updated"], agenthistory.ParseTime(session["time_created"], 0))
		if at <= 0 || input+output <= 0 || input < 0 || output < 0 {
			continue
		}
		read, write := int64(historyUsageNumber(session["tokens_cache_read"])), int64(historyUsageNumber(session["tokens_cache_write"]))
		var cost *float64
		_ = json.Unmarshal(session["cost"], &cost)
		parser := usageParserState{Session: &id, CWD: optionalText(session.Text("directory"))}
		event := parser.event("opencode", "session:"+id, at, store.UsageModelTokens{Input: input + read + write, Output: output,
			CacheRead: &read, CacheWrite: &write, CostUSD: cost})
		event.Precision = "session"
		events = append(events, *event)
	}
	return events, nil
}

func historyUsageNumber(raw json.RawMessage) float64 {
	var value float64
	_ = json.Unmarshal(raw, &value)
	return value
}

func optionalText(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}
