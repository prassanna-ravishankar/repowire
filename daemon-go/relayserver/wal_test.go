package relayserver

import (
	"os"
	"path/filepath"
	"testing"
)

// TestStateFileIsWAL: both stores put their shared file in WAL mode, which
// Litestream needs to replicate it, and each still sees the other's rows.
func TestStateFileIsWAL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay.db")
	oauth, err := openOAuthStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer oauth.db.Close()
	state, err := openShareStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	var mode string
	if err := state.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("state journal_mode = %q, %v; want wal", mode, err)
	}
	if err := oauth.db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("oauth journal_mode = %q, %v; want wal", mode, err)
	}
	if _, err := state.Exec("INSERT INTO relay_homes (user_id, machine) VALUES ('u', 'desk')"); err != nil {
		t.Fatal(err)
	}
	var machine string
	if err := oauth.db.QueryRow("SELECT machine FROM relay_homes WHERE user_id = 'u'").Scan(&machine); err != nil || machine != "desk" {
		t.Fatalf("other handle reads %q, %v", machine, err)
	}
	info, err := os.Stat(path + "-wal")
	if err != nil {
		t.Fatalf("no WAL file: %v", err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		t.Fatalf("WAL file mode %o, want no group or other access", perm)
	}
}
