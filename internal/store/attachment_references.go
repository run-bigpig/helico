package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

func (s *Store) AttachmentConversationIDs(ctx context.Context) (map[string]struct{}, error) {
	ids, err := attachmentQueryStrings(ctx, s.db, `SELECT id FROM conversations`)
	if err != nil {
		return nil, err
	}
	live := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		live[id] = struct{}{}
	}
	return live, nil
}

// VisitAttachmentTexts reads active SQLite rows, including legacy and extension tables.
// Raw database pages can still contain records that have already been deleted.
func (s *Store) VisitAttachmentTexts(ctx context.Context, visit func(string)) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	tables, err := attachmentQueryStrings(ctx, tx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		return err
	}
	for _, table := range tables {
		columns, err := attachmentQueryStrings(ctx, tx, `SELECT name FROM pragma_table_info(?)`, table)
		if err != nil {
			return err
		}
		for _, column := range columns {
			value := "CAST(" + attachmentSQLName(column) + " AS TEXT)"
			query := fmt.Sprintf(`SELECT %[1]s FROM %[2]s WHERE instr(%[1]s, '.png') > 0 OR instr(%[1]s, '.jpg') > 0 OR instr(%[1]s, '.gif') > 0 OR instr(%[1]s, '.webp') > 0`, value, attachmentSQLName(table))
			if err := visitAttachmentQuery(ctx, tx, query, visit); err != nil {
				return err
			}
		}
	}
	return nil
}

func attachmentQueryStrings(ctx context.Context, database queryer, query string, args ...any) ([]string, error) {
	var values []string
	err := visitAttachmentQuery(ctx, database, query, func(value string) { values = append(values, value) }, args...)
	return values, err
}

func visitAttachmentQuery(ctx context.Context, database queryer, query string, visit func(string), args ...any) error {
	rows, err := database.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return err
		}
		visit(value)
	}
	return rows.Err()
}

func attachmentSQLName(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}
