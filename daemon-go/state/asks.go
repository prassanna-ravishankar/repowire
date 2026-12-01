package state

import (
	"context"
	"fmt"
	"time"
)

// AskRow is one open ask as the tracker persists it (#718): its correlation
// id and its record, which only the tracker reads.
type AskRow struct {
	CorrelationID string
	Record        string
}

// OpenAskRows returns every persisted open ask, oldest written first.
func (s *Store) OpenAskRows(ctx context.Context) ([]AskRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT correlation_id, record FROM asks ORDER BY updated_at, correlation_id`)
	if err != nil {
		return nil, fmt.Errorf("open ask rows: %w", err)
	}
	defer rows.Close()
	var out []AskRow
	for rows.Next() {
		var row AskRow
		if err := rows.Scan(&row.CorrelationID, &row.Record); err != nil {
			return nil, fmt.Errorf("scan ask row: %w", err)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// WriteAskRows upserts rows and deletes the asks named in gone, in one
// transaction. With replace, every other row is deleted too, so the table then
// holds exactly rows.
func (s *Store) WriteAskRows(ctx context.Context, rows []AskRow, gone []string, replace bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin ask rows: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if replace {
		if _, err := tx.ExecContext(ctx, `DELETE FROM asks`); err != nil {
			return fmt.Errorf("clear ask rows: %w", err)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, row := range rows {
		if _, err := tx.ExecContext(ctx, `INSERT INTO asks(correlation_id, record, updated_at) VALUES (?, ?, ?)
			ON CONFLICT(correlation_id) DO UPDATE SET record = excluded.record, updated_at = excluded.updated_at`,
			row.CorrelationID, row.Record, now); err != nil {
			return fmt.Errorf("write ask %s: %w", row.CorrelationID, err)
		}
	}
	for _, cid := range gone {
		if _, err := tx.ExecContext(ctx, `DELETE FROM asks WHERE correlation_id = ?`, cid); err != nil {
			return fmt.Errorf("delete ask %s: %w", cid, err)
		}
	}
	return tx.Commit()
}

var askRetention = tableRetention{tables: []string{"asks"}, exempt: "live open asks; the tracker deletes a row when its ask closes, and its TTL closes every ask"}
