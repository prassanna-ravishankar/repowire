package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func historyWork(t *testing.T, s *Store, kind, source, due string) *TrackedWork {
	t.Helper()
	w, err := s.CreateWork(context.Background(), WorkCreate{Title: "same title", SourceKind: &kind, SourceID: &source,
		Request: map[string]any{"execution": map[string]any{"schedule": map[string]any{"due_at": due}}}})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestCalendarRunTimeStrictAndAbsolute(t *testing.T) {
	for _, tc := range []struct{ due, created, want, basis string }{
		{"2026-12-04T10:00:00.000000001+02:00", "bad", "2026-12-04T08:00:00.000000001Z", "scheduled"},
		{"2026-02-31T10:00:00Z", "2026-12-04T08:00:00Z", "2026-12-04T08:00:00.000000000Z", "created"},
		{"", "bad", "", "created"},
		{"9999-12-31T23:00:00-02:00", "2026-12-04T08:00:00Z", "2026-12-04T08:00:00.000000000Z", "created"},
		{"0000-01-01T00:00:00+01:00", "9999-12-31T23:00:00-02:00", "", "created"},
	} {
		w := &TrackedWork{CreatedAt: tc.created, Request: map[string]any{"execution": map[string]any{"schedule": map[string]any{"due_at": tc.due}}}}
		at, basis, due := CalendarRunTime(w)
		if at != tc.want || basis != tc.basis || (due == nil) != (basis == "created") {
			t.Fatalf("%+v -> %q %q %v", tc, at, basis, due)
		}
	}
}

func TestCalendarHistoryWalkIdentityAndStableTime(t *testing.T) {
	s := newWorkStore(t)
	ctx := context.Background()
	var expected []string
	for i := 0; i < 7; i++ {
		w := historyWork(t, s, "calendar", "cal-a", "2026-12-04T08:00:00Z")
		expected = append(expected, w.WorkID)
	}
	// Equal absolute times with other offsets must share the tie ordering.
	w := historyWork(t, s, "calendar", "cal-a", "2026-12-04T09:00:00+01:00")
	expected = append(expected, w.WorkID)
	historyWork(t, s, "calendar", "cal-b", "2027-12-04T08:00:00Z")
	historyWork(t, s, "ask", "cal-a", "2027-12-04T08:00:00Z")
	// State/retry provenance updates do not move history order.
	if _, err := s.db.Exec("UPDATE tracked_work SET state='failed', updated_at='2099-01-01T00:00:00Z', provenance_json=? WHERE work_id=?", `{"runner":{"attempts":[{},{}]}}`, expected[0]); err != nil {
		t.Fatal(err)
	}
	var got []string
	var cursor *WorkRunCursor
	for {
		page, next, err := s.ListCalendarRuns(ctx, "cal-a", 3, cursor)
		if err != nil {
			t.Fatal(err)
		}
		for _, run := range page {
			if run.TimestampBasis != "scheduled" || run.ScheduledDueAt == nil {
				t.Fatal(run)
			}
			got = append(got, run.Work.WorkID)
		}
		if next == nil {
			break
		}
		cursor = next
	}
	for i := 1; i < len(got); i++ {
		if got[i] >= got[i-1] {
			t.Fatalf("not descending tie order: %v", got)
		}
	}
	if len(got) != len(expected) {
		t.Fatalf("got %v expected %v", got, expected)
	}
	seen := map[string]bool{}
	for _, id := range got {
		if seen[id] {
			t.Fatal("duplicate", id)
		}
		seen[id] = true
	}
	for _, id := range expected {
		if !seen[id] {
			t.Fatal("missing", id)
		}
	}
	if _, _, err := s.ListCalendarRuns(ctx, "cal-a", 101, nil); err == nil {
		t.Fatal("unbounded limit accepted")
	}
}

func TestCalendarHistoryMigration24AndIndexedSeek(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(workDDL); err != nil {
		t.Fatal(err)
	}
	for i, due := range []string{"2026-12-04T08:00:00Z", "2026-12-04T10:00:00+02:00", "not-time", ""} {
		raw, _ := json.Marshal(map[string]any{"execution": map[string]any{"schedule": map[string]any{"due_at": due}}})
		if _, err = db.Exec("INSERT INTO tracked_work(work_id,state,source_kind,source_id,request_json,created_at,updated_at) VALUES (?,'completed','calendar','cal-a',?,'2025-01-01T00:00:00Z','2025-01-01T00:00:00Z')", fmt.Sprintf("legacy-%d", i), string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = db.Exec("PRAGMA user_version=24"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var version int
	if err = s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != SchemaVersion {
		t.Fatalf("version %d: %v", version, err)
	}
	page, _, err := s.ListCalendarRuns(context.Background(), "cal-a", 4, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 4 || page[0].Work.WorkID != "legacy-1" || page[1].Work.WorkID != "legacy-0" || page[2].TimestampBasis != "created" {
		t.Fatalf("migration order: %+v", page)
	}
	// Populate another source in one transaction; the query still seeks an index
	// range for this calendar rather than scanning/sorting the large store.
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2000; i++ {
		if _, err = tx.Exec("INSERT INTO tracked_work(work_id,state,source_kind,source_id,created_at,updated_at) VALUES (?,'completed','calendar','cal-other','2025-01-01T00:00:00Z','2025-01-01T00:00:00Z')", fmt.Sprintf("other-%04d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, after := range []bool{false, true} {
		query := "EXPLAIN QUERY PLAN SELECT " + workColumns + " FROM tracked_work WHERE source_kind='calendar' AND source_id=?"
		args := []any{"cal-a"}
		if after {
			query += " AND (history_at,work_id)<(?,?)"
			args = append(args, "2026-12-04T08:00:00.000000000Z", "legacy-1")
		}
		query += " ORDER BY history_at DESC,work_id DESC LIMIT ?"
		args = append(args, 3)
		rows, err := s.db.Query(query, args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan strings.Builder
		for rows.Next() {
			var a, b, c int
			var detail string
			if err = rows.Scan(&a, &b, &c, &detail); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			plan.WriteString(detail)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(plan.String(), "SEARCH tracked_work USING INDEX idx_tracked_work_calendar_history") || strings.Contains(plan.String(), "TEMP B-TREE") {
			t.Fatalf("after=%v: %s", after, plan.String())
		}
	}
	// Ordinary migration policy makes exactly one pre-migration snapshot.
	copies, err := filepath.Glob(path + fmt.Sprintf(".pre-migration-v24-to-v%d-*", SchemaVersion))
	if err != nil || len(copies) != 1 {
		t.Fatalf("copies=%v error=%v", copies, err)
	}
	original, err := sql.Open("sqlite", "file:"+copies[0]+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	var prior int
	err = original.QueryRow("PRAGMA user_version").Scan(&prior)
	original.Close()
	if err != nil || prior != 24 {
		t.Fatalf("premigration version=%d error=%v", prior, err)
	}
	var key string
	if err = s.db.QueryRow("SELECT history_at FROM tracked_work WHERE work_id='legacy-0'").Scan(&key); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	var afterKey string
	if err = again.db.QueryRow("SELECT history_at FROM tracked_work WHERE work_id='legacy-0'").Scan(&afterKey); err != nil || key != afterKey {
		t.Fatalf("key changed on restart %q→%q %v", key, afterKey, err)
	}
	copiesAfter, _ := filepath.Glob(path + fmt.Sprintf(".pre-migration-v24-to-v%d-*", SchemaVersion))
	if len(copiesAfter) != len(copies) {
		t.Fatalf("restart copied/migrated again: %v", copiesAfter)
	}

}

func TestCalendarHistoryRetentionDoesNotInventMissingRuns(t *testing.T) {
	s := newWorkStore(t)
	w := historyWork(t, s, "calendar", "cal-a", "2020-01-01T00:00:00Z")
	if _, err := s.db.Exec("UPDATE tracked_work SET state='completed',completed_at='2020-01-01T00:00:00Z' WHERE work_id=?", w.WorkID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Sweep(context.Background(), RetentionPolicy{Records: 24 * time.Hour}, time.Now()); err != nil {
		t.Fatal(err)
	}
	page, next, err := s.ListCalendarRuns(context.Background(), "cal-a", 12, nil)
	if err != nil || len(page) != 0 || next != nil {
		t.Fatalf("retained history %+v %v %v", page, next, err)
	}
}

func TestCalendarHistoryUnknownTimeCursorWalk(t *testing.T) {
	s := newWorkStore(t)
	for i, raw := range []string{"2026-12-04T08:00:00Z", "invalid", "", "9999-12-31T23:00:00-02:00"} {
		kind, source := "calendar", "cal-unknown"
		w := prepareWork(WorkCreate{SourceKind: &kind, SourceID: &source})
		w.WorkID = fmt.Sprintf("unknown-%d", i)
		w.CreatedAt = raw
		if err := insertWork(context.Background(), s.db, w); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	var cursor *WorkRunCursor
	unknownCursor := false
	for {
		page, next, err := s.ListCalendarRuns(context.Background(), "cal-unknown", 1, cursor)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) != 1 {
			t.Fatalf("page %+v", page)
		}
		got = append(got, page[0].Work.WorkID)
		if page[0].TimestampBasis != "created" || page[0].ScheduledDueAt != nil {
			t.Fatal(page[0])
		}
		if next == nil {
			break
		}
		if next.At == "" {
			unknownCursor = true
		}
		cursor = next
	}
	want := "unknown-0,unknown-3,unknown-2,unknown-1"
	if strings.Join(got, ",") != want || !unknownCursor {
		t.Fatalf("got=%v unknown cursor=%v", got, unknownCursor)
	}
}
