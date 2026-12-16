package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// queuedDeliveriesDDL is copied verbatim from repowire/daemon/state/database.py
// (the queued_deliveries table + its two indexes), plus the user_version stamp
// NewStore requires.
const queuedDeliveriesDDL = `
CREATE TABLE IF NOT EXISTS queued_deliveries (
    delivery_id TEXT PRIMARY KEY,
    peer_id TEXT NOT NULL,
    repowire_session_id TEXT,
    kind TEXT NOT NULL,
    from_peer_id TEXT,
    from_peer_name TEXT NOT NULL,
    to_peer_name TEXT NOT NULL,
    correlation_id TEXT,
    text TEXT NOT NULL,
    attachments_json TEXT NOT NULL DEFAULT '[]',
    metadata_json TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_queued_deliveries_peer_created
    ON queued_deliveries(peer_id, created_at);
CREATE INDEX IF NOT EXISTS idx_queued_deliveries_expires
    ON queued_deliveries(expires_at);
PRAGMA user_version=12;
`

func newQDStore(t *testing.T) *Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "qd.db")

	seed, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatalf("open seed db: %v", err)
	}
	if _, err := seed.Exec(queuedDeliveriesDDL); err != nil {
		t.Fatalf("apply DDL: %v", err)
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

func strPtr(s string) *string { return &s }

func sampleDelivery(peerID, text string) QueuedDelivery {
	return QueuedDelivery{
		PeerID:            peerID,
		RepowireSessionID: strPtr("sess-1"),
		Kind:              DeliveryNotify,
		FromPeerID:        strPtr("from-id"),
		FromPeerName:      "alice",
		ToPeerName:        "bob",
		CorrelationID:     strPtr("cid-1"),
		Text:              text,
		Attachments:       []map[string]any{{"name": "a.txt"}},
		Metadata:          map[string]any{"k": "v"},
	}
}

func TestEnqueueAndDrainRoundTrip(t *testing.T) {
	s := newQDStore(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	enq, err := s.EnqueueDelivery(ctx, sampleDelivery("bob", "hello"), 3600, 10, now)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if enq == nil {
		t.Fatal("expected delivery, got nil")
	}
	if enq.DeliveryID == "" || enq.DeliveryID[:3] != "qd-" {
		t.Fatalf("bad delivery id %q", enq.DeliveryID)
	}

	got, err := s.DrainDeliveries(ctx, "bob", 50, now.Add(time.Second))
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("drained %d, want 1", len(got))
	}
	d := got[0]
	if d.Text != "hello" || d.Kind != DeliveryNotify || d.FromPeerName != "alice" || d.ToPeerName != "bob" {
		t.Fatalf("round-trip mismatch: %+v", d)
	}
	if d.RepowireSessionID == nil || *d.RepowireSessionID != "sess-1" {
		t.Fatalf("session id mismatch: %+v", d.RepowireSessionID)
	}
	if d.FromPeerID == nil || *d.FromPeerID != "from-id" {
		t.Fatalf("from peer id mismatch: %+v", d.FromPeerID)
	}
	if d.CorrelationID == nil || *d.CorrelationID != "cid-1" {
		t.Fatalf("correlation id mismatch: %+v", d.CorrelationID)
	}
	if len(d.Attachments) != 1 || d.Attachments[0]["name"] != "a.txt" {
		t.Fatalf("attachments mismatch: %+v", d.Attachments)
	}
	if d.Metadata["k"] != "v" {
		t.Fatalf("metadata mismatch: %+v", d.Metadata)
	}

	// Drain deletes — second drain is empty.
	again, err := s.DrainDeliveries(ctx, "bob", 50, now.Add(time.Second))
	if err != nil {
		t.Fatalf("drain again: %v", err)
	}
	if len(again) != 0 {
		t.Fatalf("expected drain to delete, got %d", len(again))
	}
}

func TestListDoesNotDelete(t *testing.T) {
	s := newQDStore(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	if _, err := s.EnqueueDelivery(ctx, sampleDelivery("bob", "x"), 3600, 10, now); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	for i := 0; i < 2; i++ {
		got, err := s.ListDeliveries(ctx, "bob", 50, now.Add(time.Second))
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("list iter %d: got %d, want 1", i, len(got))
		}
	}
}

func TestExpiryEviction(t *testing.T) {
	s := newQDStore(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	// 1s TTL.
	if _, err := s.EnqueueDelivery(ctx, sampleDelivery("bob", "old"), 1, 10, now); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	// Past expiry: list should evict + return nothing.
	got, err := s.ListDeliveries(ctx, "bob", 50, now.Add(2*time.Second))
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected expiry eviction, got %d", len(got))
	}
}

func TestEnforceCapKeepsNewest(t *testing.T) {
	s := newQDStore(t)
	ctx := context.Background()
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	// Insert 3 with cap 2; created_at must be strictly increasing.
	for i, txt := range []string{"first", "second", "third"} {
		when := base.Add(time.Duration(i) * time.Second)
		if _, err := s.EnqueueDelivery(ctx, sampleDelivery("bob", txt), 3600, 2, when); err != nil {
			t.Fatalf("enqueue %s: %v", txt, err)
		}
	}

	got, err := s.ListDeliveries(ctx, "bob", 50, base.Add(10*time.Second))
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("cap not enforced: got %d, want 2", len(got))
	}
	// Oldest ("first") should have been dropped; newest two remain, oldest-first.
	if got[0].Text != "second" || got[1].Text != "third" {
		t.Fatalf("cap kept wrong rows: %q, %q", got[0].Text, got[1].Text)
	}
}

func TestEnqueueDisabledWhenCapOrTTLZero(t *testing.T) {
	s := newQDStore(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	d, err := s.EnqueueDelivery(ctx, sampleDelivery("bob", "x"), 0, 10, now)
	if err != nil || d != nil {
		t.Fatalf("ttl=0 should no-op: d=%v err=%v", d, err)
	}
	d, err = s.EnqueueDelivery(ctx, sampleDelivery("bob", "x"), 3600, 0, now)
	if err != nil || d != nil {
		t.Fatalf("cap=0 should no-op: d=%v err=%v", d, err)
	}
}

func TestDeleteDelivery(t *testing.T) {
	s := newQDStore(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	enq, err := s.EnqueueDelivery(ctx, sampleDelivery("bob", "x"), 3600, 10, now)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	ok, err := s.DeleteDelivery(ctx, enq.DeliveryID)
	if err != nil || !ok {
		t.Fatalf("delete: ok=%v err=%v", ok, err)
	}
	ok, err = s.DeleteDelivery(ctx, enq.DeliveryID)
	if err != nil {
		t.Fatalf("second delete err: %v", err)
	}
	if ok {
		t.Fatal("second delete should report no row")
	}
}

func TestDrainNullableFieldsRoundTrip(t *testing.T) {
	s := newQDStore(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	d := QueuedDelivery{
		PeerID:       "bob",
		Kind:         DeliveryAsk,
		FromPeerName: "alice",
		ToPeerName:   "bob",
		Text:         "ping",
		// session/from/correlation/attachments/metadata all left nil.
	}
	if _, err := s.EnqueueDelivery(ctx, d, 3600, 10, now); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	got, err := s.DrainDeliveries(ctx, "bob", 50, now.Add(time.Second))
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("drained %d, want 1", len(got))
	}
	r := got[0]
	if r.RepowireSessionID != nil || r.FromPeerID != nil || r.CorrelationID != nil {
		t.Fatalf("expected nil pointers, got %+v", r)
	}
	if r.Attachments == nil || len(r.Attachments) != 0 {
		t.Fatalf("attachments should be empty slice, got %+v", r.Attachments)
	}
	if r.Metadata == nil || len(r.Metadata) != 0 {
		t.Fatalf("metadata should be empty map, got %+v", r.Metadata)
	}
	if r.Kind != DeliveryAsk {
		t.Fatalf("kind mismatch: %q", r.Kind)
	}
}

// A traced notify keeps its delivery id in the queue, so the queue can say
// whether that delivery still waits (the wire view asks).
func TestQueueKeepsATracedDeliveryIDAndAnswersForIt(t *testing.T) {
	ctx := context.Background()
	s, err := NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now().UTC()
	queued, err := s.EnqueueDelivery(ctx, QueuedDelivery{DeliveryID: "notif-delivery-abc", PeerID: "repow-b", Kind: DeliveryNotify, FromPeerName: "a", ToPeerName: "b", Text: "x"}, 60, 10, now)
	if err != nil || queued == nil || queued.DeliveryID != "notif-delivery-abc" {
		t.Fatalf("enqueue = %+v, %v", queued, err)
	}
	for at, want := range map[time.Time]bool{now: true, now.Add(2 * time.Minute): false} {
		if got, err := s.DeliveryQueued(ctx, "notif-delivery-abc", at); err != nil || got != want {
			t.Errorf("queued at %v = %v, %v; want %v", at.Sub(now), got, err, want)
		}
	}
	if got, _ := s.DeliveryQueued(ctx, "notif-delivery-other", now); got {
		t.Error("an unknown delivery reads queued")
	}
	// Expired: still in the queue past its TTL, not yet swept (#1486).
	for at, want := range map[time.Time]bool{now: false, now.Add(2 * time.Minute): true} {
		if got, err := s.DeliveryExpired(ctx, "notif-delivery-abc", at); err != nil || got != want {
			t.Errorf("expired at %v = %v, %v; want %v", at.Sub(now), got, err, want)
		}
	}
	if got, _ := s.DeliveryExpired(ctx, "notif-delivery-other", now.Add(time.Hour)); got {
		t.Error("a delivery not in the queue (handed over) reads expired")
	}
}

// The queue records how each traced notify left it, under its delivery id,
// on every path: drained or replayed, expired, dropped at the cap, dropped
// for a peer that cannot take input. Untraced rows get no stage.
func TestQueueRecordsEachTracedNotifyOutcome(t *testing.T) {
	ctx := context.Background()
	s, err := NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now().UTC()
	enqueue := func(id, peer string, traced bool, ttl float64, max int, at time.Time) {
		t.Helper()
		if traced {
			if err := s.RecordTrace(ctx, id, "notify", "pending", "", id, peer, "repow-a", nil); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.EnqueueDelivery(ctx, QueuedDelivery{DeliveryID: id, PeerID: peer, Kind: DeliveryNotify, FromPeerName: "a", ToPeerName: "b", Text: "x"}, ttl, max, at); err != nil {
			t.Fatal(err)
		}
	}
	last := func(id string) (stage, status, reason string) {
		rows, err := s.StagesFor(ctx, id)
		if err != nil || len(rows) == 0 {
			return "", "", ""
		}
		r := rows[len(rows)-1]
		reason, _ = r.Detail["reason"].(string)
		return r.Stage, r.Status, reason
	}

	enqueue("n-drained", "repow-drain", true, 60, 10, now)
	enqueue("n-untraced", "repow-drain", false, 60, 10, now)
	if _, err := s.DrainDeliveries(ctx, "repow-drain", 10, now); err != nil {
		t.Fatal(err)
	}
	enqueue("n-replayed", "repow-ws", true, 60, 10, now)
	if _, err := s.DeleteDelivery(ctx, "n-replayed"); err != nil {
		t.Fatal(err)
	}
	enqueue("n-expired", "repow-exp", true, 1, 10, now)
	enqueue("n-later", "repow-exp", true, 60, 10, now.Add(2*time.Second)) // enqueue sweeps the expired row
	enqueue("n-capped", "repow-cap", true, 60, 1, now)
	enqueue("n-newer", "repow-cap", true, 60, 1, now.Add(time.Millisecond))
	enqueue("n-unaddressable", "repow-gone", true, 60, 10, now)
	if _, err := s.DeleteDeliveriesForPeer(ctx, "repow-gone"); err != nil {
		t.Fatal(err)
	}

	for id, want := range map[string][3]string{
		"n-drained":       {QueueDequeued, "ok", ""},
		"n-replayed":      {QueueDequeued, "ok", ""},
		"n-expired":       {QueueExpired, "fail", ""},
		"n-capped":        {QueueDropped, "fail", "queue_cap"},
		"n-unaddressable": {QueueDropped, "fail", "peer_not_addressable"},
		"n-later":         {"pending", "ok", ""},
		"n-newer":         {"pending", "ok", ""},
	} {
		stage, status, reason := last(id)
		if [3]string{stage, status, reason} != want {
			t.Errorf("%s last stage = %s/%s/%s, want %v", id, stage, status, reason, want)
		}
	}
	if stage, _, _ := last("n-untraced"); stage != "" {
		t.Errorf("an untraced row got stage %q", stage)
	}
}

// Two workers taking one peer's head row at once (DrainDeliveries with one)
// never share a row and never skip one: every row is taken exactly once, and
// each worker sees its own rows in queue order (#1433). Rows queued within
// one timestamp keep insertion order.
func TestTwoTakersShareOnePeersInboxExactlyOnce(t *testing.T) {
	s := newQDStore(t)
	ctx := context.Background()
	now := time.Now()
	const n = 60
	for i := 0; i < n; i++ {
		if _, err := s.AppendDelivery(ctx, QueuedDelivery{PeerID: "p1", Kind: DeliveryNotify, FromPeerName: "a", ToPeerName: "p1", Text: fmt.Sprintf("%03d", i)}, 3600, n, now); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	seen := map[string]int{}
	var wg sync.WaitGroup
	for w := 0; w < 2; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			last := ""
			for {
				rows, err := s.DrainDeliveries(ctx, "p1", 1, now)
				if err != nil {
					t.Error(err)
					return
				}
				if len(rows) == 0 {
					return
				}
				if rows[0].Text <= last {
					t.Errorf("took %s after %s", rows[0].Text, last)
				}
				last = rows[0].Text
				mu.Lock()
				seen[last]++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	for i := 0; i < n; i++ {
		if k := fmt.Sprintf("%03d", i); seen[k] != 1 {
			t.Fatalf("row %s taken %d times", k, seen[k])
		}
	}
}

// AppendDelivery refuses a row past the cap rather than drop the oldest.
func TestAppendDeliveryRefusesAtTheCap(t *testing.T) {
	s := newQDStore(t)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if _, err := s.AppendDelivery(ctx, QueuedDelivery{PeerID: "p1", Kind: DeliveryNotify, FromPeerName: "a", ToPeerName: "p1", Text: fmt.Sprint(i)}, 3600, 2, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.AppendDelivery(ctx, QueuedDelivery{PeerID: "p1", Kind: DeliveryNotify, FromPeerName: "a", ToPeerName: "p1", Text: "2"}, 3600, 2, time.Time{}); !errors.Is(err, ErrInboxFull) {
		t.Fatalf("past the cap: %v", err)
	}
	rows, _ := s.ListDeliveries(ctx, "p1", 10, time.Time{})
	if len(rows) != 2 || rows[0].Text != "0" {
		t.Fatalf("rows %+v, want the first two kept", rows)
	}
}

// A claim holds the head in place for one taker (#1433 review): another
// token finds it busy, its own token gets it again, a release by the next
// taker gives it back first in line, and an expiry sweep stands even when
// nothing is claimed.
func TestClaimsHoldTheHeadInPlace(t *testing.T) {
	s := newQDStore(t)
	ctx := context.Background()
	now := time.Now()
	for _, text := range []string{"a", "b"} {
		if _, err := s.AppendDelivery(ctx, QueuedDelivery{PeerID: "p1", Kind: DeliveryNotify, FromPeerName: "x", ToPeerName: "p1", Text: text}, 3600, 10, now); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(token string) string {
		t.Helper()
		d, err := s.ClaimDelivery(ctx, "p1", token, now)
		if err != nil {
			t.Fatal(err)
		}
		if d == nil {
			return ""
		}
		return d.Text
	}
	if got := claim("t1"); got != "a" {
		t.Fatalf("t1 took %q", got)
	}
	if got := claim("t2"); got != "" {
		t.Fatalf("t2 took %q from under t1's claim", got)
	}
	if got := claim("t1"); got != "a" {
		t.Fatalf("t1 again took %q, want its own claim", got)
	}
	if n, err := s.ReleaseStaleClaims(ctx, "p1", "t2"); err != nil || n != 1 {
		t.Fatalf("release stale: %d %v", n, err)
	}
	if got := claim("t2"); got != "a" {
		t.Fatalf("after taking over t2 took %q, want a first", got)
	}
	if err := s.ReleaseClaim(ctx, "missing", "t2"); err != nil {
		t.Fatal(err)
	}
	rows, _ := s.ListDeliveries(ctx, "p1", 5, now)
	if err := s.ReleaseClaim(ctx, rows[0].DeliveryID, "t1"); err != nil {
		t.Fatal(err)
	}
	if got := claim("t3"); got != "" {
		t.Fatalf("a release by a token that does not hold it freed %q", got)
	}
	if err := s.ReleaseClaim(ctx, rows[0].DeliveryID, "t2"); err != nil {
		t.Fatal(err)
	}
	if got := claim("t3"); got != "a" {
		t.Fatalf("after its release t3 took %q, want a", got)
	}
	// Two takers racing for one head: exactly one gets it.
	for i := 0; i < 20; i++ {
		if _, err := s.DeleteDeliveriesForPeer(ctx, "p2"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AppendDelivery(ctx, QueuedDelivery{PeerID: "p2", Kind: DeliveryNotify, FromPeerName: "x", ToPeerName: "p2", Text: "one"}, 3600, 10, now); err != nil {
			t.Fatal(err)
		}
		var got [2]*QueuedDelivery
		var wg sync.WaitGroup
		for w := range got {
			wg.Add(1)
			go func() {
				defer wg.Done()
				d, err := s.ClaimDelivery(ctx, "p2", fmt.Sprintf("w%d", w), now)
				if err != nil {
					t.Error(err)
				}
				got[w] = d
			}()
		}
		wg.Wait()
		if (got[0] == nil) == (got[1] == nil) {
			t.Fatalf("race %d: %+v %+v, want exactly one taker", i, got[0], got[1])
		}
	}
	// Past its ttl, a row is swept as expired though nothing was claimed.
	later := now.Add(2 * time.Hour)
	if got, err := s.ClaimDelivery(ctx, "p1", "t9", later); err != nil || got != nil {
		t.Fatalf("claim after expiry: %+v %v", got, err)
	}
	if rows, _ := s.ListDeliveries(ctx, "p1", 5, now); len(rows) != 0 {
		t.Fatalf("expired rows %+v, want the sweep committed", rows)
	}
}

// The expiry sweep spares a row claimed for a handoff in progress, and
// sweeps it once the claim is older than its grace (#1433 review).
func TestTheExpirySweepSparesAFreshClaim(t *testing.T) {
	s := newQDStore(t)
	ctx := context.Background()
	now := time.Now()
	if _, err := s.AppendDelivery(ctx, QueuedDelivery{PeerID: "p1", Kind: DeliveryNotify, FromPeerName: "x", ToPeerName: "p1", Text: "a"}, 60, 10, now); err != nil {
		t.Fatal(err)
	}
	if d, err := s.ClaimDelivery(ctx, "p1", "t1", now.Add(59*time.Second)); err != nil || d == nil {
		t.Fatalf("claim: %+v %v", d, err)
	}
	past := now.Add(2 * time.Minute) // expired, the claim a minute old
	if _, err := s.DrainDeliveries(ctx, "other", 1, past); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.db.QueryContext(ctx, `SELECT 1 FROM queued_deliveries WHERE peer_id = 'p1'`); n != nil {
		has := n.Next()
		_ = n.Close()
		if !has {
			t.Fatal("a row claimed for a handoff was swept under it")
		}
	}
	if _, err := s.DrainDeliveries(ctx, "other", 1, now.Add(15*time.Minute)); err != nil {
		t.Fatal(err)
	}
	rows, _ := s.db.QueryContext(ctx, `SELECT 1 FROM queued_deliveries WHERE peer_id = 'p1'`)
	has := rows.Next()
	_ = rows.Close()
	if has {
		t.Fatal("a claim past its grace kept its expired row")
	}
}

// A claim takes the inbox's head in insertion order: a send whose
// timestamp was taken before another's commit never jumps it (#1433
// review).
func TestAClaimTakesTheHeadInInsertionOrder(t *testing.T) {
	s := newQDStore(t)
	ctx := context.Background()
	now := time.Now()
	if _, err := s.AppendDelivery(ctx, QueuedDelivery{PeerID: "p1", Kind: DeliveryNotify, FromPeerName: "x", ToPeerName: "p1", Text: "committed first"}, 60, 10, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendDelivery(ctx, QueuedDelivery{PeerID: "p1", Kind: DeliveryNotify, FromPeerName: "x", ToPeerName: "p1", Text: "stamped earlier"}, 60, 10, now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	d, err := s.ClaimDelivery(ctx, "p1", "t1", now)
	if err != nil || d == nil || d.Text != "committed first" {
		t.Fatalf("claimed %+v %v", d, err)
	}
}

// An ask's queued copy records how it left the queue under the ask's
// correlation id, naming the holder it was for, whether or not the ask was
// traced before (a scheduled ask is not), as a traced notify's does under
// its delivery id. A row that left the queue undelivered no longer reads as
// waiting (#1438).
func TestQueueRecordsEachTracedAskOutcomeUnderItsCorrelationID(t *testing.T) {
	ctx := context.Background()
	s, err := NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now().UTC()
	enqueue := func(cid, id, peer string, kind DeliveryKind, traced bool, ttl float64, max int, at time.Time) {
		t.Helper()
		trace := id
		if kind == DeliveryAsk {
			trace = cid
		}
		if traced {
			if err := s.RecordTrace(ctx, trace, string(kind), "pending", "", trace, peer, "repow-a", nil); err != nil {
				t.Fatal(err)
			}
		}
		d := QueuedDelivery{DeliveryID: id, PeerID: peer, Kind: kind, FromPeerName: "a", ToPeerName: "b", Text: "x"}
		if kind == DeliveryAsk {
			d.CorrelationID = &cid
		}
		if _, err := s.EnqueueDelivery(ctx, d, ttl, max, at); err != nil {
			t.Fatal(err)
		}
	}
	last := func(trace string) (stage, peer, deliveryID, reason string) {
		rows, err := s.StagesFor(ctx, trace)
		if err != nil || len(rows) == 0 {
			return "", "", "", ""
		}
		r := rows[len(rows)-1]
		reason, _ = r.Detail["reason"].(string)
		return r.Stage, r.PeerID, r.DeliveryID, reason
	}

	enqueue("ask-expired", "d-expired", "repow-b", DeliveryAsk, true, 1, 10, now)
	enqueue("ask-untraced", "d-untraced", "repow-b", DeliveryAsk, false, 1, 10, now)
	enqueue("", "n-expired", "repow-b", DeliveryNotify, true, 1, 10, now)
	enqueue("ask-moved", "d-moved", "repow-c", DeliveryAsk, true, 60, 10, now)
	if _, err := s.DropQueuedForAsk(ctx, "ask-moved", "repow-c", "reassigned"); err != nil {
		t.Fatal(err)
	}
	enqueue("ask-taken", "d-taken", "repow-d", DeliveryAsk, true, 60, 10, now)
	if _, err := s.DeleteDelivery(ctx, "d-taken"); err != nil {
		t.Fatal(err)
	}
	// Any queue read after the TTL sweeps every peer's expired rows.
	if _, err := s.DrainDeliveries(ctx, "repow-other", 10, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}

	for trace, want := range map[string][4]string{
		"ask-expired":  {QueueExpired, "repow-b", "d-expired", ""},
		"ask-untraced": {QueueExpired, "repow-b", "d-untraced", ""},
		"n-expired":    {QueueExpired, "repow-b", "n-expired", ""},
		"ask-moved":    {QueueDropped, "repow-c", "d-moved", "reassigned"},
		"ask-taken":    {QueueDequeued, "repow-d", "d-taken", ""},
	} {
		stage, peer, deliveryID, reason := last(trace)
		if [4]string{stage, peer, deliveryID, reason} != want {
			t.Errorf("%s last stage = %s/%s/%s/%s, want %v", trace, stage, peer, deliveryID, reason, want)
		}
	}
	if left, _ := s.ListDeliveries(ctx, "repow-b", 10, now); len(left) != 0 {
		t.Errorf("the sweep left %d rows", len(left))
	}
	// The conversation reads why a copy was dropped.
	traces, err := s.TracesAbout(ctx, "repow-c", nil, 10)
	reason := ""
	for _, tr := range traces {
		if tr.Stage == QueueDropped {
			reason = tr.Reason
		}
	}
	if err != nil || reason != "reassigned" {
		t.Errorf("activity traces = %+v %v", traces, err)
	}
	settled, err := s.SettledTraces(ctx, []string{"n-expired", "ask-expired", "ask-moved"})
	if err != nil || !settled["n-expired"] || !settled["ask-expired"] || !settled["ask-moved"] {
		t.Errorf("settled = %v %v", settled, err)
	}
}

// An undelivered copy of an ask whose close is already on its trace reads
// dropped (ask_settled), never expired: the ask was answered. A copy handed
// over still reads dequeued. A drain withheld after it committed records its
// rows dropped under the same traces: every ask's, and only a traced
// notify's (#1438).
func TestASettledAsksCopyNeverReadsUndelivered(t *testing.T) {
	ctx := context.Background()
	s, err := NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Now().UTC()
	ask := func(cid, id string) {
		c := cid
		if _, err := s.EnqueueDelivery(ctx, QueuedDelivery{DeliveryID: id, PeerID: "repow-b", Kind: DeliveryAsk, CorrelationID: &c, FromPeerName: "a", ToPeerName: "b", Text: "q"}, 1, 10, now); err != nil {
			t.Fatal(err)
		}
	}
	for _, cid := range []string{"ask-answered", "ask-open"} {
		if err := s.RecordTrace(ctx, cid, "ask", "created", "", cid, "repow-b", "repow-a", nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RecordTrace(ctx, "ask-answered", "ask", "closed", "", "ask-answered", "repow-b", "repow-a", map[string]any{"close_reason": "answered"}); err != nil {
		t.Fatal(err)
	}
	ask("ask-answered", "d-answered")
	ask("ask-open", "d-open")
	if _, err := s.DrainDeliveries(ctx, "repow-other", 10, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	last := func(cid string) (string, string) {
		rows, _ := s.StagesFor(ctx, cid)
		r := rows[len(rows)-1]
		reason, _ := r.Detail["reason"].(string)
		if want := map[bool]string{true: "ok", false: "fail"}[r.Stage == QueueDequeued || (r.Stage == QueueDropped && !FailedDrop[reason])]; r.Status != want {
			t.Errorf("%s %s status = %q, want %q", cid, r.Stage, r.Status, want)
		}
		return r.Stage, reason
	}
	if stage, reason := last("ask-answered"); stage != QueueDropped || reason != "ask_settled" {
		t.Errorf("answered ask's copy = %s %s", stage, reason)
	}
	if stage, _ := last("ask-open"); stage != QueueExpired {
		t.Errorf("open ask's copy = %s", stage)
	}
	// Handed over stays dequeued even once the ask is closed.
	ask("ask-answered", "d-taken")
	if _, err := s.DrainDeliveries(ctx, "repow-b", 10, now); err != nil {
		t.Fatal(err)
	}
	if stage, _ := last("ask-answered"); stage != QueueDequeued {
		t.Errorf("a taken copy = %s", stage)
	}

	cid := "ask-open"
	if err := s.RecordTrace(ctx, "n-traced", "notify", "pending", "", "n-traced", "repow-b", "repow-a", nil); err != nil {
		t.Fatal(err)
	}
	withheld := []QueuedDelivery{
		{DeliveryID: "d-w1", PeerID: "repow-b", Kind: DeliveryAsk, CorrelationID: &cid},
		{DeliveryID: "n-traced", PeerID: "repow-b", Kind: DeliveryNotify},
		{DeliveryID: "n-untraced", PeerID: "repow-b", Kind: DeliveryNotify},
	}
	if err := s.RecordDropped(ctx, withheld, "peer_not_addressable"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"ask-open", "n-traced"} {
		if stage, reason := last(id); stage != QueueDropped || reason != "peer_not_addressable" {
			t.Errorf("%s = %s %s", id, stage, reason)
		}
	}
	if rows, _ := s.StagesFor(ctx, "n-untraced"); len(rows) != 0 {
		t.Errorf("an untraced notify got %+v", rows)
	}
}
