package relayserver

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// testKeyRegistry is the contract every keyRegistry meets, whatever stores
// it: the first record of a key wins, and key ids are unique.
func testKeyRegistry(t *testing.T, reg keyRegistry) {
	t.Helper()
	ctx := context.Background()
	at := time.Unix(1_800_000_000, 0).UTC()
	first := keyRecord{KeyHash: "h1", TenantID: "token-h1", KeyID: "key_1", Origin: keyMinted, CreatedAt: at}
	got, err := reg.ensure(ctx, first)
	if err != nil || got != first {
		t.Fatalf("first ensure = %+v, %v; want %+v", got, err, first)
	}
	again, err := reg.ensure(ctx, keyRecord{KeyHash: "h1", TenantID: "token-other", KeyID: "key_2", Origin: keySeen, CreatedAt: at.Add(time.Hour)})
	if err != nil || again != first {
		t.Fatalf("second ensure of a stored key = %+v, %v; want the first record %+v", again, err, first)
	}
	other := keyRecord{KeyHash: "h2", TenantID: "token-h2", KeyID: "key_2", Origin: keySeen, CreatedAt: at}
	if got, err := reg.ensure(ctx, other); err != nil || got != other {
		t.Fatalf("another key = %+v, %v; want its own record", got, err)
	}
	if _, err := reg.ensure(ctx, keyRecord{KeyHash: "h3", TenantID: "token-h3", KeyID: "key_1", Origin: keySeen, CreatedAt: at}); err == nil {
		t.Fatal("a new key took a key id another key holds")
	}
}

func TestKeyRegistryContract(t *testing.T) {
	t.Run("memory", func(t *testing.T) { testKeyRegistry(t, newMemoryKeys()) })
	t.Run("sqlite", func(t *testing.T) {
		db, err := openShareStore(filepath.Join(t.TempDir(), "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		testKeyRegistry(t, sqliteKeys{db})
	})
}

// countingKeys counts ensure calls and can fail them.
type countingKeys struct {
	keyRegistry
	calls atomic.Int32
	fail  atomic.Bool
}

func (c *countingKeys) ensure(ctx context.Context, rec keyRecord) (keyRecord, error) {
	c.calls.Add(1)
	if c.fail.Load() {
		return keyRecord{}, errors.New("store down")
	}
	return c.keyRegistry.ensure(ctx, rec)
}

// relayWithCountingKeys is a relay whose key registry counts its calls.
func relayWithCountingKeys(t *testing.T) (*httptest.Server, *Server, *countingKeys) {
	t.Helper()
	s := New("")
	counting := &countingKeys{keyRegistry: s.tokens.keys}
	s.tokens.keys = counting
	server := httptest.NewServer(s.Handler())
	t.Cleanup(server.Close)
	return server, s, counting
}

// A daemon's dial records its key as seen, under the tenant it always had,
// once: later dials make no store call. Other routes accept any well-formed
// key and record nothing, so they cannot grow the table.
func TestADaemonDialRecordsItsKeyOnce(t *testing.T) {
	server, s, counting := relayWithCountingKeys(t)
	const key = "rw_legacy-key-with-entropy"
	connectDaemonAs(t, server.URL, key, "laptop")
	connectDaemonAs(t, server.URL, key, "desktop")
	if n := counting.calls.Load(); n != 1 {
		t.Fatalf("store calls for one key over two dials = %d, want 1", n)
	}
	rec, _ := counting.keyRegistry.ensure(context.Background(), keyRecord{KeyHash: secretHash(key)})
	if rec.Origin != keySeen || rec.TenantID != "token-"+secretHash(key) || !strings.HasPrefix(rec.KeyID, "key_") {
		t.Fatalf("record = %+v, want a seen key under its tenant", rec)
	}
	if s.daemon("token-"+secretHash(key), "laptop") == nil {
		t.Fatal("the daemon is not under its key's tenant")
	}
	req, _ := http.NewRequest(http.MethodGet, server.URL+"/api/v1/daemons", nil)
	req.Header.Set("X-API-Key", "rw_some-other-well-formed-key")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || counting.calls.Load() != 1 {
		t.Fatalf("an API call: status %d, store calls %d; want 200 and no record", resp.StatusCode, counting.calls.Load())
	}
}

// A key from register is minted, and stays minted when its daemon dials.
func TestARegisteredKeyIsMinted(t *testing.T) {
	store := durableStore(t, filepath.Join(t.TempDir(), "state.db"))
	key := store.register("")
	store.registered.Clear()                   // a later process, which has not seen the key
	store.record(secretHash(key.Key), keySeen) // its daemon's first dial
	var origin string
	if err := store.db.QueryRow(`SELECT origin FROM relay_keys WHERE key_hash=?`, secretHash(key.Key)).Scan(&origin); err != nil || origin != keyMinted {
		t.Fatalf("origin = %q, %v; want minted", origin, err)
	}
}

// A registry that fails changes nothing the daemon sees: it connects under
// its tenant, and its key is recorded on a dial once the store is back.
func TestAFailingRegistryStillLetsTheDaemonIn(t *testing.T) {
	server, _, counting := relayWithCountingKeys(t)
	counting.fail.Store(true)
	const key = "rw_key-while-the-store-is-down"
	connectDaemonAs(t, server.URL, key, "laptop")
	counting.fail.Store(false)
	connectDaemonAs(t, server.URL, key, "desktop")
	connectDaemonAs(t, server.URL, key, "tablet")
	if n := counting.calls.Load(); n != 2 {
		t.Fatalf("store calls = %d, want 2: a failed record is retried, then cached", n)
	}
}

// Keys survive a restart, and the table holds no raw key.
func TestKeysSurviveARestartByHashOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	const key = "rw_durable-key-with-entropy"
	durableStore(t, path).record(secretHash(key), keySeen)
	after := durableStore(t, path)
	var n int
	var row string
	if err := after.db.QueryRow(`SELECT count(*), group_concat(key_hash||tenant_id||key_id||origin||created_at) FROM relay_keys`).Scan(&n, &row); err != nil {
		t.Fatal(err)
	}
	if n != 1 || !strings.Contains(row, secretHash(key)) {
		t.Fatalf("relay_keys after a restart: %d rows (%q), want the key's one row", n, row)
	}
	if strings.Contains(row, key) || strings.Contains(row, strings.TrimPrefix(key, "rw_")) {
		t.Fatal("relay_keys holds the raw key")
	}
}
