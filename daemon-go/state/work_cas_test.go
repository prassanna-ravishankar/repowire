package state

import (
	"context"
	"errors"
	"testing"
)

// raceOnce makes change land once, between the next conditional write's
// read and its write, as a concurrent writer would.
func raceOnce(t *testing.T, change func()) {
	t.Helper()
	fired := false
	beforeConditionalWrite = func(string) {
		if fired {
			return
		}
		fired = true
		change()
	}
	t.Cleanup(func() { beforeConditionalWrite = func(string) {} })
}

// dispatched is work acquired and delivered (or deferred) on one attempt.
func dispatched(t *testing.T, s *Store, status string) (*TrackedWork, string) {
	t.Helper()
	ctx := context.Background()
	w, err := s.CreateWork(ctx, WorkCreate{Title: "fire"})
	if err != nil {
		t.Fatal(err)
	}
	acquired, err := s.AcquireForDispatch(ctx, w.WorkID, AcquireOptions{RunnerOwnerID: "r", LeaseUntil: "2099-01-01T00:00:00+00:00"})
	if err != nil || acquired == nil {
		t.Fatalf("acquire: %v %v", acquired, err)
	}
	attempt := runnerCurrentAttempt(acquired)
	if _, err := s.UpdateAttempt(ctx, w.WorkID, attempt, AttemptUpdate{Status: &status}); err != nil {
		t.Fatal(err)
	}
	return w, attempt
}

// A cancel that lands between arm's read and its write wins: the fire
// stays cancelled, never running over its cleanup (#1523).
func TestArmLosesToACancelThatGotThereFirst(t *testing.T) {
	for _, status := range []string{"delivered", "deferred"} {
		t.Run(status, func(t *testing.T) {
			s := newWorkStore(t)
			ctx := context.Background()
			w, attempt := dispatched(t, s, status)
			raceOnce(t, func() {
				beforeConditionalWrite = func(string) {} // the cancel's own write is not raced
				if _, err := s.UpdateWorkState(ctx, w.WorkID, WorkUpdate{State: "cancelled", AttemptID: &attempt}); err != nil {
					t.Fatalf("cancel: %v", err)
				}
			})
			armed, err := s.ArmAttempt(ctx, w.WorkID, attempt)
			if err != nil || armed != nil {
				t.Fatalf("arm = %v, %v; want nothing armed", armed, err)
			}
			if got, _ := s.GetWork(ctx, w.WorkID); got.State != "cancelled" {
				t.Fatalf("state = %s, want cancelled", got.State)
			}
		})
	}
}

// Unraced, arm moves the fire to running, and a deferred attempt reads
// delivered.
func TestArmRunsTheFireItsTurnTook(t *testing.T) {
	s := newWorkStore(t)
	ctx := context.Background()
	w, attempt := dispatched(t, s, "deferred")
	armed, err := s.ArmAttempt(ctx, w.WorkID, attempt)
	if err != nil || armed == nil || armed.State != "running" || armed.Phase == nil || *armed.Phase != "turn_started" {
		t.Fatalf("arm = %+v, %v", armed, err)
	}
	for _, raw := range toAnySlice(runnerProvenance(armed)["runner"].(map[string]any)["attempts"]) {
		if a := raw.(map[string]any); a["attempt_id"] == attempt && (a["status"] != "delivered" || a["delivery_state"] != "delivered") {
			t.Fatalf("attempt = %v, want delivered", a)
		}
	}
	if again, err := s.ArmAttempt(ctx, w.WorkID, attempt); err != nil || again != nil {
		t.Fatalf("a second arm = %v, %v; want nothing", again, err)
	}
	if other, err := s.ArmAttempt(ctx, w.WorkID, "attempt-other"); err != nil || other != nil {
		t.Fatalf("another attempt's arm = %v, %v", other, err)
	}
}

// A state write checks the work it replaces: a terminal transition that
// landed after its read is not overwritten.
func TestAStateWriteDoesNotOverwriteATransitionAfterItsRead(t *testing.T) {
	s := newWorkStore(t)
	ctx := context.Background()
	w, attempt := dispatched(t, s, "delivered")
	raceOnce(t, func() {
		beforeConditionalWrite = func(string) {}
		if _, err := s.UpdateWorkState(ctx, w.WorkID, WorkUpdate{State: "failed", AttemptID: &attempt}); err != nil {
			t.Fatalf("fail: %v", err)
		}
	})
	if _, err := s.UpdateWorkState(ctx, w.WorkID, WorkUpdate{State: "running", AttemptID: &attempt}); err == nil {
		t.Fatal("running was written over failed")
	}
	if got, _ := s.GetWork(ctx, w.WorkID); got.State != "failed" {
		t.Fatalf("state = %s, want failed", got.State)
	}
}

// Two retries of one attempt: the second finds the work moved on to the
// first's attempt and dispatches nothing (#1523).
func TestOverlappingRetriesDispatchOnce(t *testing.T) {
	s := newWorkStore(t)
	ctx := context.Background()
	w, a := dispatched(t, s, "delivered")
	retry := AcquireOptions{RunnerOwnerID: "r", LeaseUntil: "2099-01-01T00:00:00+00:00", Retry: true, FromAttempt: &a}
	first, err := s.AcquireForDispatch(ctx, w.WorkID, retry)
	if err != nil || first == nil {
		t.Fatalf("first retry: %v %v", first, err)
	}
	b := runnerCurrentAttempt(first)
	delivered := "delivered"
	if _, err := s.UpdateAttempt(ctx, w.WorkID, b, AttemptUpdate{Status: &delivered}); err != nil {
		t.Fatal(err)
	}
	// Retryable again (delivered), but on B: the retry checked A.
	if second, err := s.AcquireForDispatch(ctx, w.WorkID, retry); !errors.Is(err, ErrWorkMoved) || second != nil {
		t.Fatalf("second retry = %v, %v; want ErrWorkMoved", second, err)
	}
	if got, _ := s.GetWork(ctx, w.WorkID); runnerCurrentAttempt(got) != b {
		t.Fatalf("current attempt = %s, want %s", runnerCurrentAttempt(got), b)
	}
	// The same race, landing between the second retry's read and write.
	c := b
	retry.FromAttempt = &c
	raceOnce(t, func() {
		beforeConditionalWrite = func(string) {}
		if _, err := s.AcquireForDispatch(ctx, w.WorkID, retry); err != nil {
			t.Fatalf("racing retry: %v", err)
		}
	})
	if late, err := s.AcquireForDispatch(ctx, w.WorkID, retry); late != nil || (err != nil && !errors.Is(err, ErrWorkMoved)) {
		t.Fatalf("late retry = %v, %v; want nothing dispatched", late, err)
	}
}

// Work that keeps changing under a writer answers ErrWorkMoved, bounded.
func TestAWriterGivesUpOnWorkThatKeepsMoving(t *testing.T) {
	s := newWorkStore(t)
	ctx := context.Background()
	w, attempt := dispatched(t, s, "delivered")
	tries := 0
	beforeConditionalWrite = func(id string) {
		tries++
		phase := "x"
		// Move the row on behind the writer: a direct write, as another
		// daemon component would.
		if _, err := s.db.ExecContext(ctx, `UPDATE tracked_work SET state = CASE state WHEN 'delivered' THEN 'deferred' ELSE 'delivered' END, phase = ? WHERE work_id = ?`, phase, id); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { beforeConditionalWrite = func(string) {} })
	if _, err := s.ArmAttempt(ctx, w.WorkID, attempt); !errors.Is(err, ErrWorkMoved) {
		t.Fatalf("arm = %v, want ErrWorkMoved", err)
	}
	if tries != casTries {
		t.Fatalf("tries = %d, want %d", tries, casTries)
	}
}

// The stale-dispatch sweep leaves work that moved on after its list.
func TestTheStaleDispatchSweepSkipsWorkThatMovedOn(t *testing.T) {
	s := newWorkStore(t)
	ctx := context.Background()
	w, err := s.CreateWork(ctx, WorkCreate{Title: "fire"})
	if err != nil {
		t.Fatal(err)
	}
	acquired, err := s.AcquireForDispatch(ctx, w.WorkID, AcquireOptions{RunnerOwnerID: "r", LeaseUntil: "2000-01-01T00:00:00+00:00"})
	if err != nil || acquired == nil {
		t.Fatal(err)
	}
	attempt := runnerCurrentAttempt(acquired)
	raceOnce(t, func() {
		beforeConditionalWrite = func(string) {}
		delivered := "delivered"
		if _, err := s.UpdateAttempt(ctx, w.WorkID, attempt, AttemptUpdate{Status: &delivered}); err != nil {
			t.Fatal(err)
		}
	})
	recovered, err := s.RecoverStaleDispatching(ctx, "2001-01-01T00:00:00+00:00")
	if err != nil || len(recovered) != 0 {
		t.Fatalf("recovered = %v, %v; want none", recovered, err)
	}
	if got, _ := s.GetWork(ctx, w.WorkID); got.State != "delivered" {
		t.Fatalf("state = %s, want delivered", got.State)
	}
}

// A cancel that finds the work dispatched since its read flags the work it
// replaces: in flight, cancel requested, for its caller to release (#1523).
func TestACancelRacedByADispatchFlagsTheDispatchedWork(t *testing.T) {
	s := newWorkStore(t)
	ctx := context.Background()
	w, err := s.CreateWork(ctx, WorkCreate{Title: "fire"})
	if err != nil {
		t.Fatal(err)
	}
	raceOnce(t, func() {
		beforeConditionalWrite = func(string) {}
		acquired, err := s.AcquireForDispatch(ctx, w.WorkID, AcquireOptions{RunnerOwnerID: "r", LeaseUntil: "2099-01-01T00:00:00+00:00"})
		if err != nil || acquired == nil {
			t.Fatalf("acquire: %v %v", acquired, err)
		}
		delivered := "delivered"
		if _, err := s.UpdateAttempt(ctx, w.WorkID, runnerCurrentAttempt(acquired), AttemptUpdate{Status: &delivered}); err != nil {
			t.Fatal(err)
		}
	})
	got, err := s.CancelWork(ctx, w.WorkID, nil, "")
	if err != nil || got == nil || got.State != "delivered" || !got.CancelRequested || got.Terminal() {
		t.Fatalf("cancel = %+v, %v; want delivered, cancel requested", got, err)
	}
}

// A current_attempt_id that is not a string reads as none on both sides, so
// such a row stays writable.
func TestARowWithANonStringAttemptIDStaysWritable(t *testing.T) {
	s := newWorkStore(t)
	ctx := context.Background()
	w, err := s.CreateWork(ctx, WorkCreate{Title: "odd", Provenance: map[string]any{"runner": map[string]any{"current_attempt_id": 5}}})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.UpdateWorkState(ctx, w.WorkID, WorkUpdate{State: "running"}); err != nil || got == nil || got.State != "running" {
		t.Fatalf("update = %+v, %v", got, err)
	}
}

// A checked retry that is no longer eligible (cancelled, or in a state a
// retry does not take) answers ErrWorkMoved; an unchecked one, nothing.
func TestACheckedRetryThatIsNoLongerEligibleMoved(t *testing.T) {
	s := newWorkStore(t)
	ctx := context.Background()
	w, a := dispatched(t, s, "delivered")
	retry := func(from *string) (*TrackedWork, error) {
		return s.AcquireForDispatch(ctx, w.WorkID, AcquireOptions{RunnerOwnerID: "r", LeaseUntil: "2099-01-01T00:00:00+00:00", Retry: true, FromAttempt: from})
	}
	if _, err := s.UpdateWorkState(ctx, w.WorkID, WorkUpdate{State: "running", AttemptID: &a}); err != nil {
		t.Fatal(err)
	}
	if got, err := retry(&a); got != nil || !errors.Is(err, ErrWorkMoved) {
		t.Fatalf("checked retry of running work = %v, %v; want ErrWorkMoved", got, err)
	}
	if got, err := retry(nil); got != nil || err != nil {
		t.Fatalf("unchecked retry of running work = %v, %v; want nothing", got, err)
	}
	if _, err := s.CancelWork(ctx, w.WorkID, nil, ""); err != nil {
		t.Fatal(err)
	}
	if got, err := retry(&a); got != nil || !errors.Is(err, ErrWorkMoved) {
		t.Fatalf("checked retry of cancel-requested work = %v, %v; want ErrWorkMoved", got, err)
	}
}
