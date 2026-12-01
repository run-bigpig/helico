package store

import (
	"context"
	"database/sql"
	"errors"
)

type BrowserSite struct {
	Host      string `json:"host"`
	AllowedAt int64  `json:"allowedAt"`
}

func (s *Store) BrowserSites(ctx context.Context) ([]BrowserSite, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT host, allowed_at FROM browser_sites ORDER BY allowed_at DESC, host`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sites := []BrowserSite{}
	for rows.Next() {
		var site BrowserSite
		if err := rows.Scan(&site.Host, &site.AllowedAt); err != nil {
			return nil, err
		}
		sites = append(sites, site)
	}
	return sites, rows.Err()
}

func (s *Store) BrowserSiteAllowed(ctx context.Context, host string) (bool, error) {
	var found int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM browser_sites WHERE host = ?`, host).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s *Store) AllowBrowserSite(ctx context.Context, host string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO browser_sites (host, allowed_at) VALUES (?, ?) ON CONFLICT (host) DO NOTHING`, host, s.now())
	return err
}

func (s *Store) ForgetBrowserSite(ctx context.Context, host string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM browser_sites WHERE host = ?`, host)
	return err
}
