package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"helico/internal/protocol"
)

const DefaultDiscussionRequirements = "- 观点要具体，给出理由；不确定的地方直接说不确定。\n- 每次发言尽量控制在 600 字以内，除非主题确实需要更多。"

type Discussion struct {
	Meeting       *DiscussionMeeting `json:"meeting,omitempty"`
	RoundRoster   []string           `json:"roundRoster,omitempty"`
	EndReason     *string            `json:"endReason,omitempty"`
	ID            string             `json:"id"`
	Title         string             `json:"title"`
	Topic         string             `json:"topic"`
	Format        string             `json:"format"`
	Requirements  string             `json:"requirements"`
	ProjectPaths  json.RawMessage    `json:"projectPaths"`
	Members       []DiscussionMember `json:"members"`
	FormerMembers []DiscussionMember `json:"formerMembers"`
	ChairID       string             `json:"chairId"`
	MaxRounds     int                `json:"maxRounds"`
	Anonymous     bool               `json:"anonymous"`
	State         string             `json:"state"`
	Step          *string            `json:"step"`
	Round         int                `json:"round"`
	LastRound     int                `json:"lastRound"`
	TopicStart    int                `json:"topicStart"`
	PinnedAt      *int64             `json:"pinnedAt"`
	ArchivedAt    *int64             `json:"archivedAt"`
	CreatedAt     int64              `json:"createdAt"`
	UpdatedAt     int64              `json:"updatedAt"`
}

type DiscussionMember struct {
	PermissionMode     *string `json:"permissionMode,omitempty"`
	ID                 string  `json:"id"`
	ConversationID     string  `json:"conversationId"`
	Agent              string  `json:"agent"`
	ModelProvider      *string `json:"modelProvider"`
	Model              *string `json:"model"`
	Effort             *string `json:"effort"`
	Name               string  `json:"name"`
	Role               string  `json:"role"`
	Status             string  `json:"status"`
	ReconnectingPostID string  `json:"reconnectingPostId,omitempty"`
	Position           int     `json:"position"`
}

type DiscussionPost struct {
	Media        *DiscussionMedia `json:"media,omitempty"`
	Quoted       *DiscussionPost  `json:"-"`
	ReplyTo      *string          `json:"replyTo,omitempty"`
	Stance       *string          `json:"stance,omitempty"`
	ID           string           `json:"id"`
	DiscussionID string           `json:"discussionId"`
	Sequence     int              `json:"sequence"`
	Round        int              `json:"round"`
	MemberID     *string          `json:"memberId"`
	Kind         string           `json:"kind"`
	Text         string           `json:"text"`
	Mentions     json.RawMessage  `json:"mentions"`
	Delivered    []string         `json:"-"`
	Topic        bool             `json:"topic"`
	State        string           `json:"state"`
	Stage        *string          `json:"stage"`
	Version      *int             `json:"version"`
	Verdict      *string          `json:"verdict"`
	Error        *string          `json:"error"`
	CreatedAt    int64            `json:"createdAt"`
	UpdatedAt    int64            `json:"updatedAt"`
}

func (s *Store) Discussions(ctx context.Context, id string) ([]Discussion, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, title, topic, format, COALESCE(requirements, ?),
		project_paths, chair_id, max_rounds, anonymous, state, step, round, last_round, topic_start,
		pinned_at, archived_at, created_at, updated_at, meeting_options, round_roster, end_reason
		FROM discussions WHERE (? = '' OR id = ?) ORDER BY pinned_at IS NULL, pinned_at DESC, updated_at DESC`,
		DefaultDiscussionRequirements, id, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := []Discussion{}
	for rows.Next() {
		var d Discussion
		var paths, meeting sql.NullString
		var roster string
		if err := rows.Scan(&d.ID, &d.Title, &d.Topic, &d.Format, &d.Requirements, &paths, &d.ChairID,
			&d.MaxRounds, &d.Anonymous, &d.State, &d.Step, &d.Round, &d.LastRound, &d.TopicStart,
			&d.PinnedAt, &d.ArchivedAt, &d.CreatedAt, &d.UpdatedAt, &meeting, &roster, &d.EndReason); err != nil {
			return nil, err
		}
		if meeting.Valid {
			if err := json.Unmarshal([]byte(meeting.String), &d.Meeting); err != nil {
				return nil, err
			}
		}
		if err := json.Unmarshal([]byte(roster), &d.RoundRoster); err != nil {
			return nil, err
		}
		d.ProjectPaths = readJSON(paths, "[]", "[", "discussion projects")
		d.Members, d.FormerMembers = []DiscussionMember{}, []DiscussionMember{}
		all = append(all, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if id != "" && len(all) == 0 {
		return nil, protocol.Reject("discussion-not-found", "no discussion "+id)
	}

	for index := range all {
		if err := s.readDiscussionMembers(ctx, &all[index]); err != nil {
			return nil, err
		}
	}
	return all, nil
}

func (s *Store) readDiscussionMembers(ctx context.Context, d *Discussion) error {
	rows, err := s.db.QueryContext(ctx, `SELECT m.id, m.conversation_id, m.agent, m.model_provider, m.model, m.effort,
		m.name, m.role, m.position, m.removed_at,
		CASE WHEN c.workspace_read_only = 0 AND json_valid(c.chat_options) THEN json_extract(c.chat_options, '$.permissionMode') END, EXISTS(SELECT 1 FROM discussion_posts p
			WHERE p.discussion_id = m.discussion_id AND p.member_id = m.id AND p.state = 'pending')
		FROM discussion_members m LEFT JOIN conversations c ON c.id = m.conversation_id WHERE m.discussion_id = ? ORDER BY m.position`, d.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var member DiscussionMember
		var removedAt *int64
		var pending bool
		if err := rows.Scan(&member.ID, &member.ConversationID, &member.Agent, &member.ModelProvider, &member.Model,
			&member.Effort, &member.Name, &member.Role, &member.Position, &removedAt, &member.PermissionMode, &pending); err != nil {
			return err
		}
		member.Status = "idle"
		if removedAt != nil {
			d.FormerMembers = append(d.FormerMembers, member)
			continue
		}
		if pending {
			member.Status = "working"
		}
		d.Members = append(d.Members, member)
	}
	return rows.Err()
}

func (s *Store) DiscussionPosts(ctx context.Context, id string) ([]DiscussionPost, error) {
	var exists int
	if err := s.db.QueryRowContext(ctx, "SELECT 1 FROM discussions WHERE id = ?", id).Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, protocol.Reject("discussion-not-found", "no discussion "+id)
		}
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, discussion_id, sequence, round, member_id, kind, text,
		mentions, topic, state, stage, version, verdict, error, created_at, updated_at, delivered, reply_to, stance, media
		FROM discussion_posts WHERE discussion_id = ? ORDER BY sequence`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	posts := []DiscussionPost{}
	for rows.Next() {
		var post DiscussionPost
		var mentions, delivered, media sql.NullString
		if err := rows.Scan(&post.ID, &post.DiscussionID, &post.Sequence, &post.Round, &post.MemberID, &post.Kind,
			&post.Text, &mentions, &post.Topic, &post.State, &post.Stage, &post.Version, &post.Verdict, &post.Error,
			&post.CreatedAt, &post.UpdatedAt, &delivered, &post.ReplyTo, &post.Stance, &media); err != nil {
			return nil, err
		}
		if media.Valid {
			if err := json.Unmarshal([]byte(media.String), &post.Media); err != nil {
				return nil, err
			}
		}
		post.Mentions = readJSON(mentions, "[]", "[", "discussion mentions")
		_ = json.Unmarshal(readJSON(delivered, "[]", "[", "discussion delivery"), &post.Delivered)
		posts = append(posts, post)
	}
	return posts, rows.Err()
}

func (s *Store) DiscussionArchived(ctx context.Context, id string) (bool, error) {
	var archived bool
	err := s.db.QueryRowContext(ctx, "SELECT archived_at IS NOT NULL FROM discussions WHERE id=?", id).Scan(&archived)
	return archived, err
}
