package state

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// workDDL is the tracked_work table + indexes, copied verbatim from schema-v12 in
// repowire/daemon/state/database.py. It stamps user_version=12 so NewStore opens.
const workDDL = `
CREATE TABLE IF NOT EXISTS tracked_work (
    work_id TEXT PRIMARY KEY,
    title TEXT NOT NULL DEFAULT '',
    kind TEXT NOT NULL DEFAULT 'general',
    state TEXT NOT NULL,
    state_reason TEXT,
    phase TEXT,
    progress_json TEXT NOT NULL DEFAULT '{}',
    progress_events_json TEXT NOT NULL DEFAULT '[]',
    owner_peer_id TEXT,
    assigned_peer_id TEXT,
    repowire_session_id TEXT,
    correlation_id TEXT,
    circle TEXT,
    created_by_peer_id TEXT,
    source_kind TEXT,
    source_id TEXT,
    scope TEXT,
    visibility TEXT NOT NULL DEFAULT 'circle',
    request_json TEXT NOT NULL DEFAULT '{}',
    deadline_at TEXT,
    expires_at TEXT,
    result_summary TEXT,
    result_data_json TEXT NOT NULL DEFAULT '{}',
    error_json TEXT NOT NULL DEFAULT '{}',
    artifacts_json TEXT NOT NULL DEFAULT '[]',
    provenance_json TEXT NOT NULL DEFAULT '{}',
    cancel_requested INTEGER NOT NULL DEFAULT 0,
    cancel_requested_at TEXT,
    cancel_requested_by_peer_id TEXT,
    cancellation_reason TEXT,
    completed_at TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tracked_work_state ON tracked_work(state);
CREATE INDEX IF NOT EXISTS idx_tracked_work_owner_updated ON tracked_work(owner_peer_id, updated_at);
CREATE INDEX IF NOT EXISTS idx_tracked_work_session_updated ON tracked_work(repowire_session_id, updated_at);
CREATE INDEX IF NOT EXISTS idx_tracked_work_circle_updated ON tracked_work(circle, updated_at);
PRAGMA user_version=12;
`

func newWorkStore(t *testing.T) *Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	seed, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatalf("open seed db: %v", err)
	}
	if _, err := seed.Exec(workDDL); err != nil {
		t.Fatalf("apply work DDL: %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("close seed db: %v", err)
	}
	s, err := NewStore(dbPath)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestCreateGetWork(t *testing.T) {
	s := newWorkStore(t)
	ctx := context.Background()

	w, err := s.CreateWork(ctx, WorkCreate{
		Title:       "investigate flake",
		OwnerPeerID: strp("peer-A"),
		Circle:      strp("default"),
		Request:     map[string]any{"prompt": "look into it"},
	})
	if err != nil {
		t.Fatalf("CreateWork: %v", err)
	}
	if w.State != "queued" {
		t.Fatalf("new work state = %q, want queued", w.State)
	}
	if w.Kind != "general" || w.Visibility != "circle" {
		t.Fatalf("defaults not applied: kind=%q visibility=%q", w.Kind, w.Visibility)
	}

	got, err := s.GetWork(ctx, w.WorkID)
	if err != nil {
		t.Fatalf("GetWork: %v", err)
	}
	if got == nil {
		t.Fatal("GetWork returned nil for an existing row")
	}
	if got.Title != "investigate flake" || *got.OwnerPeerID != "peer-A" {
		t.Fatalf("round-trip mismatch: title=%q owner=%v", got.Title, got.OwnerPeerID)
	}
	if got.Request["prompt"] != "look into it" {
		t.Fatalf("request_json round-trip mismatch: %#v", got.Request)
	}

	missing, err := s.GetWork(ctx, "work-nope")
	if err != nil {
		t.Fatalf("GetWork(missing): %v", err)
	}
	if missing != nil {
		t.Fatal("GetWork(missing) should be nil")
	}
}

func TestListWorkFilters(t *testing.T) {
	s := newWorkStore(t)
	ctx := context.Background()

	for _, c := range []WorkCreate{
		{OwnerPeerID: strp("peer-A"), Circle: strp("c1"), RepowireSessionID: strp("sess-1")},
		{OwnerPeerID: strp("peer-B"), Circle: strp("c1"), RepowireSessionID: strp("sess-2")},
		{OwnerPeerID: strp("peer-A"), Circle: strp("c2"), RepowireSessionID: strp("sess-1")},
	} {
		if _, err := s.CreateWork(ctx, c); err != nil {
			t.Fatalf("CreateWork: %v", err)
		}
	}

	byOwner, err := s.ListWork(ctx, WorkFilter{OwnerPeerID: strp("peer-A")})
	if err != nil {
		t.Fatalf("ListWork owner: %v", err)
	}
	if len(byOwner) != 2 {
		t.Fatalf("owner filter = %d rows, want 2", len(byOwner))
	}

	byCircle, err := s.ListWork(ctx, WorkFilter{Circle: strp("c1")})
	if err != nil {
		t.Fatalf("ListWork circle: %v", err)
	}
	if len(byCircle) != 2 {
		t.Fatalf("circle filter = %d rows, want 2", len(byCircle))
	}

	bySession, err := s.ListWork(ctx, WorkFilter{RepowireSessionID: strp("sess-1")})
	if err != nil {
		t.Fatalf("ListWork session: %v", err)
	}
	if len(bySession) != 2 {
		t.Fatalf("session filter = %d rows, want 2", len(bySession))
	}

	all, err := s.ListWork(ctx, WorkFilter{})
	if err != nil {
		t.Fatalf("ListWork all: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("unfiltered = %d rows, want 3", len(all))
	}

	if _, err := s.ListWork(ctx, WorkFilter{State: strp("bogus")}); err == nil {
		t.Fatal("ListWork with invalid state should error")
	}
}

func TestUpdateWorkStateTransitions(t *testing.T) {
	s := newWorkStore(t)
	ctx := context.Background()

	w, err := s.CreateWork(ctx, WorkCreate{Title: "job"})
	if err != nil {
		t.Fatalf("CreateWork: %v", err)
	}

	running, err := s.UpdateWorkState(ctx, w.WorkID, WorkUpdate{
		State:        "running",
		Phase:        strp("executing"),
		ProgressNote: strp("started"),
	})
	if err != nil {
		t.Fatalf("UpdateWorkState running: %v", err)
	}
	if running.State != "running" || *running.Phase != "executing" {
		t.Fatalf("running transition mismatch: state=%q phase=%v", running.State, running.Phase)
	}
	if len(running.ProgressEvents) != 1 {
		t.Fatalf("progress_note should append one event, got %d", len(running.ProgressEvents))
	}
	if running.CompletedAt != nil {
		t.Fatal("non-terminal state must not set completed_at")
	}

	done, err := s.UpdateWorkState(ctx, w.WorkID, WorkUpdate{
		State:         "completed",
		ResultSummary: strp("all green"),
		ResultData:    map[string]any{"passed": true},
	})
	if err != nil {
		t.Fatalf("UpdateWorkState completed: %v", err)
	}
	if !done.Terminal() || done.CompletedAt == nil {
		t.Fatalf("completed should be terminal with completed_at set: %#v", done)
	}
	if *done.ResultSummary != "all green" {
		t.Fatalf("result_summary mismatch: %v", done.ResultSummary)
	}

	if _, err := s.UpdateWorkState(ctx, w.WorkID, WorkUpdate{State: "running"}); err == nil {
		t.Fatal("changing a terminal work's state should error")
	}

	none, err := s.UpdateWorkState(ctx, "work-missing", WorkUpdate{State: "running"})
	if err != nil {
		t.Fatalf("UpdateWorkState(missing): %v", err)
	}
	if none != nil {
		t.Fatal("UpdateWorkState(missing) should be nil")
	}
}

func TestCancelWork(t *testing.T) {
	s := newWorkStore(t)
	ctx := context.Background()

	// queued -> cancelled directly
	queued, err := s.CreateWork(ctx, WorkCreate{Title: "q"})
	if err != nil {
		t.Fatalf("CreateWork: %v", err)
	}
	cancelled, err := s.CancelWork(ctx, queued.WorkID, strp("peer-X"), "")
	if err != nil {
		t.Fatalf("CancelWork queued: %v", err)
	}
	if cancelled.State != "cancelled" || !cancelled.CancelRequested || cancelled.CompletedAt == nil {
		t.Fatalf("queued cancel should be terminal cancelled: %#v", cancelled)
	}
	if *cancelled.CancellationReason != "cancel_requested" {
		t.Fatalf("default reason mismatch: %v", cancelled.CancellationReason)
	}

	// in-flight -> flagged but not state-changed
	running, err := s.CreateWork(ctx, WorkCreate{Title: "r"})
	if err != nil {
		t.Fatalf("CreateWork: %v", err)
	}
	if _, err := s.UpdateWorkState(ctx, running.WorkID, WorkUpdate{State: "running"}); err != nil {
		t.Fatalf("to running: %v", err)
	}
	flagged, err := s.CancelWork(ctx, running.WorkID, nil, "user_abort")
	if err != nil {
		t.Fatalf("CancelWork running: %v", err)
	}
	if flagged.State != "running" || !flagged.CancelRequested {
		t.Fatalf("in-flight cancel should flag without changing state: %#v", flagged)
	}
	if *flagged.CancellationReason != "user_abort" {
		t.Fatalf("reason mismatch: %v", flagged.CancellationReason)
	}
}

func TestAcquireForDispatchAndRetry(t *testing.T) {
	s := newWorkStore(t)
	ctx := context.Background()

	w, err := s.CreateWork(ctx, WorkCreate{Title: "dispatchable"})
	if err != nil {
		t.Fatalf("CreateWork: %v", err)
	}

	acquired, err := s.AcquireForDispatch(ctx, w.WorkID, AcquireOptions{
		RunnerOwnerID: "runner-1",
		LeaseUntil:    "2099-01-01T00:00:00+00:00",
	})
	if err != nil {
		t.Fatalf("AcquireForDispatch: %v", err)
	}
	if acquired == nil || acquired.State != "dispatching" {
		t.Fatalf("acquire should move queued->dispatching: %#v", acquired)
	}
	if runnerCurrentAttempt(acquired) == "" {
		t.Fatal("acquire should record a current attempt id")
	}

	// queued is consumed; a second non-retry acquire on dispatching is rejected.
	again, err := s.AcquireForDispatch(ctx, w.WorkID, AcquireOptions{RunnerOwnerID: "runner-1", LeaseUntil: "2099-01-01T00:00:00+00:00"})
	if err != nil {
		t.Fatalf("AcquireForDispatch second: %v", err)
	}
	if again != nil {
		t.Fatal("dispatching work should not be acquirable without retry")
	}

	// Drive it to failed (a runner-managed terminal transition needs the
	// current attempt id), then retry should re-acquire.
	attemptID := runnerCurrentAttempt(acquired)
	if _, err := s.UpdateWorkState(ctx, w.WorkID, WorkUpdate{State: "failed", AttemptID: &attemptID}); err != nil {
		t.Fatalf("to failed: %v", err)
	}
	retried, err := s.AcquireForDispatch(ctx, w.WorkID, AcquireOptions{
		RunnerOwnerID: "runner-2",
		LeaseUntil:    "2099-01-01T00:00:00+00:00",
		Retry:         true,
	})
	if err != nil {
		t.Fatalf("AcquireForDispatch retry: %v", err)
	}
	if retried == nil || retried.State != "dispatching" {
		t.Fatalf("retry should re-acquire failed work: %#v", retried)
	}

	// cancel-requested work is never acquired.
	cw, err := s.CreateWork(ctx, WorkCreate{Title: "cancel-me"})
	if err != nil {
		t.Fatalf("CreateWork: %v", err)
	}
	if _, err := s.UpdateWorkState(ctx, cw.WorkID, WorkUpdate{State: "running"}); err != nil {
		t.Fatalf("to running: %v", err)
	}
	if _, err := s.CancelWork(ctx, cw.WorkID, nil, ""); err != nil {
		t.Fatalf("CancelWork: %v", err)
	}
	noAcq, err := s.AcquireForDispatch(ctx, cw.WorkID, AcquireOptions{RunnerOwnerID: "r", LeaseUntil: "2099-01-01T00:00:00+00:00", Retry: true})
	if err != nil {
		t.Fatalf("AcquireForDispatch cancelled: %v", err)
	}
	if noAcq != nil {
		t.Fatal("cancel-requested work must not be acquired")
	}
}

// interruptedWork acquires work, assigns its attempt, and recovers it as
// runner_interrupted, as a daemon restart mid-dispatch leaves it.
func interruptedWork(t *testing.T, s *Store, attemptID string) *TrackedWork {
	t.Helper()
	ctx := context.Background()
	work, err := s.CreateWork(ctx, WorkCreate{Title: "interrupted"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcquireForDispatch(ctx, work.WorkID, AcquireOptions{RunnerOwnerID: "test", AttemptID: attemptID, IgnoreDueAt: true}); err != nil {
		t.Fatal(err)
	}
	assigned := "repow-test-worker"
	if _, err := s.UpdateAttempt(ctx, work.WorkID, attemptID, AttemptUpdate{Phase: ptrStr("delivery"), AssignedPeerID: &assigned}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecoverStaleDispatching(ctx, time.Now().Add(24*time.Hour).UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetWork(ctx, work.WorkID)
	if !InterruptedByRunner(got) {
		t.Fatalf("not recovered as runner_interrupted: %#v", got)
	}
	return got
}

func TestResumeInterruptedAttempt(t *testing.T) {
	s := newWorkStore(t)
	ctx := context.Background()
	work := interruptedWork(t, s, "attempt-aaaaaaaaaaaa")

	if got, err := s.ResumeInterruptedAttempt(ctx, work.WorkID, "attempt-bbbbbbbbbbbb"); err != nil || got != nil {
		t.Fatalf("another attempt resumed it: %#v %v", got, err)
	}
	got, err := s.ResumeInterruptedAttempt(ctx, work.WorkID, "attempt-aaaaaaaaaaaa")
	if err != nil || got == nil {
		t.Fatalf("resume: %#v %v", got, err)
	}
	if got.State != "running" || *got.Phase != "turn_started" || got.CompletedAt != nil || len(got.Error) != 0 {
		t.Fatalf("resumed work: %#v", got)
	}
	attempt := runnerProvenance(got)["runner"].(map[string]any)["attempts"].([]any)[0].(map[string]any)
	if attempt["status"] != "running" || attempt["error"] != nil || attempt["completed_at"] != nil {
		t.Fatalf("resumed attempt: %#v", attempt)
	}
	if again, err := s.ResumeInterruptedAttempt(ctx, work.WorkID, "attempt-aaaaaaaaaaaa"); err != nil || again != nil {
		t.Fatalf("resumed twice: %#v %v", again, err)
	}
}

func TestResumeInterruptedAttemptHonorsACancel(t *testing.T) {
	s := newWorkStore(t)
	ctx := context.Background()
	work := interruptedWork(t, s, "attempt-cccccccccccc")
	if _, err := s.CancelWork(ctx, work.WorkID, nil, ""); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ResumeInterruptedAttempt(ctx, work.WorkID, "attempt-cccccccccccc"); err != nil || got != nil {
		t.Fatalf("a cancelled job resumed: %#v %v", got, err)
	}
	if got, _ := s.GetWork(ctx, work.WorkID); got.State != "unavailable" {
		t.Fatalf("cancelled job changed: %#v", got)
	}
}

// ListWorkPage covers every matching row exactly once, newest first, with
// ties on updated_at broken by work_id, and reports the last page.
func TestListWorkPageWalksEveryRowOnce(t *testing.T) {
	s := newWorkStore(t)
	ctx := context.Background()
	stamps := []string{"2026-11-30T01:00:00.000000+00:00", "2026-11-30T02:00:00.000000+00:00", "2026-11-30T02:00:00.000000+00:00", "2026-11-30T02:00:00.000000+00:00", "2026-11-30T03:00:00.000000+00:00", "2026-11-30T04:00:00.000000+00:00", "2026-11-30T04:00:00.000000+00:00"}
	var want []string
	for i, ts := range stamps {
		w, err := s.CreateWork(ctx, WorkCreate{Title: fmt.Sprintf("w%d", i), Kind: "general", Visibility: "circle"})
		if err != nil {
			t.Fatal(err)
		}
		st := "completed"
		if i%2 == 0 {
			st = "failed"
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE tracked_work SET updated_at = ?, state = ? WHERE work_id = ?`, ts, st, w.WorkID); err != nil {
			t.Fatal(err)
		}
	}
	all, err := s.ListWork(ctx, WorkFilter{})
	if err != nil {
		t.Fatal(err)
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].UpdatedAt != all[j].UpdatedAt {
			return all[i].UpdatedAt > all[j].UpdatedAt
		}
		return all[i].WorkID > all[j].WorkID
	})
	for _, w := range all {
		want = append(want, w.WorkID)
	}

	for _, limit := range []int{1, 2, 3, 7, 50} {
		var got []string
		var after *WorkCursor
		for pages := 0; ; pages++ {
			if pages > len(stamps) {
				t.Fatalf("limit %d: no end after %d pages", limit, pages)
			}
			rows, next, err := s.ListWorkPage(ctx, WorkFilter{}, limit, after)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) > limit {
				t.Fatalf("limit %d: page of %d", limit, len(rows))
			}
			for _, w := range rows {
				got = append(got, w.WorkID)
			}
			if next == nil {
				break
			}
			after = next
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("limit %d: got %v, want %v", limit, got, want)
		}
	}

	failed, next, err := s.ListWorkPage(ctx, WorkFilter{States: []string{"failed"}}, 10, nil)
	if err != nil || next != nil || len(failed) != 4 {
		t.Fatalf("States filter: %d rows, next %v, err %v; want 4, nil", len(failed), next, err)
	}
	none, _, err := s.ListWorkPage(ctx, WorkFilter{States: []string{}}, 10, nil)
	if err != nil || len(none) != 0 {
		t.Fatalf("empty States: %d rows, err %v; want none", len(none), err)
	}
	if _, _, err := s.ListWorkPage(ctx, WorkFilter{States: []string{"paused"}}, 10, nil); err == nil {
		t.Fatal("a calendar-only state in States should be refused like State")
	}
}

// A group by age: failed and unavailable work updated in the window is
// Attention, older is Closed with the closed states; both timestamp formats
// (Python's +00:00 and Go's .000Z) compare by their shared prefix.
func TestWorkWindowsSplitByAge(t *testing.T) {
	s := newWorkStore(t)
	ctx := context.Background()
	mk := func(title, st, updated string) string {
		w, err := s.CreateWork(ctx, WorkCreate{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE tracked_work SET state = ?, updated_at = ? WHERE work_id = ?`, st, updated, w.WorkID); err != nil {
			t.Fatal(err)
		}
		return title
	}
	now := time.Now().UTC()
	recent := now.Add(-time.Hour).Format(tsLayout)
	old := now.Add(-30 * 24 * time.Hour).Format("2006-01-02T15:04:05.000000+00:00")
	mk("new-fail", "failed", recent)
	mk("old-fail", "failed", old)
	mk("old-unavailable", "unavailable", old)
	mk("done", "completed", recent)
	cut := now.Add(-7 * 24 * time.Hour)
	titles := func(f WorkFilter) []string {
		rows, _, err := s.ListWorkPage(ctx, f, 50, nil)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			out = append(out, r.Title)
		}
		sort.Strings(out)
		return out
	}
	failing := []string{"failed", "unavailable"}
	if got := titles(WorkFilter{Windows: []StateWindow{{States: failing, Since: &cut}}}); strings.Join(got, ",") != "new-fail" {
		t.Fatalf("attention = %v", got)
	}
	if got := titles(WorkFilter{Windows: []StateWindow{{States: []string{"completed", "cancelled", "expired"}}, {States: failing, Before: &cut}}}); strings.Join(got, ",") != "done,old-fail,old-unavailable" {
		t.Fatalf("closed = %v", got)
	}
}
