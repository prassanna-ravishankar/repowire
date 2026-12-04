package state

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// WorkRun uses the existing work model; timing metadata says which recorded
// timestamp orders it. An attempt does not create another history row.
type WorkRun struct {
	Work           *TrackedWork
	ScheduledDueAt *string
	TimestampBasis string
}

type WorkRunCursor struct{ At, WorkID string }

const historyTimeLayout = "2006-01-02T15:04:05.000000000Z"

// CalendarRunTime normalizes absolute timestamps before lexical keyset ordering.
// Missing or invalid schedule timestamps use creation time. Invalid creation
// time stays unknown (empty key, ordered last), rather than inventing a date.
func CalendarRunTime(w *TrackedWork) (key, basis string, scheduled *string) {
	schedule := mapAt(mapAt(w.Request, "execution"), "schedule")
	if raw, ok := schedule["due_at"].(string); ok {
		if at, ok := historyTimestamp(raw); ok {
			normal := at.Format(time.RFC3339Nano)
			return at.Format(historyTimeLayout), "scheduled", &normal
		}
	}
	if at, ok := historyTimestamp(w.CreatedAt); ok {
		return at.Format(historyTimeLayout), "created", nil
	}
	return "", "created", nil
}

func historyTimestamp(raw string) (time.Time, bool) {
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, false
	}
	at = at.UTC()
	// An otherwise valid offset can move UTC outside RFC3339's four-digit
	// year range. Such a key would not retain chronological lexical order.
	return at, at.Year() >= 0 && at.Year() <= 9999
}

// ListCalendarRuns seeks the identity/time index and reads at most limit+1 work
// records, not all runs or per-row detail requests. Template existence is the
// route's concern; retention naturally removes records from these results.
// Source identity, request and created_at are immutable through work APIs.
// Deriving the cursor again is therefore consistent with the stored history_at;
// any future API that changes those fields must update the key atomically.
func (s *Store) ListCalendarRuns(ctx context.Context, calendarID string, limit int, after *WorkRunCursor) ([]WorkRun, *WorkRunCursor, error) {
	if limit < 1 || limit > 100 {
		return nil, nil, fmt.Errorf("run history limit must be between 1 and 100")
	}
	where := "source_kind = 'calendar' AND source_id = ?"
	params := []any{calendarID}
	if after != nil {
		where += " AND (history_at, work_id) < (?, ?)"
		params = append(params, after.At, after.WorkID)
	}
	params = append(params, limit+1)
	rows, err := s.queryWork(ctx, "SELECT "+workColumns+" FROM tracked_work WHERE "+where+" ORDER BY history_at DESC, work_id DESC LIMIT ?", params)
	if err != nil {
		return nil, nil, err
	}
	var next *WorkRunCursor
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		at, _, _ := CalendarRunTime(last)
		next = &WorkRunCursor{At: at, WorkID: last.WorkID}
	}
	out := make([]WorkRun, 0, len(rows))
	for _, w := range rows {
		_, basis, scheduled := CalendarRunTime(w)
		out = append(out, WorkRun{Work: w, TimestampBasis: basis, ScheduledDueAt: scheduled})
	}
	return out, next, nil
}

// ensureWorkHistoryColumn is migration 25. The derived key is stored once using
// the same strict Go parser as new writes, avoiding SQLite date coercion and a
// full-store sort for every history page. Batches bound migration memory only;
// the whole migration remains atomic and must run before new code serves.
func ensureWorkHistoryColumn(tx *sql.Tx) error {
	var count int
	if err := tx.QueryRow("SELECT COUNT(*) FROM pragma_table_info('tracked_work') WHERE name='history_at'").Scan(&count); err != nil {
		return err
	}
	if count == 0 {
		if _, err := tx.Exec("ALTER TABLE tracked_work ADD COLUMN history_at TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
		after := ""
		for {
			rows, err := tx.Query("SELECT work_id, request_json, created_at FROM tracked_work WHERE source_kind='calendar' AND work_id > ? ORDER BY work_id LIMIT 500", after)
			if err != nil {
				return err
			}
			type update struct{ id, at string }
			batch := []update{}
			for rows.Next() {
				var id, request, created string
				if err := rows.Scan(&id, &request, &created); err != nil {
					rows.Close()
					return err
				}
				at, _, _ := CalendarRunTime(&TrackedWork{Request: loadJSONObject(sql.NullString{String: request, Valid: true}), CreatedAt: created})
				batch = append(batch, update{id, at})
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return err
			}
			if len(batch) == 0 {
				break
			}
			for _, u := range batch {
				if _, err := tx.Exec("UPDATE tracked_work SET history_at=? WHERE work_id=?", u.at, u.id); err != nil {
					return err
				}
			}
			after = batch[len(batch)-1].id
		}
	}
	_, err := tx.Exec("CREATE INDEX IF NOT EXISTS idx_tracked_work_calendar_history ON tracked_work(source_kind,source_id,history_at DESC,work_id DESC)")
	return err
}
