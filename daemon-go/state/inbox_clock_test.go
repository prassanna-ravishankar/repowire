package state

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// Inbox items minted in the same millisecond, or with the clock behind the
// last one, still get strictly increasing created_at, across a restart too
// (#844).
func TestInboxCreatedAtStrictlyIncreases(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	frozen := time.Date(2026, 12, 3, 11, 0, 0, 0, time.UTC)
	var stamps []string
	for i := 0; i < 5; i++ {
		item := &InboxItem{Kind: "notify", Text: "x", CreatedAt: s.inboxClock.next(ctx, s.db, "inbox_items", frozen)}
		if err := s.InsertInboxItem(ctx, item); err != nil {
			t.Fatal(err)
		}
		stamps = append(stamps, item.CreatedAt)
	}
	for i := 1; i < len(stamps); i++ {
		if stamps[i] <= stamps[i-1] {
			t.Fatalf("stamps not increasing: %v", stamps)
		}
	}
	if stamps[0] != "2026-12-03T11:00:00.000Z" || stamps[4] != "2026-12-03T11:00:00.004Z" {
		t.Fatalf("stamps = %v", stamps)
	}
	// A minted item (no CreatedAt) after a clock that went back is still last.
	late := &InboxItem{Kind: "notify", Text: "y"}
	s.inboxClock.last = "2099-01-01T00:00:00.000Z"
	if err := s.InsertInboxItem(ctx, late); err != nil || late.CreatedAt != "2099-01-01T00:00:00.001Z" {
		t.Fatalf("after a clock behind = %q %v", late.CreatedAt, err)
	}
	_ = s.Close()
	// A restart reads the last from the table.
	s2, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if got := s2.inboxClock.next(ctx, s2.db, "inbox_items", time.Now()); got != "2099-01-01T00:00:00.002Z" {
		t.Fatalf("after a restart = %q", got)
	}
}

// Peer messages get the same strictly increasing created_at (#844).
func TestPeerMessageCreatedAtStrictlyIncreases(t *testing.T) {
	ctx := context.Background()
	s, err := NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	prev := ""
	for i := 0; i < 50; i++ {
		msg := &PeerMessage{Kind: "notify", PeerID: "b", FromPeerID: "a", Text: "x"}
		if err := s.InsertPeerMessage(ctx, msg); err != nil {
			t.Fatal(err)
		}
		if msg.CreatedAt <= prev {
			t.Fatalf("message %d at %s, not after %s", i, msg.CreatedAt, prev)
		}
		prev = msg.CreatedAt
	}
}
