package state

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParkDeliveryOnceAndHiddenFromListAndDrain(t *testing.T) {
	ctx := context.Background()
	store, err := NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now().UTC()
	for _, id := range []string{"d-1", "d-2"} {
		if _, err := store.EnqueueDelivery(ctx, QueuedDelivery{DeliveryID: id, PeerID: "p", Kind: DeliveryNotify, Text: id}, 3600, 10, now); err != nil {
			t.Fatal(err)
		}
	}
	if parked, err := store.ParkDelivery(ctx, "d-1", 20<<20); err != nil || !parked {
		t.Fatalf("first park: %v %v", parked, err)
	}
	if parked, err := store.ParkDelivery(ctx, "d-1", 20<<20); err != nil || parked {
		t.Fatalf("second park: %v %v", parked, err)
	}
	if listed, _ := store.ListDeliveries(ctx, "p", 10, now); len(listed) != 1 || listed[0].DeliveryID != "d-2" {
		t.Fatalf("listed %v", listed)
	}
	if drained, _ := store.DrainDeliveries(ctx, "p", 10, now); len(drained) != 1 || drained[0].DeliveryID != "d-2" {
		t.Fatalf("drained %v", drained)
	}
	if kept, _ := store.DeliveryQueued(ctx, "d-1", now); !kept {
		t.Fatal("a parked row is kept until its TTL")
	}
}

// TestLegacyMetadataNeverBlocksTheQueue: an empty or malformed metadata value
// reads as {}, so list, drain and park still work for that peer.
func TestLegacyMetadataNeverBlocksTheQueue(t *testing.T) {
	ctx := context.Background()
	store, err := NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now().UTC()
	for _, id := range []string{"d-empty", "d-bad", "d-ok"} {
		if _, err := store.EnqueueDelivery(ctx, QueuedDelivery{DeliveryID: id, PeerID: "p", Kind: DeliveryNotify, Text: id}, 3600, 10, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE queued_deliveries SET metadata_json = '' WHERE delivery_id = 'd-empty'`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE queued_deliveries SET metadata_json = '{not json' WHERE delivery_id = 'd-bad'`); err != nil {
		t.Fatal(err)
	}
	if listed, err := store.ListDeliveries(ctx, "p", 10, now); err != nil || len(listed) != 3 {
		t.Fatalf("listed %d, %v", len(listed), err)
	}
	if parked, err := store.ParkDelivery(ctx, "d-bad", 1); err != nil || !parked {
		t.Fatalf("park a malformed row: %v %v", parked, err)
	}
	if drained, err := store.DrainDeliveries(ctx, "p", 10, now); err != nil || len(drained) != 2 {
		t.Fatalf("drained %d, %v", len(drained), err)
	}
}

// TestDrainReadableChecksEveryRowItHandsOut: unreadable rows past the first
// batch are parked too, never drained; a failure drains nothing.
func TestDrainReadableChecksEveryRowItHandsOut(t *testing.T) {
	ctx := context.Background()
	store, err := NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	base := time.Now().UTC().Add(-time.Minute)
	for i, id := range []string{"huge-1", "huge-2", "ok-1", "ok-2"} {
		if _, err := store.EnqueueDelivery(ctx, QueuedDelivery{DeliveryID: id, PeerID: "p", Kind: DeliveryNotify, Text: id}, 3600, 10, base.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	unreadable := func(d QueuedDelivery) (int, bool) { return 99, strings.HasPrefix(d.DeliveryID, "huge") }
	drained, parked, err := store.DrainReadable(ctx, "p", 1, time.Time{}, unreadable)
	if err != nil || len(drained) != 1 || drained[0].DeliveryID != "ok-1" || len(parked) != 2 {
		t.Fatalf("drained %v, parked %v, %v", drained, parked, err)
	}
	if drained, parked, _ := store.DrainReadable(ctx, "p", 1, time.Time{}, unreadable); len(drained) != 1 || drained[0].DeliveryID != "ok-2" || len(parked) != 0 {
		t.Fatalf("second drain %v, parked again %v", drained, parked)
	}
	for _, id := range []string{"huge-1", "huge-2"} {
		if kept, _ := store.DeliveryQueued(ctx, id, time.Now()); !kept {
			t.Fatalf("%s was not kept", id)
		}
	}
}
