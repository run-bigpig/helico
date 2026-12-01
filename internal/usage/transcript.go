package usage

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"helico/internal/store"
)

// CodexTokenCounts holds the optional counts reported by a Codex turn or transcript.
type CodexTokenCounts struct {
	Input     *int64 `json:"input_tokens,omitempty"`
	Output    *int64 `json:"output_tokens,omitempty"`
	Read      *int64 `json:"cached_input_tokens,omitempty"`
	Write     *int64 `json:"cache_write_input_tokens,omitempty"`
	Total     *int64 `json:"total_tokens,omitempty"`
	Reasoning *int64 `json:"reasoning_output_tokens,omitempty"`
}

type usageParserState struct {
	Session *string           `json:"session"`
	Model   *string           `json:"model"`
	CWD     *string           `json:"cwd"`
	Turn    *string           `json:"turn"`
	Total   *CodexTokenCounts `json:"total"`
	Last    *string           `json:"last"`
}

// Fingerprint returns the hexadecimal SHA-256 used for stable usage IDs.
func Fingerprint(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Counted returns a reported count, treating an absent count as zero.
func Counted(value *int64) int64 {
	if value == nil {
		return 0
	}
	return *value
}

// Valid reports whether every reported count is nonnegative.
func (counts *CodexTokenCounts) Valid() bool {
	if counts == nil {
		return true
	}
	for _, value := range []*int64{counts.Input, counts.Output, counts.Read, counts.Write, counts.Total, counts.Reasoning} {
		if value != nil && *value < 0 {
			return false
		}
	}
	return true
}

func (parser *usageParserState) event(agent, id string, at int64, tokens store.UsageModelTokens) *store.UsageEvent {
	tokens.Model = parser.Model
	event := &store.UsageEvent{UsageModelTokens: tokens, Agent: agent, ID: id, At: at,
		Session: parser.Session, Turn: parser.Turn, CWD: parser.CWD, Source: "external", Origin: "transcript", Precision: "request"}
	ApplyPrice(event)
	return event
}

func parseClaudeUsageLine(raw []byte, state *usageParserState) *store.UsageEvent {
	var row struct {
		Type, Timestamp, RequestID string
		SessionID, UUID, CWD       *string
		Message                    struct {
			ID    string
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
		}
	}
	if json.Unmarshal(raw, &row) != nil || row.Type == "" {
		return nil
	}
	if row.SessionID != nil {
		state.Session = row.SessionID
	}
	if row.CWD != nil {
		state.CWD = row.CWD
	}
	if row.Type == "user" {
		state.Turn = row.UUID
	}
	at, err := time.Parse(time.RFC3339Nano, row.Timestamp)
	usage := row.Message.Usage
	if row.Type != "assistant" || err != nil || usage == nil || usage.Input == nil || usage.Output == nil || row.Message.Model != nil && *row.Message.Model == "<synthetic>" {
		return nil
	}
	for _, value := range []*int64{usage.Input, usage.Output, usage.Read, usage.Write, usage.Creation.Hour} {
		if Counted(value) < 0 {
			return nil
		}
	}
	id := Fingerprint(raw)
	if row.Message.ID != "" {
		id = row.Message.ID + "/" + row.RequestID
	}
	state.Model = row.Message.Model
	input := *usage.Input + Counted(usage.Read) + Counted(usage.Write)
	hour := usage.Creation.Hour
	if hour == nil && usage.Write != nil && *usage.Write == 0 {
		hour = new(int64(0))
	}
	return state.event("claude", id, at.UnixMilli(), store.UsageModelTokens{Input: input, Output: *usage.Output, CacheRead: usage.Read,
		CacheWrite: usage.Write, CacheWrite1h: hour, RequestInputs: []int64{input}})
}

func parseCodexUsageLine(raw []byte, state *usageParserState) *store.UsageEvent {
	var row struct {
		Type, Timestamp string
		Payload         *struct {
			Type           string
			ID, Model, CWD *string
			Turn           *string `json:"turn_id"`
			Info           struct {
				Total *CodexTokenCounts `json:"total_token_usage"`
				Last  *CodexTokenCounts `json:"last_token_usage"`
			}
		}
	}
	if json.Unmarshal(raw, &row) != nil || row.Type == "" || row.Payload == nil {
		return nil
	}
	payload := row.Payload
	if row.Type == "session_meta" && payload.ID != nil {
		state.Session = payload.ID
	}
	if payload.CWD != nil {
		state.CWD = payload.CWD
	}
	if payload.Model != nil {
		state.Model = payload.Model
	}
	if payload.Turn != nil && (payload.Type == "task_started" || row.Type == "turn_context") {
		state.Turn = payload.Turn
	}
	at, err := time.Parse(time.RFC3339Nano, row.Timestamp)
	total, last := payload.Info.Total, payload.Info.Last
	if payload.Type != "token_count" || err != nil || total == nil && last == nil || !total.Valid() || !last.Valid() {
		return nil
	}
	totalJSON, _ := json.Marshal(total)
	lastJSON, _ := json.Marshal(last)
	signature := string(totalJSON)
	if total == nil {
		signature = string(lastJSON)
	}
	if state.Last != nil && *state.Last == signature {
		return nil
	}
	before := CodexTokenCounts{}
	if state.Total != nil {
		before = *state.Total
	}
	state.Total, state.Last = total, &signature
	var delta CodexTokenCounts
	if last != nil {
		delta = *last
	} else {
		if Counted(total.Input) < Counted(before.Input) {
			return nil
		}
		delta = CodexTokenCounts{Input: new(max(0, Counted(total.Input)-Counted(before.Input))),
			Output: new(max(0, Counted(total.Output)-Counted(before.Output))),
			Read:   new(max(0, Counted(total.Read)-Counted(before.Read))),
			Write:  new(max(0, Counted(total.Write)-Counted(before.Write)))}
	}
	id := Fingerprint([]byte(row.Timestamp + "/" + string(totalJSON) + "/" + string(lastJSON)))
	input := Counted(delta.Input)
	return state.event("codex", id, at.UnixMilli(), store.UsageModelTokens{Input: input, Output: Counted(delta.Output),
		CacheRead: delta.Read, CacheWrite: new(Counted(delta.Write)), CacheWrite1h: new(int64(0)), RequestInputs: []int64{input}})
}
