package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"helico/internal/protocol"
)

const MaxBookmarks = 5000

type BookmarkFields struct {
	Title  string  `json:"title"`
	URL    string  `json:"url"`
	Folder *string `json:"folder"`
}

type Bookmark struct {
	BookmarkFields
	ID        string `json:"id"`
	CreatedAt int64  `json:"createdAt"`
}

const bookmarkColumns = `id, title, url, folder, created_at`

func (s *Store) Bookmarks(ctx context.Context) ([]Bookmark, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+bookmarkColumns+` FROM bookmarks ORDER BY created_at, rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Bookmark{}
	for rows.Next() {
		var item Bookmark
		if err := rows.Scan(&item.ID, &item.Title, &item.URL, &item.Folder, &item.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func insertBookmark(ctx context.Context, tx *sql.Tx, item Bookmark) (bool, error) {
	result, err := tx.ExecContext(ctx, `INSERT INTO bookmarks (id, title, url, folder, created_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT(url) DO NOTHING`,
		item.ID, item.Title, item.URL, item.Folder, item.CreatedAt)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count > 0, err
}

func (s *Store) AddBookmark(ctx context.Context, fields BookmarkFields) (Bookmark, bool, error) {
	var saved Bookmark
	added := false
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT `+bookmarkColumns+` FROM bookmarks WHERE url = ?`, fields.URL).
			Scan(&saved.ID, &saved.Title, &saved.URL, &saved.Folder, &saved.CreatedAt)
		if err == nil || !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM bookmarks`).Scan(&count); err != nil {
			return err
		}
		if count >= MaxBookmarks {
			return protocol.Reject("bookmarks_full", "最多保存 5000 个收藏")
		}
		saved = Bookmark{BookmarkFields: fields, ID: uuid.NewString(), CreatedAt: s.now()}
		added, err = insertBookmark(ctx, tx, saved)
		return err
	})
	return saved, added, err
}

func (s *Store) ImportBookmarks(ctx context.Context, bookmarks []BookmarkFields) (int, error) {
	added := 0
	err := s.transaction(ctx, func(tx *sql.Tx) error {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM bookmarks`).Scan(&count); err != nil {
			return err
		}
		at := s.now()
		for _, fields := range bookmarks {
			if count+added >= MaxBookmarks {
				break
			}
			saved, err := insertBookmark(ctx, tx, Bookmark{BookmarkFields: fields, ID: uuid.NewString(), CreatedAt: at})
			if err != nil {
				return err
			}
			if saved {
				added++
			}
		}
		return nil
	})
	return added, err
}

func (s *Store) DeleteBookmark(ctx context.Context, id string) (bool, error) {
	return changedRows(s.db.ExecContext(ctx, `DELETE FROM bookmarks WHERE id = ?`, id))
}

func changedRows(result sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	return rows > 0, err
}

type BrowserVisit struct {
	URL            string  `json:"url"`
	ConversationID *string `json:"conversationId"`
	Title          string  `json:"title"`
	VisitedAt      int64   `json:"visitedAt"`
	Visits         int     `json:"visits"`
}

func (s *Store) RecordBrowserVisit(ctx context.Context, address, owner, title string) error {
	at := s.now()
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO browser_history (url, opened_by, title, visited_at, visits) VALUES (?, ?, ?, ?, 1)
			ON CONFLICT (url, opened_by) DO UPDATE SET title = CASE WHEN excluded.title = '' THEN title ELSE excluded.title END,
			visited_at = excluded.visited_at, visits = visits + 1`, address, owner, title, at); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM browser_history WHERE visited_at < ?`, at-(90*24*time.Hour).Milliseconds()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM browser_history WHERE rowid IN (SELECT rowid FROM browser_history ORDER BY visited_at DESC, rowid DESC LIMIT -1 OFFSET 10000)`)
		return err
	})
}

func (s *Store) SetBrowserVisitTitle(ctx context.Context, address, owner, title string) (bool, error) {
	return changedRows(s.db.ExecContext(ctx, `UPDATE browser_history SET title = ? WHERE url = ? AND opened_by = ? AND title <> ?`, title, address, owner, title))
}

func (s *Store) BrowserHistory(ctx context.Context, query string, agents, frequent bool, limit int) ([]BrowserVisit, error) {
	filters := []string{}
	args := []any{}
	if !agents {
		filters = append(filters, `opened_by = ''`)
	}
	for _, word := range strings.Fields(strings.ToLower(query)) {
		filters = append(filters, `instr(lower(title || ' ' || url), ?) > 0`)
		args = append(args, word)
	}
	statement := `SELECT url, NULLIF(opened_by, ''), title, visited_at, visits FROM browser_history`
	if len(filters) != 0 {
		statement += ` WHERE ` + strings.Join(filters, ` AND `)
	}
	statement += ` ORDER BY `
	if frequent {
		statement += `visits DESC, `
	}
	statement += `visited_at DESC, rowid DESC LIMIT ?`
	rows, err := s.db.QueryContext(ctx, statement, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []BrowserVisit{}
	for rows.Next() {
		var item BrowserVisit
		if err := rows.Scan(&item.URL, &item.ConversationID, &item.Title, &item.VisitedAt, &item.Visits); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) DeleteBrowserVisit(ctx context.Context, address, owner string) (bool, error) {
	return changedRows(s.db.ExecContext(ctx, `DELETE FROM browser_history WHERE url = ? AND opened_by = ?`, address, owner))
}

func (s *Store) ClearBrowserHistory(ctx context.Context) (bool, error) {
	return changedRows(s.db.ExecContext(ctx, `DELETE FROM browser_history`))
}
