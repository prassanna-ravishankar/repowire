package state

import (
	"context"
	"errors"
	"testing"
	"time"
)

// queueExits is the queue exits on cid's trace, in order.
func queueExits(t *testing.T, s *Store, cid string) []string {
	t.Helper()
	rows, err := s.StagesFor(context.Background(), cid)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		switch r.Stage {
		case QueueDequeued, QueueExpired, QueueDropped, QueueLost:
			out = append(out, r.Stage)
		}
	}
	return out
}

// queuedAskCopy queues a copy of ask cid for repow-b at now, with ttl.
func queuedAskCopy(t *testing.T, s *Store, cid, id string, ttl float64, now time.Time) {
	t.Helper()
	c := cid
	if _, err := s.EnqueueDelivery(context.Background(), QueuedDelivery{DeliveryID: id, PeerID: "repow-b", Kind: DeliveryAsk, CorrelationID: &c,
		FromPeerName: "a", ToPeerName: "b", Text: "q"}, ttl, 10, now); err != nil {
		t.Fatal(err)
	}
}

// A row held for a replayed frame leaves the queue once, by its hold's
// decision (#1470): the expiry sweep, the cap and a loss all spare it; once
// given back it expires, once, and nothing removes it again.
func TestAHeldRowLeavesTheQueueOnce(t *testing.T) {
	s := newQDStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	queuedAskCopy(t, s, "ask-1", "d-held", 1, now)
	if held, err := s.HoldDelivery(ctx, "d-held", "hold-1", now); err != nil || !held {
		t.Fatalf("hold: %v %v", held, err)
	}
	later := now.Add(2 * time.Second) // past its expiry
	if _, err := s.ListDeliveries(ctx, "repow-b", 10, later); err != nil {
		t.Fatal(err)
	}
	if out, err := s.LoseDelivery(ctx, "d-held", later); err != nil || out != "" {
		t.Fatalf("a held row was lost: %q %v", out, err)
	}
	// The cap counts it but drops another; full of held rows, it refuses.
	for i := range 10 {
		c := "ask-other"
		if _, err := s.EnqueueDelivery(ctx, QueuedDelivery{PeerID: "repow-b", Kind: DeliveryAsk, CorrelationID: &c, FromPeerName: "a", ToPeerName: "b", Text: "q"}, 3600, 2, later.Add(time.Duration(i)*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
	}
	c := "ask-refused"
	if _, err := s.EnqueueDelivery(ctx, QueuedDelivery{PeerID: "repow-b", Kind: DeliveryAsk, CorrelationID: &c, FromPeerName: "a", ToPeerName: "b", Text: "q"}, 3600, 1, later); !errors.Is(err, ErrInboxFull) {
		t.Fatalf("a queue full of held rows took a row it cannot keep: %v", err)
	}
	if got := queueExits(t, s, "ask-refused"); len(got) != 0 {
		t.Fatalf("a refused row left exits: %v", got)
	}
	if got := queueExits(t, s, "ask-1"); len(got) != 0 {
		t.Fatalf("a held row left the queue: %v", got)
	}
	// Another replay (before expiry, as replay lists only unexpired rows)
	// takes the hold over: the first hold's release is moot.
	if held, err := s.HoldDelivery(ctx, "d-held", "hold-2", now); err != nil || !held {
		t.Fatalf("hold over: %v %v", held, err)
	}
	if err := s.ReleaseClaim(ctx, "d-held", "hold-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListDeliveries(ctx, "repow-b", 10, later); err != nil {
		t.Fatal(err)
	}
	if got := queueExits(t, s, "ask-1"); len(got) != 0 {
		t.Fatalf("an earlier hold's release let it go: %v", got)
	}
	if err := s.ReleaseClaim(ctx, "d-held", "hold-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListDeliveries(ctx, "repow-b", 10, later); err != nil {
		t.Fatal(err)
	}
	if removed, _ := s.DeleteDelivery(ctx, "d-held"); removed {
		t.Fatal("an expired row was removed twice")
	}
	if got := queueExits(t, s, "ask-1"); len(got) != 1 || got[0] != QueueExpired {
		t.Fatalf("exits = %v, want one expired", got)
	}
	// A row gone or expired is not held.
	if held, _ := s.HoldDelivery(ctx, "d-held", "hold-3", later); held {
		t.Fatal("held a row no longer queued")
	}
}

// A hold whose taker is gone (a crashed daemon) goes stale after claimGrace,
// and its row expires normally.
func TestACrashedHoldGoesStale(t *testing.T) {
	s := newQDStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	queuedAskCopy(t, s, "ask-1", "d-held", 1, now)
	if held, err := s.HoldDelivery(ctx, "d-held", "hold-1", now); err != nil || !held {
		t.Fatalf("hold: %v %v", held, err)
	}
	if _, err := s.ListDeliveries(ctx, "repow-b", 10, now.Add(claimGrace-time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := queueExits(t, s, "ask-1"); len(got) != 0 {
		t.Fatalf("a fresh hold's row left: %v", got)
	}
	if _, err := s.ListDeliveries(ctx, "repow-b", 10, now.Add(claimGrace+time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := queueExits(t, s, "ask-1"); len(got) != 1 || got[0] != QueueExpired {
		t.Fatalf("exits = %v, want one expired", got)
	}
}

// LoseDelivery reports the exit it recorded: lost, or dropped for an ask
// already closed (its copy was not why it went unanswered), or "" when the
// row is gone.
func TestLoseDeliveryReportsTheExitItRecorded(t *testing.T) {
	s := newQDStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	queuedAskCopy(t, s, "ask-open", "d-open", 3600, now)
	queuedAskCopy(t, s, "ask-closed", "d-closed", 3600, now)
	if err := s.RecordTrace(ctx, "ask-closed", "ask", "closed", "", "ask-closed", "repow-b", "repow-a", nil); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"d-open": QueueLost, "d-closed": QueueDropped, "d-gone": ""} {
		if got, err := s.LoseDelivery(ctx, id, now); err != nil || got != want {
			t.Errorf("%s: LoseDelivery = %q %v, want %q", id, got, err, want)
		}
	}
}

// The cap counts a held row and makes room from the oldest rows not held:
// a hold never lets the queue grow past its cap (Codex review of #1502).
func TestTheCapCountsAHeldRow(t *testing.T) {
	s := newQDStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for i, id := range []string{"d-a", "d-b"} {
		if _, err := s.EnqueueDelivery(ctx, QueuedDelivery{DeliveryID: id, PeerID: "repow-b", Kind: DeliveryNotify, FromPeerName: "a", ToPeerName: "b", Text: "q"}, 3600, 3, now.Add(time.Duration(i)*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
	}
	if held, err := s.HoldDelivery(ctx, "d-a", "hold-1", now); err != nil || !held {
		t.Fatalf("hold: %v %v", held, err)
	}
	if _, err := s.EnqueueDelivery(ctx, QueuedDelivery{DeliveryID: "d-c", PeerID: "repow-b", Kind: DeliveryNotify, FromPeerName: "a", ToPeerName: "b", Text: "q"}, 3600, 2, now.Add(2*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListDeliveries(ctx, "repow-b", 10, now)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, d := range rows {
		ids = append(ids, d.DeliveryID)
	}
	if len(ids) != 2 || ids[0] != "d-a" || ids[1] != "d-c" {
		t.Fatalf("queue = %v, want the held d-a and the newest d-c", ids)
	}
}

// AskCopyQueued is the queue's own answer to "can the holder still take this
// ask" (#1488): the expiry sweep's predicate, so a copy past its expiry but
// not yet swept is gone, a held copy past its expiry still counts, and a
// dropped, parked or another peer's copy never does.
func TestAnAskCopyIsQueuedOnlyWhileTheSweepWouldKeepIt(t *testing.T) {
	s := newQDStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	later := now.Add(2 * time.Second) // past a 1s expiry, before any sweep
	queued := func(cid, peer string, at time.Time) bool {
		t.Helper()
		ok, err := s.AskCopyQueued(ctx, cid, peer, at)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	queuedAskCopy(t, s, "ask-live", "d-live", 3600, now)
	queuedAskCopy(t, s, "ask-expired", "d-expired", 1, now)
	queuedAskCopy(t, s, "ask-held", "d-held", 1, now)
	queuedAskCopy(t, s, "ask-dropped", "d-dropped", 3600, now)
	queuedAskCopy(t, s, "ask-parked", "d-parked", 3600, now)
	if parked, err := s.ParkDelivery(ctx, "d-parked", 1<<20); err != nil || !parked {
		t.Fatalf("park: %v %v", parked, err)
	}
	if held, err := s.HoldDelivery(ctx, "d-held", "hold-1", now); err != nil || !held {
		t.Fatalf("hold: %v %v", held, err)
	}
	if n, err := s.DropQueuedForAsk(ctx, "ask-dropped", "repow-b", "reassigned"); err != nil || n != 1 {
		t.Fatalf("drop: %d %v", n, err)
	}
	for cid, want := range map[string]bool{"ask-live": true, "ask-expired": false, "ask-held": true, "ask-dropped": false, "ask-parked": false, "ask-none": false} {
		if got := queued(cid, "repow-b", later); got != want {
			t.Errorf("%s at its holder: queued %v, want %v", cid, got, want)
		}
	}
	if queued("ask-live", "repow-c", later) {
		t.Error("another peer's copy counts for this one")
	}
	// A hold goes stale after claimGrace, as the sweep reads it.
	if queued("ask-held", "repow-b", now.Add(claimGrace+time.Minute)) {
		t.Error("a stale hold still counts")
	}
	// DeliveryQueued reads the queue the same way.
	if ok, err := s.DeliveryQueued(ctx, "d-held", later); err != nil || !ok {
		t.Errorf("held delivery past expiry: queued %v %v, want true", ok, err)
	}
}
