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
	legacy := map[string]string{"d-empty": "", "d-bad": "{not json", "d-null": "null", "d-array": "[]", "d-string": `"legacy"`}
	for _, id := range []string{"d-empty", "d-bad", "d-null", "d-array", "d-string", "d-ok"} {
		if _, err := store.EnqueueDelivery(ctx, QueuedDelivery{DeliveryID: id, PeerID: "p", Kind: DeliveryNotify, Text: id}, 3600, 10, now); err != nil {
			t.Fatal(err)
		}
	}
	for id, value := range legacy {
		if _, err := store.db.ExecContext(ctx, `UPDATE queued_deliveries SET metadata_json = ? WHERE delivery_id = ?`, value, id); err != nil {
			t.Fatal(err)
		}
	}
	if listed, err := store.ListDeliveries(ctx, "p", 10, now); err != nil || len(listed) != 6 {
		t.Fatalf("listed %d, %v", len(listed), err)
	}
	// Each legacy shape parks exactly once and then leaves the list.
	for id := range legacy {
		if parked, err := store.ParkDelivery(ctx, id, 1); err != nil || !parked {
			t.Fatalf("park %s: %v %v", id, parked, err)
		}
		if parked, err := store.ParkDelivery(ctx, id, 1); err != nil || parked {
			t.Fatalf("park %s again: %v %v", id, parked, err)
		}
	}
	if listed, err := store.ListDeliveries(ctx, "p", 10, now); err != nil || len(listed) != 1 || listed[0].DeliveryID != "d-ok" {
		t.Fatalf("listed after parking %v, %v", listed, err)
	}
	if drained, err := store.DrainDeliveries(ctx, "p", 10, now); err != nil || len(drained) != 1 {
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
	drained, parked, err := store.DrainReadable(ctx, "p", 1, time.Time{}, nil, unreadable)
	if err != nil || len(drained) != 1 || drained[0].DeliveryID != "ok-1" || len(parked) != 2 {
		t.Fatalf("drained %v, parked %v, %v", drained, parked, err)
	}
	if drained, parked, _ := store.DrainReadable(ctx, "p", 1, time.Time{}, nil, unreadable); len(drained) != 1 || drained[0].DeliveryID != "ok-2" || len(parked) != 0 {
		t.Fatalf("second drain %v, parked again %v", drained, parked)
	}
	for _, id := range []string{"huge-1", "huge-2"} {
		if kept, _ := store.DeliveryQueued(ctx, id, time.Now()); !kept {
			t.Fatalf("%s was not kept", id)
		}
	}
}
