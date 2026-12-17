package service

import (
	"context"
	"testing"
	"time"
)

// TestAskManyParentsLiveAsLongAsTheirAsks (#666): a parent past the ask
// lifetime reads as not found, and creating the next parent drops it, so the
// tracker holds only parents whose children can still be reported.
func TestAskManyParentsLiveAsLongAsTheirAsks(t *testing.T) {
	asks := NewAskTracker(time.Hour)
	tracker := NewAskManyTracker(asks)
	old := tracker.Create("orchestrator", "status?", 0)
	tracker.mu.Lock()
	old.CreatedAt = time.Now().UTC().Add(-2 * time.Hour)
	tracker.mu.Unlock()

	if _, ok := tracker.Status(context.Background(), old.ParentID, time.Time{}); ok {
		t.Fatal("a parent past the ask lifetime is still reported")
	}
	fresh := tracker.Create("orchestrator", "again?", 0)
	if _, ok := tracker.Status(context.Background(), fresh.ParentID, time.Time{}); !ok {
		t.Fatal("a fresh parent is not reported")
	}
	tracker.mu.Lock()
	_, held := tracker.parents[old.ParentID]
	n := len(tracker.parents)
	tracker.mu.Unlock()
	if held || n != 1 {
		t.Fatalf("after the next create the tracker holds %d parents (expired one held: %v)", n, held)
	}
}

// A fan-out child that closed undelivered (its queued copy given up) never
// reached its recipient: it counts as failed, not acked.
func TestAnUndeliveredFanOutChildFailed(t *testing.T) {
	if got := askManyChildStatus(&Ask{Closed: true, CloseReason: CloseUndelivered}); got != "failed" {
		t.Fatalf("status = %q", got)
	}
}
