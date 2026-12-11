package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"helico/internal/protocol"
)

func (s *Store) CreateDiscussion(ctx context.Context, discussion Discussion, launches []ChatLaunch, picked []string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		now := s.now()
		var meeting *string
		if discussion.Meeting != nil {
			data, err := json.Marshal(discussion.Meeting)
			if err != nil {
				return err
			}
			meeting = new(string(data))
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO discussions
			(id,title,topic,format,requirements,project_paths,chair_id,max_rounds,anonymous,state,last_round,created_at,updated_at,meeting_options)
			VALUES (?,?,?,?,?,?,?,?,?,'running',?,?,?,?)`, discussion.ID, discussion.Title, discussion.Topic, discussion.Format, discussion.Requirements,
			string(discussion.ProjectPaths), discussion.ChairID, discussion.MaxRounds, discussion.Anonymous, discussion.LastRound, now, now, meeting); err != nil {
			return err
		}
		for index, member := range discussion.Members {
			if err := insertDiscussionMember(ctx, tx, discussion, member, launches[index], now); err != nil {
				return err
			}
		}
		for _, path := range picked {
			if _, err := tx.ExecContext(ctx, `INSERT INTO known_repos(path,used_at) VALUES (?,?)
				ON CONFLICT(path) DO UPDATE SET used_at=excluded.used_at`, path, now); err != nil {
				return err
			}
		}
		return nil
	})
}

func insertDiscussionMember(ctx context.Context, tx *sql.Tx, discussion Discussion, member DiscussionMember, launch ChatLaunch, now int64) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO discussion_members
		(id,discussion_id,position,conversation_id,agent,model_provider,model,effort,name,role) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		member.ID, discussion.ID, member.Position, member.ConversationID, member.Agent,
		member.ModelProvider, member.Model, member.Effort, member.Name, member.Role); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO conversations
		(id,title,title_locked,agent,workspace_path,managed_workspace,project_paths,chat_options,discussion_id,workspace_read_only,
			model_provider,created_at,updated_at) VALUES (?,?,1,?,?,?,?,?,?,?,?,?,?)`,
		member.ConversationID, launch.Title, member.Agent, launch.CWD, launch.Managed,
		string(discussion.ProjectPaths), string(launch.ChatOptions), discussion.ID, launch.WorkspaceReadOnly, member.ModelProvider, now, now)
	return err
}

func (s *Store) UpdateDiscussionProgress(ctx context.Context, id, state string, step *string, round, lastRound int) error {
	_, err := s.db.ExecContext(ctx, "UPDATE discussions SET state=?,step=?,round=?,last_round=?,updated_at=? WHERE id=?",
		state, step, round, lastRound, s.now(), id)
	return err
}

func (s *Store) RequestDiscussionConclusion(ctx context.Context, id string, round int) error {
	_, err := s.db.ExecContext(ctx, "UPDATE discussions SET state='running',last_round=?,end_reason='manual',updated_at=? WHERE id=?", round, s.now(), id)
	return err
}

func insertDiscussionPost(ctx context.Context, tx *sql.Tx, post *DiscussionPost, now int64) error {
	post.CreatedAt, post.UpdatedAt = now, now
	var media *string
	if post.Media != nil {
		data, err := json.Marshal(post.Media)
		if err != nil {
			return err
		}
		media = new(string(data))
	}
	return tx.QueryRowContext(ctx, `INSERT INTO discussion_posts
		(id,discussion_id,sequence,round,member_id,kind,text,mentions,topic,state,stage,version,verdict,created_at,updated_at,reply_to,media)
		VALUES (?,?,(SELECT COALESCE(MAX(sequence),0)+1 FROM discussion_posts WHERE discussion_id=?),?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		RETURNING sequence`, post.ID, post.DiscussionID, post.DiscussionID, post.Round, post.MemberID, post.Kind, post.Text,
		string(post.Mentions), post.Topic, post.State, post.Stage, post.Version, post.Verdict, now, now, post.ReplyTo, media).Scan(&post.Sequence)
}

func (s *Store) StartDiscussionPosts(ctx context.Context, d Discussion, step string, round int, posts []DiscussionPost) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		now := s.now()
		roster, err := json.Marshal(d.RoundRoster)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE discussions SET state=?,step=?,round=?,last_round=?,round_roster=?,end_reason=?,updated_at=? WHERE id=?`,
			d.State, step, round, d.LastRound, string(roster), d.EndReason, now, d.ID); err != nil {
			return err
		}
		for index := range posts {
			if err := insertDiscussionPost(ctx, tx, &posts[index], now); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) SettleDiscussionPost(ctx context.Context, id, conversation, text string, failure, verdict, stance *string) (*DiscussionPost, error) {
	var post DiscussionPost
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		now, state := s.now(), "done"
		if failure != nil {
			state = "failed"
		}
		row := tx.QueryRowContext(ctx, `UPDATE discussion_posts SET text=?,state=?,error=?,
			stance=CASE WHEN kind IN ('opening','rebuttal') AND stage IS NULL AND ?='done' THEN ? END,
			verdict=CASE WHEN stage='review' AND ? IS NULL THEN ? ELSE NULL END,updated_at=?
			WHERE id=? AND state='pending' AND member_id IN (SELECT id FROM discussion_members WHERE conversation_id=?)
			RETURNING discussion_id,sequence,round,member_id,kind,mentions,topic,stage,version,created_at,verdict,reply_to,stance`,
			text, state, failure, state, stance, failure, verdict, now, id, conversation)
		var mentions sql.NullString
		if err := row.Scan(&post.DiscussionID, &post.Sequence, &post.Round, &post.MemberID, &post.Kind, &mentions,
			&post.Topic, &post.Stage, &post.Version, &post.CreatedAt, &post.Verdict, &post.ReplyTo, &post.Stance); err != nil {
			return err
		}
		post.ID, post.Text, post.State, post.Error, post.UpdatedAt = id, text, state, failure, now
		post.Mentions = readJSON(mentions, "[]", "[", "discussion mentions")
		_, err := tx.ExecContext(ctx, "UPDATE discussions SET updated_at=? WHERE id=?", now, post.DiscussionID)
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &post, err
}

func (s *Store) ActiveDiscussionIDs(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM discussions d WHERE archived_at IS NULL AND
		(state IN ('running','pausing') OR EXISTS(SELECT 1 FROM discussion_posts p WHERE p.discussion_id=d.id AND p.state='pending'))
		ORDER BY created_at,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) MarkDiscussionDelivery(ctx context.Context, member string, posts []DiscussionPost) error {
	if len(posts) == 0 {
		return nil
	}
	return s.transaction(ctx, func(tx *sql.Tx) error {
		for _, post := range posts {
			if _, err := tx.ExecContext(ctx, `UPDATE discussion_posts SET delivered=json_insert(delivered,'$[#]',?)
				WHERE id=? AND NOT EXISTS(SELECT 1 FROM json_each(delivered) WHERE value=?)`, member, post.ID, member); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) AddDiscussionPost(ctx context.Context, post DiscussionPost) (DiscussionPost, error) {
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		now := s.now()
		var archived *int64
		if err := tx.QueryRowContext(ctx, "SELECT archived_at FROM discussions WHERE id=?", post.DiscussionID).Scan(&archived); err != nil {
			return err
		}
		if archived != nil {
			return protocol.Reject("discussion-archived", "take the discussion out of the archive first")
		}
		if err := insertDiscussionPost(ctx, tx, &post, now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE discussions SET updated_at=? WHERE id=?", now, post.DiscussionID)
		return err
	})
	return post, err
}

func (s *Store) SetDiscussionTitle(ctx context.Context, id, title string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE discussions SET title=?,updated_at=? WHERE id=?", title, s.now(), id)
	return err
}

func (s *Store) SetDiscussionPinned(ctx context.Context, id string, pinned bool) error {
	var at *int64
	if pinned {
		at = new(s.now())
	}
	_, err := s.db.ExecContext(ctx, "UPDATE discussions SET pinned_at=? WHERE id=?", at, id)
	return err
}

func (s *Store) SetDiscussionArchived(ctx context.Context, id string, archived bool) error {
	var at *int64
	if archived {
		at = new(s.now())
	}
	_, err := s.db.ExecContext(ctx, "UPDATE discussions SET archived_at=? WHERE id=?", at, id)
	return err
}

func (s *Store) NewDiscussionTopic(ctx context.Context, d Discussion, post DiscussionPost) (DiscussionPost, error) {
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		now := s.now()
		if err := insertDiscussionPost(ctx, tx, &post, now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE discussions SET state='running',step=NULL,end_reason=NULL,round_roster='[]',title=?,topic_start=?,last_round=?,updated_at=? WHERE id=?`,
			d.Title, d.Round, d.Round+d.MaxRounds, now, d.ID)
		return err
	})
	return post, err
}

func (s *Store) DeleteDiscussion(ctx context.Context, id string) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM discussion_posts WHERE discussion_id=?", id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM discussion_members WHERE discussion_id=?", id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM discussions WHERE id=?", id)
		return err
	})
}

func (s *Store) AddDiscussionReplies(ctx context.Context, posts []DiscussionPost) error {
	return s.transaction(ctx, func(tx *sql.Tx) error {
		now := s.now()
		for index := range posts {
			if err := insertDiscussionPost(ctx, tx, &posts[index], now); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) AddDiscussionMember(ctx context.Context, d Discussion, member DiscussionMember, launch ChatLaunch, notice DiscussionPost) (DiscussionPost, error) {
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		now := s.now()
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(position),-1)+1 FROM discussion_members WHERE discussion_id=?", d.ID).
			Scan(&member.Position); err != nil {
			return err
		}
		if err := insertDiscussionMember(ctx, tx, d, member, launch, now); err != nil {
			return err
		}
		if err := insertDiscussionPost(ctx, tx, &notice, now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE discussions SET updated_at=? WHERE id=?", now, d.ID)
		return err
	})
	return notice, err
}

func (s *Store) RemoveDiscussionMember(ctx context.Context, d Discussion, member DiscussionMember, stopped []string, notice DiscussionPost) (DiscussionPost, error) {
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		now := s.now()
		ids, err := conversationTree(ctx, tx, member.ConversationID, false)
		if err != nil {
			return err
		}
		if !slices.Equal(ids, stopped) {
			return protocol.Reject("conversation-running", "the conversation's members changed while being stopped")
		}
		if err := deleteStoppedChats(ctx, tx, stopped); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE discussion_members SET removed_at=? WHERE id=? AND discussion_id=?", now, member.ID, d.ID); err != nil {
			return err
		}
		if err := insertDiscussionPost(ctx, tx, &notice, now); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE discussions SET updated_at=? WHERE id=?", now, d.ID)
		return err
	})
	return notice, err
}

func (s *Store) SetDiscussionProjects(ctx context.Context, d Discussion, projects, picked []string, starts map[string]string, notice DiscussionPost) (DiscussionPost, error) {
	encoded, err := json.Marshal(projects)
	if err != nil {
		return notice, err
	}
	err = s.transaction(ctx, func(tx *sql.Tx) error {
		now := s.now()
		for _, member := range d.Members {
			var saved sql.NullString
			if err := tx.QueryRowContext(ctx, "SELECT project_starts FROM conversations WHERE id=? AND discussion_id=?",
				member.ConversationID, d.ID).Scan(&saved); err != nil {
				return err
			}
			references := map[string]string{}
			_ = json.Unmarshal(readJSON(saved, "{}", "{", "project_starts"), &references)
			for project, head := range starts {
				if references[project] == "" {
					references[project] = head
				}
			}
			startRefs, err := json.Marshal(references)
			if err != nil {
				return err
			}
			changed, err := changedRows(tx.ExecContext(ctx, `UPDATE conversations SET project_paths=?,project_starts=?,updated_at=?
				WHERE id=? AND discussion_id=? AND session_id IS NULL AND workspace_path=?`, string(encoded), string(startRefs), now,
				member.ConversationID, d.ID, projects[0]))
			if err != nil {
				return err
			}
			if !changed {
				return protocol.Reject("conversation-running", "conversation-running")
			}
		}
		for _, path := range picked {
			if _, err := tx.ExecContext(ctx, `INSERT INTO known_repos(path,used_at) VALUES (?,?)
				ON CONFLICT(path) DO UPDATE SET used_at=excluded.used_at`, path, now); err != nil {
				return err
			}
		}
		if err := insertDiscussionPost(ctx, tx, &notice, now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE discussions SET project_paths=?,updated_at=? WHERE id=?", string(encoded), now, d.ID)
		return err
	})
	return notice, err
}

func (s *Store) FinishDiscussionDraft(ctx context.Context, post DiscussionPost, reason string) (DiscussionPost, error) {
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		now := s.now()
		if err := insertDiscussionPost(ctx, tx, &post, now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE discussions SET state='done',step='summary',end_reason=?,updated_at=? WHERE id=?", reason, now, post.DiscussionID)
		return err
	})
	return post, err
}

func (s *Store) FinishDiscussionReport(ctx context.Context, id, reason string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE discussions SET state='done',step='summary',end_reason=?,updated_at=? WHERE id=?", reason, s.now(), id)
	return err
}
