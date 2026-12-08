package relayserver

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func durableStore(t *testing.T, path string) *tokenStore {
	t.Helper()
	db, err := openShareStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &tokenStore{shares: map[string]ShareToken{}, db: db, keys: sqliteKeys{db}, keyLimit: newKeyRecordLimit()}
}

// TestSharesSurviveARestart: a share made before a restart opens after it,
// with its identity, peer and permissions; a revoked one stays revoked.
func TestSharesSurviveARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	before := durableStore(t, path)
	kept, err := before.createShare("user-a", "worker", "repow-1-w", "", "rw", 0)
	if err != nil {
		t.Fatal(err)
	}
	revoked, _ := before.createShare("user-a", "worker", "", "", "ro", time.Hour)
	if ok, err := before.revokeShare(revoked.ShareID); !ok || err != nil {
		t.Fatalf("revoke: %v %v", ok, err)
	}

	after := durableStore(t, path) // a new process on the same file
	got, ok, err := after.share(kept.ShareID)
	if err != nil || !ok {
		t.Fatalf("kept share after restart: %v %v", ok, err)
	}
	if got.UserID != "user-a" || got.PeerName != "worker" || got.PeerID != "repow-1-w" || got.Permissions != "rw" || got.ExpiresAt == nil || !got.ExpiresAt.Equal(*kept.ExpiresAt) || !got.CreatedAt.Equal(kept.CreatedAt) {
		t.Fatalf("share after restart = %+v, want %+v", got, kept)
	}
	if _, ok, _ := after.share(revoked.ShareID); ok {
		t.Fatal("a revoked share came back after a restart")
	}
	list, err := after.listShares("user-a")
	if err != nil || len(list) != 1 || list[0].ShareID != kept.ShareID {
		t.Fatalf("list after restart = %v, %v", list, err)
	}
	if other, _ := after.listShares("user-b"); len(other) != 0 {
		t.Fatalf("another user sees %v", other)
	}
}

func TestDurableSharesExpireOnLookupAndList(t *testing.T) {
	store := durableStore(t, filepath.Join(t.TempDir(), "state.db"))
	a, _ := store.createShare("u", "w", "", "", "ro", time.Nanosecond)
	b, _ := store.createShare("u", "w", "", "", "ro", time.Nanosecond)
	time.Sleep(2 * time.Millisecond)
	if _, ok, err := store.share(a.ShareID); ok || err != nil {
		t.Fatalf("expired share on lookup: %v %v", ok, err)
	}
	if list, err := store.listShares("u"); err != nil || len(list) != 0 {
		t.Fatalf("expired shares on list: %v %v", list, err)
	}
	var n int
	_ = store.db.QueryRow(`SELECT count(*) FROM relay_shares WHERE share_id IN (?,?)`, a.ShareID, b.ShareID).Scan(&n)
	if n != 0 {
		t.Fatalf("%d expired rows left", n)
	}
}

// TestShareStoreFailuresAreErrors: a broken store fails create, lookup, list
// and revoke, so a revoked link is never reported gone-but-fine or back.
func TestShareStoreFailuresAreErrors(t *testing.T) {
	store := durableStore(t, filepath.Join(t.TempDir(), "state.db"))
	share, _ := store.createShare("u", "w", "", "", "ro", 0)
	store.db.Close()
	if _, err := store.createShare("u", "w", "", "", "ro", 0); err == nil {
		t.Error("create on a closed store succeeded")
	}
	if _, _, err := store.share(share.ShareID); err == nil {
		t.Error("lookup on a closed store succeeded")
	}
	if _, err := store.listShares("u"); err == nil {
		t.Error("list on a closed store succeeded")
	}
	if _, err := store.revokeShare(share.ShareID); err == nil {
		t.Error("revoke on a closed store succeeded")
	}
}

func TestAnUnreadableShareStoreFailsStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	if err := os.WriteFile(path, []byte("this is not a sqlite database, just text that fills a header"), 0o600); err != nil {
		t.Fatal(err)
	}
	if db, err := openShareStore(path); err == nil {
		db.Close()
		t.Fatal("opened a corrupt share store")
	}
}

// TestAShareWithoutATTLExpiresAfterTheDefault (#666): a link made without a
// lifetime expires after defaultShareTTL, in memory and durably, so the share
// list cannot only grow. An explicit TTL is kept.
func TestAShareWithoutATTLExpiresAfterTheDefault(t *testing.T) {
	for name, store := range map[string]*tokenStore{
		"memory":  {shares: map[string]ShareToken{}},
		"durable": durableStore(t, filepath.Join(t.TempDir(), "state.db")),
	} {
		share, err := store.createShare("u", "w", "", "", "ro", 0)
		if err != nil {
			t.Fatal(err)
		}
		if share.ExpiresAt == nil || share.ExpiresAt.Sub(share.CreatedAt) != defaultShareTTL {
			t.Fatalf("%s: a share without a TTL expires at %v", name, share.ExpiresAt)
		}
		hour, _ := store.createShare("u", "w", "", "", "ro", time.Hour)
		if hour.ExpiresAt.Sub(hour.CreatedAt) != time.Hour {
			t.Fatalf("%s: an explicit TTL became %v", name, hour.ExpiresAt.Sub(hour.CreatedAt))
		}
	}
}
