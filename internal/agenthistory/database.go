package agenthistory

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

// OpenDatabase opens an Agent's SQLite history in read-only mode.
func OpenDatabase(file string) (*sql.DB, error) {
	path, err := filepath.Abs(file)
	if err != nil {
		return nil, err
	}
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=busy_timeout(2000)"}
	return sql.Open("sqlite", uri.String())
}

// Rows reads query results as objects keyed by column name.
func Rows(ctx context.Context, tx *sql.Tx, query string, parameters ...any) ([]Object, error) {
	rows, err := tx.QueryContext(ctx, query, parameters...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var result []Object
	values, destinations := make([]any, len(columns)), make([]any, len(columns))
	for i := range values {
		destinations[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(destinations...); err != nil {
			return nil, err
		}
		record := make(Object, len(columns))
		for i, column := range columns {
			value := values[i]
			if raw, ok := value.([]byte); ok {
				value = string(raw)
			}
			raw, err := json.Marshal(value)
			if err != nil {
				return nil, err
			}
			record[column] = raw
		}
		result = append(result, record)
	}
	return result, rows.Err()
}

// Modified returns the newest modification time of the database and its WAL in milliseconds.
func Modified(file string, info os.FileInfo) int64 {
	modified := info.ModTime().UnixMilli()
	if wal, err := os.Stat(file + "-wal"); err == nil {
		modified = max(modified, wal.ModTime().UnixMilli())
	}
	return modified
}
