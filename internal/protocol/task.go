package protocol

import "encoding/json"

const MaxTaskRepos = 10

type TaskStatus string

const (
	Pending   TaskStatus = "pending"
	Running   TaskStatus = "running"
	Review    TaskStatus = "review"
	Done      TaskStatus = "done"
	Abandoned TaskStatus = "abandoned"
)

func (status TaskStatus) Valid() bool {
	switch status {
	case Pending, Running, Review, Done, Abandoned:
		return true
	}
	return false
}

type TaskRepo struct {
	Path         string          `json:"path"`
	WorktreePath *string         `json:"worktreePath"`
	Branch       *string         `json:"branch"`
	StartRef     *string         `json:"startRef"`
	Start        json.RawMessage `json:"start"`
	Reference    bool            `json:"reference,omitempty"`
}

type Task struct {
	ID             string          `json:"id"`
	Title          string          `json:"title"`
	Slug           *string         `json:"slug"`
	Details        string          `json:"details"`
	Status         TaskStatus      `json:"status"`
	Repos          []TaskRepo      `json:"repos"`
	DependsOn      []string        `json:"dependsOn"`
	AutoRun        bool            `json:"autoRun"`
	Agent          *string         `json:"agent"`
	SquadID        *string         `json:"squadId"`
	DerivedFrom    *string         `json:"derivedFrom"`
	AbandonReason  *string         `json:"abandonReason"`
	Attempts       json.RawMessage `json:"attempts"`
	Source         json.RawMessage `json:"source"`
	SourceSnapshot json.RawMessage `json:"sourceSnapshot"`
	ChannelSource  json.RawMessage `json:"channelSource"`
	Images         json.RawMessage `json:"images"`
	AwaitingInput  bool            `json:"awaitingInput"`
	ConversationID *string         `json:"conversationId"`
	Plan           json.RawMessage `json:"plan"`
	Launch         json.RawMessage `json:"launch"`
	CreatedAt      int64           `json:"createdAt"`
	UpdatedAt      int64           `json:"updatedAt"`
}

type TaskChanged struct {
	Task Task `json:"task"`
}
type TaskDeleted struct {
	ID string `json:"id"`
}

type TaskChannelSource struct {
	ChannelID      string `json:"channelId"`
	RequestID      string `json:"requestId"`
	ConversationID string `json:"conversationId"`
	Platform       string `json:"platform"`
	Tenant         string `json:"tenant"`
	Asker          string `json:"asker"`
	Place          string `json:"place"`
	MessageID      string `json:"messageId"`
	Text           string `json:"text"`
	CreatedAt      int64  `json:"createdAt"`
}
