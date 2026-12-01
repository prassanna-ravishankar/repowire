package state

import (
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
