package store

import (
	"context"
	"database/sql"
)

func (s *Store) GitFavorites(ctx context.Context, repository string) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT ref, favorite FROM git_favorites WHERE repository = ?", repository)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	favorites := map[string]bool{"refs/heads/main": true, "refs/heads/master": true}
	for rows.Next() {
		var ref string
		var favorite bool
		if err := rows.Scan(&ref, &favorite); err != nil {
			return nil, err
		}
		favorites[ref] = favorite
	}
	return favorites, rows.Err()
}

func (s *Store) SetGitFavorite(ctx context.Context, repository, ref string, favorite bool) error {
	_, err := s.db.ExecContext(ctx, upsertGitFavorite, repository, ref, favorite)
	return err
}

const upsertGitFavorite = `INSERT INTO git_favorites(repository, ref, favorite) VALUES (?, ?, ?)
	ON CONFLICT(repository, ref) DO UPDATE SET favorite = excluded.favorite`

func (s *Store) RenameGitFavorite(ctx context.Context, repository, from, to string) error {
	if from == to {
		return nil
	}
	return s.transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO git_favorites(repository, ref, favorite)
			VALUES (?, ?, COALESCE((SELECT favorite FROM git_favorites WHERE repository = ? AND ref = ?), ?))
			ON CONFLICT(repository, ref) DO UPDATE SET favorite = excluded.favorite`,
			repository, to, repository, from, from == "refs/heads/main" || from == "refs/heads/master"); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, upsertGitFavorite, repository, from, false)
		return err
	})
}
