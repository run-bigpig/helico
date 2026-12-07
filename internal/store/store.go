package store

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"net/url"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Store struct {
	db  *sql.DB
	now func() int64
}

func Open(ctx context.Context, path string) (*Store, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	location := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	if filepath.VolumeName(path) != "" {
		location.Path = "/" + location.Path
	}
	location.RawQuery = "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_txlock=immediate"
	db, err := sql.Open("sqlite", location.String())
	if err != nil {
		return nil, err
	}
	store := &Store{db: db, now: func() int64 { return time.Now().UnixMilli() }}
	if _, err := db.ExecContext(ctx, "PRAGMA journal_mode = WAL"); err != nil {
		db.Close()
		return nil, fmt.Errorf("set SQLite WAL mode: %w", err)
	}
	if err := store.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return store, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context) error {
	files, err := migrations.ReadDir("migrations")
	if err != nil {
		return err
	}
	return s.transaction(ctx, func(tx *sql.Tx) error {
		var version int
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		if version > len(files) {
			return fmt.Errorf("database schema version %d exceeds supported version %d", version, len(files))
		}
		for next := version + 1; next <= len(files); next++ {
			body, err := migrations.ReadFile(fmt.Sprintf("migrations/%03d.sql", next))
			if err != nil {
				return err
			}
			if next == 51 {
				// helico development builds used version 50 for two different migrations.
				var sessionImports, autoRun bool
				if err := tx.QueryRowContext(ctx, `SELECT
					EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'session_imports'),
					EXISTS(SELECT 1 FROM pragma_table_info('tasks') WHERE name = 'auto_run')`).Scan(&sessionImports, &autoRun); err != nil {
					return err
				}
				if sessionImports {
					body = nil
					if !autoRun {
						body, err = migrations.ReadFile("migrations/050.sql")
						if err != nil {
							return err
						}
					}
				}
			}
			if len(body) > 0 {
				if _, err := tx.ExecContext(ctx, string(body)); err != nil {
					return fmt.Errorf("SQLite migration %d: %w", next, err)
				}
			}
		}
		if version != len(files) {
			if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", len(files))); err != nil {
				return err
			}
		}
		// Earlier helico releases can open the database and read the
		// conversation messages using the original helico schema version.
		_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS helico_imported_chat (
			stage_id TEXT PRIMARY KEY REFERENCES conversation_stages(id) ON DELETE CASCADE,
			items TEXT NOT NULL
		)`)
		if err != nil {
			return err
		}
		// This additive table also lets earlier hosts open the same database on rollback.
		_, err = tx.ExecContext(ctx, pluginToolTable)
		return err
	})
}

func (s *Store) transaction(ctx context.Context, run func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := run(tx); err != nil {
		return err
	}
	return tx.Commit()
}
