package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"helico/internal/attachments"
	"helico/internal/channels"
)

type ChannelSettings struct {
	Enabled           bool     `json:"enabled"`
	ProjectPaths      []string `json:"projectPaths"`
	AllowedUsers      []string `json:"allowedUsers"`
	AllowedPlaces     []string `json:"allowedPlaces"`
	AllowDirect       bool     `json:"allowDirect"`
	AllowTaskCreation *bool    `json:"allowTaskCreation,omitempty"`
	DailyPerUser      int      `json:"dailyPerUser"`
	DailyTotal        int      `json:"dailyTotal"`
	MaxConcurrent     int      `json:"maxConcurrent"`
	TurnTimeoutSec    int      `json:"turnTimeoutSec"`
	Tenant            *string  `json:"tenant"`
	TenantName        *string  `json:"tenantName"`
	BotUserID         *string  `json:"botUserId"`
}

func DefaultChannelSettings() ChannelSettings {
	return ChannelSettings{Enabled: true, ProjectPaths: []string{}, AllowedUsers: []string{}, AllowedPlaces: []string{},
		DailyPerUser: 20, DailyTotal: 200, MaxConcurrent: 2, TurnTimeoutSec: 300}
}

type SavedChannel struct {
	ChannelSettings
	ID        string `json:"id"`
	ProfileID string `json:"profileId"`
	Platform  string `json:"platform"`
	CreatedAt int64  `json:"createdAt"`
	UpdatedAt int64  `json:"updatedAt"`
}

const selectChannel = "SELECT id, profile_id, platform, data, created_at, updated_at FROM channels"

func scanChannel(row interface{ Scan(...any) error }) (SavedChannel, error) {
	var channel SavedChannel
	var data string
	if err := row.Scan(&channel.ID, &channel.ProfileID, &channel.Platform, &data, &channel.CreatedAt, &channel.UpdatedAt); err != nil {
		return channel, err
	}
	channel.ChannelSettings = DefaultChannelSettings()
	err := json.Unmarshal([]byte(data), &channel.ChannelSettings)
	return channel, err
}

func (s *Store) Channels(ctx context.Context) ([]SavedChannel, error) {
	rows, err := s.db.QueryContext(ctx, selectChannel+" ORDER BY created_at, rowid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []SavedChannel{}
	for rows.Next() {
		channel, err := scanChannel(rows)
		if err != nil {
			var broken *json.SyntaxError
			var shape *json.UnmarshalTypeError
			if errors.As(err, &broken) || errors.As(err, &shape) {
				continue
			}
			return nil, err
		}
		items = append(items, channel)
	}
	return items, rows.Err()
}

func (s *Store) Channel(ctx context.Context, id string) (SavedChannel, error) {
	return scanChannel(s.db.QueryRowContext(ctx, selectChannel+" WHERE id = ?", id))
}

func (s *Store) SaveChannel(ctx context.Context, channel SavedChannel) error {
	data, err := json.Marshal(channel.ChannelSettings)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO channels (id, profile_id, platform, data, created_at, updated_at)
		VALUES (?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET data = excluded.data, updated_at = excluded.updated_at`,
		channel.ID, channel.ProfileID, channel.Platform, string(data), channel.CreatedAt, channel.UpdatedAt)
	return err
}

func (s *Store) RemoveChannel(ctx context.Context, id string) ([]string, error) {
	var conversations []string
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT conversation_id FROM channel_requests
			WHERE channel_id = ? AND conversation_id IS NOT NULL AND conversation_id != '' UNION
			SELECT DISTINCT conversation_id FROM channel_threads WHERE channel_id = ? AND conversation_id != ''`, id, id)
		if err != nil {
			return err
		}
		for rows.Next() {
			var conversation string
			if err := rows.Scan(&conversation); err != nil {
				rows.Close()
				return err
			}
			conversations = append(conversations, conversation)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		statements := []string{
			"DELETE FROM channel_tool_calls WHERE request_id IN (SELECT id FROM channel_requests WHERE channel_id = ?)",
			"DELETE FROM channel_requests WHERE channel_id = ?",
			"DELETE FROM channel_threads WHERE channel_id = ?",
			"DELETE FROM channel_events WHERE channel_id = ?",
			"DELETE FROM channel_outbox WHERE channel_id = ?",
			"DELETE FROM channels WHERE id = ?",
		}
		for _, statement := range statements {
			if _, err := tx.ExecContext(ctx, statement, id); err != nil {
				return err
			}
		}
		return nil
	})
	return conversations, err
}

type ChannelIngestion struct {
	RequestID string
	Images    []channels.ImageRef
}

const channelOtherFiles = "只支持图片，其他文件请贴文字。"

// TakeChannelEvent commits deduplication, the admission decision and queued work
// together. An error leaves the event unclaimed so the platform can redeliver.
func (s *Store) TakeChannelEvent(ctx context.Context, id string, event channels.Incoming) (ChannelIngestion, error) {
	var taken ChannelIngestion
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		channel, err := scanChannel(tx.QueryRowContext(ctx, selectChannel+" WHERE id = ?", id))
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		now := s.now()
		inserted, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO channel_events VALUES (?, ?, ?, 'received')", id, event.EventKey, now)
		if err != nil {
			return err
		}
		count, err := inserted.RowsAffected()
		if count == 0 || err != nil {
			return err
		}
		outcome := func(value string) error {
			_, err := tx.ExecContext(ctx, "UPDATE channel_events SET outcome = ? WHERE channel_id = ? AND event_key = ?", value, id, event.EventKey)
			return err
		}
		if !channel.Enabled {
			return outcome("dropped:off")
		}
		if event.Ignorable || channel.BotUserID != nil && *channel.BotUserID == event.User {
			return outcome("dropped:ignorable")
		}
		if channel.Tenant == nil || *channel.Tenant != event.Tenant {
			return outcome("dropped:tenant")
		}
		direct := event.Kind == "direct"
		reply := channels.Delivery{Op: "post", Place: event.Place, Thread: event.Thread}
		if !direct && reply.Thread == nil {
			reply.Thread = &event.MessageID
		}
		at := time.UnixMilli(now).In(time.Local)
		day := at.Format(time.DateOnly)
		post := func(request *string, text string) error {
			delivery := reply
			delivery.Text = &text
			return insertChannelOutbox(ctx, tx, id, request, delivery, now)
		}
		if !slices.Contains(channel.AllowedUsers, event.User) || direct && !channel.AllowDirect ||
			!direct && !slices.Contains(channel.AllowedPlaces, event.Place) {
			notice := noChannelAccess(channel.Platform, event.User, event.Place, direct)
			startOfDay := time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, at.Location()).UnixMilli()
			var already bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM channel_outbox
				WHERE channel_id = ? AND request_id IS NULL AND op = 'post' AND created_at >= ? AND
				json_extract(payload, '$.place') = ? AND json_extract(payload, '$.text') = ?)`,
				id, startOfDay, event.Place, notice).Scan(&already); err != nil {
				return err
			}
			if !already {
				if err := post(nil, notice); err != nil {
					return err
				}
			}
			return outcome("refused:acl")
		}
		text := strings.TrimSpace(event.Text)
		images := allowedChannelImages(event.Images)
		if text == "" && len(images) == 0 {
			notice := "没有收到问题内容，请 @ 我并写上要问的事。"
			if event.OtherFiles > 0 {
				notice = channelOtherFiles
			}
			if err := post(nil, notice); err != nil {
				return err
			}
			return outcome("dropped:empty")
		}

		var perUser, total int
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(asker = ?), 0), COUNT(*)
			FROM channel_requests WHERE channel_id = ? AND day = ? AND state != 'refused'`, event.User, id, day).Scan(&perUser, &total); err != nil {
			return err
		}
		state, quota := "queued", ""
		switch {
		case perUser >= channel.DailyPerUser:
			quota = "你今天的提问次数用完了，明天再来。"
		case total >= channel.DailyTotal:
			quota = "今天的提问次数已经用完了，明天再来。"
		}
		requestID := uuid.NewString()
		var threadID, refusal *string
		if quota != "" {
			state, refusal = "refused", channelText("quota")
		} else {
			thread, err := takeChannelThread(ctx, tx, id, event.User, reply, direct, now)
			if err != nil {
				return err
			}
			threadID = &thread
		}
		notes := []string{}
		if event.OtherFiles > 0 {
			notes = append(notes, channelOtherFiles)
		}
		if extra := len(event.Images) - len(images); extra > 0 {
			notes = append(notes, fmt.Sprintf("只看了 %d 张图片，其余的太大、太多或不是支持的格式。", len(images)))
		}
		noteJSON, _ := json.Marshal(notes)
		if _, err := tx.ExecContext(ctx, `INSERT INTO channel_requests (id, channel_id, thread_id, asker, tenant, place,
			direct, message_id, text, notes, state, refusal, day, created_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			requestID, id, threadID, event.User, event.Tenant, event.Place, direct, event.MessageID, text, string(noteJSON), state, refusal, day, now); err != nil {
			return err
		}
		if quota != "" {
			if err := post(&requestID, quota); err != nil {
				return err
			}
			return outcome("refused:quota")
		}
		if channel.Platform != "dingtalk" {
			reaction := channels.Delivery{Op: "react", Place: event.Place, Target: &event.MessageID, Emoji: channelText("eyes")}
			if err := insertChannelOutbox(ctx, tx, id, &requestID, reaction, now); err != nil {
				return err
			}
		}
		taken = ChannelIngestion{RequestID: requestID, Images: images}
		return outcome("accepted")
	})
	return taken, err
}

func noChannelAccess(platform, user, place string, direct bool) string {
	// Only platform IDs from the event appear in the notice. Keep them inert in
	// both Slack's link syntax and Markdown code.
	clean := strings.NewReplacer("`", "", "\r", "", "\n", "", "<", "", ">", "")
	user, place = clean.Replace(user), clean.Replace(place)
	if platform == "slack" {
		user, place = strings.ReplaceAll(user, "&", "&amp;"), strings.ReplaceAll(place, "&", "&amp;")
	}
	notice := "你没有向我提问的权限。要开通，把你的 ID `" + user + "`"
	if !direct {
		notice += " 和这里的 ID `" + place + "`"
	}
	return notice + " 发给我的主人。"
}

func allowedChannelImages(refs []channels.ImageRef) []channels.ImageRef {
	images := make([]channels.ImageRef, 0, min(len(refs), 4))
	for _, ref := range refs {
		if !slices.Contains([]string{"image/png", "image/jpeg", "image/gif", "image/webp"}, ref.MIME) || ref.Bytes > attachments.MaxBytes {
			continue
		}
		if slices.ContainsFunc(images, func(image channels.ImageRef) bool { return image.Ref == ref.Ref }) {
			continue
		}
		images = append(images, ref)
		if len(images) == 4 {
			break
		}
	}
	return images
}

func takeChannelThread(ctx context.Context, tx *sql.Tx, channel, asker string, reply channels.Delivery, direct bool, now int64) (string, error) {
	key := reply.Place
	if !direct {
		key += ":" + *reply.Thread
	}
	// Keep the row id for older requests, while clearing the live conversation
	// after four hours so a stale direct conversation cannot shape the new turn.
	var id string
	err := tx.QueryRowContext(ctx, `INSERT INTO channel_threads (id, channel_id, thread_key, asker,
		conversation_id, reply_place, reply_thread, last_at) VALUES (?, ?, ?, ?, '', ?, ?, ?)
		ON CONFLICT(channel_id, thread_key, asker) DO UPDATE SET
			conversation_id = CASE WHEN ? AND excluded.last_at - last_at > ? THEN '' ELSE conversation_id END,
			reply_place = excluded.reply_place, reply_thread = excluded.reply_thread, last_at = excluded.last_at RETURNING id`,
		uuid.NewString(), channel, key, asker, reply.Place, reply.Thread, now, direct, (4 * time.Hour).Milliseconds()).Scan(&id)
	return id, err
}

func insertChannelOutbox(ctx context.Context, tx *sql.Tx, channel string, request *string, delivery channels.Delivery, at int64) error {
	payload, err := json.Marshal(delivery)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO channel_outbox
		(id, channel_id, request_id, op, payload, state, attempts, next_at, created_at) VALUES (?,?,?,?,?,'pending',0,?,?)`,
		uuid.NewString(), channel, request, delivery.Op, string(payload), at, at)
	return err
}

type ChannelOutboxRow struct {
	channels.Delivery
	ChannelID string
	Platform  string
	Attempts  int
	NextAt    int64
}

func (s *Store) ChannelOutbox(ctx context.Context) ([]ChannelOutboxRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT o.id, o.channel_id, c.platform, o.op, o.payload, o.attempts, o.next_at
		FROM channel_outbox o INNER JOIN channels c ON c.id = o.channel_id WHERE o.state = 'pending'
		ORDER BY o.created_at, o.rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []ChannelOutboxRow
	for rows.Next() {
		var row ChannelOutboxRow
		var id, op, payload string
		if err := rows.Scan(&id, &row.ChannelID, &row.Platform, &op, &payload, &row.Attempts, &row.NextAt); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(payload), &row.Delivery) != nil || row.Place == "" || op != "post" && op != "react" {
			continue
		}
		row.OutboxID, row.Op = id, op
		pending = append(pending, row)
	}
	return pending, rows.Err()
}

func (s *Store) ChannelDeliveryResult(ctx context.Context, row ChannelOutboxRow, result channels.DeliverResult, now int64) error {
	switch {
	case result.OK:
		_, err := s.db.ExecContext(ctx, "UPDATE channel_outbox SET state = 'sent', platform_id = ? WHERE id = ? AND state = 'pending'",
			result.PlatformID, row.OutboxID)
		return err
	case row.Op == "react" || row.Attempts >= 4:
		_, err := s.db.ExecContext(ctx, "UPDATE channel_outbox SET state = 'failed', attempts = attempts + 1 WHERE id = ? AND state = 'pending'", row.OutboxID)
		return err
	default:
		delay := int64(1000) << min(max(row.Attempts+1, 1), 6)
		if result.RetryAfterMS != nil {
			delay = min(max(*result.RetryAfterMS, 0), 3600000)
		}
		_, err := s.db.ExecContext(ctx, "UPDATE channel_outbox SET attempts = attempts + 1, next_at = ? WHERE id = ? AND state = 'pending'",
			now+delay, row.OutboxID)
		return err
	}
}

type ChannelRequest struct {
	ID             string  `json:"id"`
	ChannelID      string  `json:"channelId"`
	Asker          string  `json:"asker"`
	Place          string  `json:"place"`
	Direct         bool    `json:"direct"`
	Text           string  `json:"text"`
	Images         int     `json:"images"`
	State          string  `json:"state"`
	Refusal        *string `json:"refusal"`
	Error          *string `json:"error"`
	ErrorReason    *string `json:"errorReason"`
	Redacted       bool    `json:"redacted"`
	ConversationID *string `json:"conversationId"`
	CreatedAt      int64   `json:"createdAt"`
	StartedAt      *int64  `json:"startedAt"`
	EndedAt        *int64  `json:"endedAt"`
	TotalTokens    *int64  `json:"totalTokens"`
	ToolCalls      int     `json:"toolCalls"`
}

func (s *Store) ChannelRequests(ctx context.Context, channel string, before float64, limit int) ([]ChannelRequest, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.id, r.channel_id, r.asker, r.place, r.direct, r.text,
		CASE WHEN json_valid(r.images) THEN CASE WHEN json_type(r.images) = 'array'
			AND NOT EXISTS (SELECT 1 FROM json_each(r.images) WHERE type != 'text')
			THEN json_array_length(r.images) ELSE 0 END ELSE 0 END,
		r.state, r.refusal, r.error, r.error_reason, r.redacted, r.conversation_id, r.created_at,
		r.started_at, r.ended_at, r.total_tokens, (SELECT COUNT(*) FROM channel_tool_calls WHERE request_id = r.id)
		FROM channel_requests r WHERE r.channel_id = ? AND r.created_at < ? ORDER BY r.created_at DESC, r.rowid DESC LIMIT ?`,
		channel, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := []ChannelRequest{}
	for rows.Next() {
		var request ChannelRequest
		if err := rows.Scan(&request.ID, &request.ChannelID, &request.Asker, &request.Place, &request.Direct,
			&request.Text, &request.Images, &request.State, &request.Refusal, &request.Error, &request.ErrorReason,
			&request.Redacted, &request.ConversationID, &request.CreatedAt, &request.StartedAt, &request.EndedAt,
			&request.TotalTokens, &request.ToolCalls); err != nil {
			return nil, err
		}
		records = append(records, request)
	}
	return records, rows.Err()
}

type ChannelToolCall struct {
	Tool   string `json:"tool"`
	Target string `json:"target"`
	Bytes  int    `json:"bytes"`
	At     int64  `json:"at"`
}

func (s *Store) ChannelToolCalls(ctx context.Context, requestID string) ([]ChannelToolCall, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT tool, target, bytes, at FROM channel_tool_calls WHERE request_id = ? ORDER BY id", requestID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ChannelToolCall{}
	for rows.Next() {
		var call ChannelToolCall
		if err := rows.Scan(&call.Tool, &call.Target, &call.Bytes, &call.At); err != nil {
			return nil, err
		}
		items = append(items, call)
	}
	return items, rows.Err()
}

func (s *Store) ChannelImages(ctx context.Context, requestID string, images []string, lost int) error {
	body, err := json.Marshal(images)
	if err != nil {
		return err
	}
	if lost == 0 {
		_, err = s.db.ExecContext(ctx, "UPDATE channel_requests SET images = ? WHERE id = ? AND state = 'queued'", string(body), requestID)
	} else {
		_, err = s.db.ExecContext(ctx, `UPDATE channel_requests SET images = ?, notes = json_insert(notes, '$[#]', ?)
			WHERE id = ? AND state = 'queued'`, string(body), fmt.Sprintf("有 %d 张图片没读到。", lost), requestID)
	}
	return err
}

func (s *Store) RecoverChannelRequests(ctx context.Context) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		const notice = "我刚才重启了，这个问题没答完，请再问一次。"
		now := s.now()
		rows, err := tx.QueryContext(ctx, `SELECT r.id, r.channel_id, t.reply_place, t.reply_thread FROM channel_requests r
			INNER JOIN channel_threads t ON t.id = r.thread_id INNER JOIN channels c ON c.id = r.channel_id WHERE r.state = 'running'`)
		if err != nil {
			return err
		}
		type interrupted struct {
			id, channel, place string
			thread             *string
		}
		var requests []interrupted
		for rows.Next() {
			var request interrupted
			if err := rows.Scan(&request.id, &request.channel, &request.place, &request.thread); err != nil {
				rows.Close()
				return err
			}
			requests = append(requests, request)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, request := range requests {
			delivery := channels.Delivery{Op: "post", Place: request.place, Thread: request.thread, Text: channelText(notice)}
			if err := insertChannelOutbox(ctx, tx, request.channel, &request.id, delivery, now); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, "UPDATE channel_requests SET state = 'failed', refusal = 'restarted', error = ?, ended_at = ? WHERE state = 'running'", notice, now)
		return err
	})
}

// DeleteChannelConversation only deletes a conversation managed by a channel.
func (s *Store) DeleteChannelConversation(ctx context.Context, id string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		var isChannel bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM conversations WHERE id = ? AND channel IS NOT NULL)", id).Scan(&isChannel); err != nil || !isChannel {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM conversation_todos WHERE conversation_id = ?", id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM conversations WHERE id = ? AND channel IS NOT NULL", id)
		return err
	})
}

func channelText(text string) *string { return &text }

type ChannelToolContext struct {
	ChannelID, RequestID, ConversationID  string
	Asker, Place, Tenant, MessageID, Text string
	Direct                                bool
	CreatedAt                             int64
}

func (s *Store) ChannelToolContext(ctx context.Context, id string) (ChannelToolContext, error) {
	var scope ChannelToolContext
	err := s.db.QueryRowContext(ctx, `SELECT r.channel_id, r.id, r.conversation_id, r.asker, r.place, r.tenant,
		r.message_id, r.text, r.direct, r.created_at FROM channel_requests r INNER JOIN conversations c
		ON r.conversation_id = c.id AND json_valid(c.channel) AND json_extract(c.channel, '$.channelId') = r.channel_id
		WHERE c.id = ? AND r.state = 'running' ORDER BY r.started_at DESC, r.rowid DESC LIMIT 1`, id).
		Scan(&scope.ChannelID, &scope.RequestID, &scope.ConversationID, &scope.Asker, &scope.Place, &scope.Tenant,
			&scope.MessageID, &scope.Text, &scope.Direct, &scope.CreatedAt)
	return scope, err
}

func (s *Store) AddChannelToolCall(ctx context.Context, id, name, target string, size int) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO channel_tool_calls (request_id, tool, target, bytes, at)
		SELECT id, ?, ?, ?, ? FROM channel_requests WHERE id = ?`, name, target, size, s.now(), id)
	return err
}

type ChannelTurn struct {
	ID, ChannelID, ThreadID, Asker, Text, Place, Tenant string
	ConversationID                                      string
	Images, Notes                                       []string
	Direct                                              bool
}

func (s *Store) QueuedChannelTurns(ctx context.Context) ([]ChannelTurn, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.id, r.channel_id, t.id, r.asker, r.text,
		r.place, r.tenant, r.direct, r.images, r.notes, t.conversation_id
		FROM channel_requests r JOIN channel_threads t ON t.id = r.thread_id
		WHERE r.state = 'queued' AND NOT EXISTS(SELECT 1 FROM channel_requests busy
			WHERE busy.thread_id = t.id AND busy.state = 'running')
		ORDER BY r.created_at, r.rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	turns := []ChannelTurn{}
	for rows.Next() {
		var turn ChannelTurn
		var images, notes string
		if err := rows.Scan(&turn.ID, &turn.ChannelID, &turn.ThreadID, &turn.Asker, &turn.Text,
			&turn.Place, &turn.Tenant, &turn.Direct, &images, &notes, &turn.ConversationID); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(images), &turn.Images)
		_ = json.Unmarshal([]byte(notes), &turn.Notes)
		turns = append(turns, turn)
	}
	return turns, rows.Err()
}

func (s *Store) StartChannelTurn(ctx context.Context, turn ChannelTurn, launch ChatLaunch, limit int) (bool, error) {
	started := false
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		now := s.now()
		result, err := tx.ExecContext(ctx, `UPDATE channel_requests SET state = 'running', conversation_id = ?, started_at = ?
			WHERE id = ? AND state = 'queued' AND NOT EXISTS(SELECT 1 FROM channel_requests WHERE thread_id = ? AND state = 'running')
			AND (SELECT COUNT(*) FROM channel_requests WHERE channel_id = ? AND state = 'running') < ?`,
			launch.ConversationID, now, turn.ID, turn.ThreadID, turn.ChannelID, limit)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil || count == 0 {
			return err
		}
		if launch.Channel != nil {
			_, err = tx.ExecContext(ctx, `INSERT INTO conversations (id, title, title_locked, agent, workspace_path,
				managed_workspace, project_paths, workspace_read_only, chat_options, created_at, updated_at,
				agent_profile, model_provider, channel) VALUES (?, ?, 1, ?, ?, 1, '[]', 1, ?, ?, ?, ?, ?, ?)`,
				launch.ConversationID, launch.Title, launch.Agent, launch.CWD, string(launch.ChatOptions), now, now,
				string(launch.Profile), launch.ModelProvider, string(launch.Channel))
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, "UPDATE channel_threads SET conversation_id = ? WHERE id = ?", launch.ConversationID, turn.ThreadID); err != nil {
				return err
			}
		}
		started = true
		return nil
	})
	return started && err == nil, err
}

type ChannelTurnResult struct {
	State          string
	Detail, Reason *string
	Redacted       bool
	TotalTokens    *int64
	Messages       []string
}

func (s *Store) FinishChannelTurn(ctx context.Context, turn ChannelTurn, result ChannelTurnResult) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		now := s.now()
		updated, err := tx.ExecContext(ctx, `UPDATE channel_requests SET state = ?, error = ?, error_reason = ?,
			ended_at = ?, redacted = ?, total_tokens = ? WHERE id = ? AND state IN ('running', 'queued')`,
			result.State, result.Detail, result.Reason, now, result.Redacted, result.TotalTokens, turn.ID)
		if err != nil {
			return err
		}
		count, err := updated.RowsAffected()
		if err != nil || count == 0 || len(result.Messages) == 0 {
			return err
		}
		var reply channels.Delivery
		reply.Op = "post"
		if err := tx.QueryRowContext(ctx, `SELECT reply_place, reply_thread FROM channel_threads WHERE id = ?`,
			turn.ThreadID).Scan(&reply.Place, &reply.Thread); err != nil {
			return err
		}
		for _, part := range result.Messages {
			reply.Text = &part
			if err := insertChannelOutbox(ctx, tx, turn.ChannelID, &turn.ID, reply, now); err != nil {
				return err
			}
		}
		return nil
	})
}
