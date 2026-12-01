package state

import (
	"context"
	"path/filepath"
	"testing"
)

// Schema 23 carries every column its features read: durable asks (#718), the
// human's surface on messages, and an inbox item's withdrawal (#732).
func TestSchema23Columns(t *testing.T) {
	s, err := NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for table, cols := range map[string][]string{
		"asks":          {"correlation_id", "record", "updated_at"},
		"peer_messages": {"surface"},
		"inbox_items":   {"resolved_at", "resolution", "resolved_by", "resolution_reason"},
	} {
		for _, col := range cols {
			var n int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, table, col).Scan(&n); err != nil || n != 1 {
				t.Errorf("%s.%s: count %d, err %v", table, col, n, err)
			}
		}
	}
}

// Resolving an item the human already read keeps when and where they read it.
func TestResolveKeepsAnExistingRead(t *testing.T) {
	s, err := NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	item := &InboxItem{ID: "inb-1", Direction: InboxIn, Kind: "notify", TraceID: "t", TraceKind: "notify", FromPeerID: "p", Text: "x", CreatedAt: "2026-12-01T00:00:00Z"}
	if err := s.InsertInboxItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MarkInboxRead(ctx, "inb-1", "ios"); err != nil {
		t.Fatal(err)
	}
	before, _ := s.InboxItem(ctx, "inb-1")
	if changed, err := s.ResolveInboxItem(ctx, "inb-1", "resolved", "p", ""); err != nil || !changed {
		t.Fatalf("resolve = %v %v", changed, err)
	}
	after, _ := s.InboxItem(ctx, "inb-1")
	if after.ReadAt != before.ReadAt || after.ReadSurface != "ios" || after.Resolution != "resolved" {
		t.Fatalf("after = %+v", after)
	}
}
