package relayserver

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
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
	// changed lists a successor (another tenant) and a retired key, and no
	// key that is valid under its own hash.
	if none, err := reg.changed(ctx); err != nil || len(none) != 0 {
		t.Fatalf("changed before any rotation = %+v, %v; want none", none, err)
	}
	successor := keyRecord{KeyHash: "h4", TenantID: "token-h1", KeyID: "key_4", Origin: keyMinted, CreatedAt: at}
	if _, err := reg.ensure(ctx, successor); err != nil {
		t.Fatal(err)
	}
	expires := at.Add(24 * time.Hour)
	retired := first
	retired.ExpiresAt = &expires
	if err := reg.retire(ctx, retired); err != nil {
		t.Fatal(err)
	}
	if stored, _, _ := reg.lookup(ctx, "h1"); stored.ExpiresAt == nil || !stored.ExpiresAt.Equal(expires) || stored.RevokedAt != nil {
		t.Fatalf("retired record = %+v; want it to expire at %v", stored, expires)
	}
	changed, err := reg.changed(ctx)
	if err != nil || len(changed) != 2 {
		t.Fatalf("changed = %+v, %v; want the successor and the retired key", changed, err)
	}
	if err := reg.retire(ctx, keyRecord{KeyHash: "nope", ExpiresAt: &expires}); !errors.Is(err, errKeyUnknown) {
		t.Fatalf("retire of an unknown key = %v, want errKeyUnknown", err)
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
	key := store.register(httptest.NewRequest(http.MethodPost, "/api/v1/register", nil))
	store.registered.Clear()                                                                          // a later process, which has not seen the key
	store.record(httptest.NewRequest(http.MethodGet, "/ws/relay", nil), secretHash(key.Key), keySeen) // its daemon's first dial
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
	durableStore(t, path).record(httptest.NewRequest(http.MethodGet, "/ws/relay", nil), secretHash(key), keySeen)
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

// A burst of new keys from one address records only up to the per-client
// limit, and every dial still succeeds. A key left out is not cached, so a
// later dial records it once the limit allows.
func TestABurstOfNewKeysRecordsOnlyUpToTheLimit(t *testing.T) {
	s := New("")
	server := httptest.NewServer(s.Handler())
	t.Cleanup(server.Close)
	keys := []string{}
	for i := range 6 {
		key := "rw_burst-key-number-" + strconv.Itoa(i)
		keys = append(keys, key)
		connectDaemonAs(t, server.URL, key, "machine-"+strconv.Itoa(i)) // fails the test if refused
	}
	stored := s.tokens.keys.(*memoryKeys)
	if n := len(stored.byHash); n != 3 {
		t.Fatalf("rows after 6 new keys from one address = %d, want the per-client limit of 3", n)
	}
	s.tokens.keyLimit = newKeyRecordLimit() // the minute has passed
	connectDaemonAs(t, server.URL, keys[5], "machine-5-again")
	if _, ok := stored.byHash[secretHash(keys[5])]; !ok {
		t.Fatal("a key left out by the limit was not recorded on a later dial")
	}
}

// A key already in the store is recorded without spending the limit, so a
// relay restart does not use up the budget on keys it already has.
func TestAStoredKeySpendsNoLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	before := durableStore(t, path)
	dial := httptest.NewRequest(http.MethodGet, "/ws/relay", nil)
	for i := range 3 {
		before.record(dial, secretHash("rw_known-key-"+strconv.Itoa(i)), keySeen)
	}
	after := durableStore(t, path) // a new process: nothing cached, a fresh limit
	for i := range 3 {
		after.record(dial, secretHash("rw_known-key-"+strconv.Itoa(i)), keySeen)
	}
	after.record(dial, secretHash("rw_a-new-key"), keySeen)
	if _, ok := after.registered.Load(secretHash("rw_a-new-key")); !ok {
		t.Fatal("known keys spent the limit: a new key after them was not recorded")
	}
}
