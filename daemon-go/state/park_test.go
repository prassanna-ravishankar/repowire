package state

import (
	"context"
	"path/filepath"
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
