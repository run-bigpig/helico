package schedule

import "time"

// RunState holds the fields changed when settling, recovering, or retrying a scheduled run.
type RunState struct {
	Status         string
	ConversationID *string
	Attempts       int
	Error          *string
	SettledAt      *int64
	CheckAt        *int64
}

// Delivered records a confirmed launch or a message already delivered by a previous attempt.
func (state RunState) Delivered(at int64, conversationID *string) RunState {
	state.Status, state.ConversationID, state.SettledAt = "started", conversationID, &at
	state.CheckAt, state.Error = nil, nil
	return state
}

// Recover releases a claimed run when durable delivery is absent and settles confirmed deliveries.
func (state RunState) Recover(at int64, confirmed bool, conversationID *string) RunState {
	if confirmed {
		return state.Delivered(at, conversationID)
	}
	state.Status, state.CheckAt = "waiting", nil
	return state
}

// Cancelled records why a scheduled target no longer qualifies.
func (state RunState) Cancelled(at int64, reason string) RunState {
	state.Status, state.Error, state.SettledAt = "cancelled", &reason, &at
	return state
}

// Failed chooses a retry deadline or records a terminal failure.
func (state RunState) Failed(now time.Time, afterDependencies bool, reason string, err error) RunState {
	message := reason
	if message == "" {
		message = err.Error()
	}
	state.Status, state.Error = "waiting", &message
	switch reason {
	case "run-in-progress", "agent-capacity":
		state.CheckAt = new(now.Add(Tick).UnixMilli())
		return state
	case "planning", "dependencies-unfinished":
		if afterDependencies {
			state.Error, state.CheckAt = nil, nil
			return state
		}
	}
	state.Attempts++
	delays := [...]time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}
	transient := reason == "" || reason == "chat-busy" || reason == "conversation-running" || reason == "daemon-unavailable" ||
		reason == "chat-not-running" || reason == "chat-starting"
	if transient && state.Attempts <= len(delays) {
		state.CheckAt = new(now.Add(delays[state.Attempts-1]).UnixMilli())
		return state
	}
	state.Status, state.SettledAt, state.CheckAt = "failed", new(now.UnixMilli()), nil
	return state
}
