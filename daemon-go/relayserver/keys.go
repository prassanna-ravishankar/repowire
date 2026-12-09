package relayserver

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// keyRecord is one relay key the relay has accepted, by the SHA-256 of the
// key. The raw key is never stored.
type keyRecord struct {
	KeyHash  string
	TenantID string // "token-"+KeyHash for a key minted or seen so far
	KeyID    string // the key's public id, for shares and grants to name
	// Origin is "minted" for a key register made, "seen" for one the relay
	// first met in use: keys from before the registry, or chosen by hand.
	Origin string
	// Label names a device key to its owner (the device's name); empty
	// for every other key.
	Label     string
	CreatedAt time.Time
	ExpiresAt *time.Time
	RevokedAt *time.Time
}

const (
	keyMinted = "minted"
	keySeen   = "seen"
	// keyDevice is a key the relay minted for a paired device (#1143): a
	// client of its owner's tenant, never a daemon, and never one that
	// rotates the tenant's key or pairs another device.
	keyDevice = "device"
)

// keyRegistry stores keyRecords. It is the relay's one view of key storage,
// so a store other than SQLite (Durable Objects) plugs in here alone.
type keyRegistry interface {
	// lookup returns the stored record of a key hash, if any.
	lookup(ctx context.Context, hash string) (keyRecord, bool, error)
	// ensure stores rec unless its hash is stored already, and returns the
	// stored record either way: the first record of a key wins.
	ensure(ctx context.Context, rec keyRecord) (keyRecord, error)
	// retire stores rec's ExpiresAt and RevokedAt on the stored record of
	// its hash, which must exist.
	retire(ctx context.Context, rec keyRecord) error
	// changed lists the records validate has to know about: a key whose
	// tenant is not its own hash's (a successor), or that has an expiry or
	// a revocation. Every other key is valid under its own hash.
	changed(ctx context.Context) ([]keyRecord, error)
}

// ends is when a key stops working: its revocation or its expiry,
// whichever comes first; nil while it has neither.
func (k keyRecord) ends() *time.Time {
	switch {
	case k.RevokedAt == nil:
		return k.ExpiresAt
	case k.ExpiresAt == nil || k.RevokedAt.Before(*k.ExpiresAt):
		return k.RevokedAt
	}
	return k.ExpiresAt
}

// isChanged reports whether validate has to know k (see changed).
func (k keyRecord) isChanged() bool {
	return k.TenantID != "token-"+k.KeyHash || k.ExpiresAt != nil || k.RevokedAt != nil
}

// errKeyIDTaken is a new key whose key_id another key holds.
var errKeyIDTaken = errors.New("key id taken")

// memoryKeys is the registry of a relay without a state file.
type memoryKeys struct {
	mu     sync.Mutex
	byHash map[string]keyRecord
	ids    map[string]bool
}

func newMemoryKeys() *memoryKeys {
	return &memoryKeys{byHash: map[string]keyRecord{}, ids: map[string]bool{}}
}

func (m *memoryKeys) lookup(_ context.Context, hash string) (keyRecord, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.byHash[hash]
	return rec, ok, nil
}

func (m *memoryKeys) ensure(_ context.Context, rec keyRecord) (keyRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if stored, ok := m.byHash[rec.KeyHash]; ok {
		return stored, nil
	}
	if m.ids[rec.KeyID] {
		return keyRecord{}, errKeyIDTaken
	}
	m.byHash[rec.KeyHash], m.ids[rec.KeyID] = rec, true
	return rec, nil
}

func (m *memoryKeys) retire(_ context.Context, rec keyRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	stored, ok := m.byHash[rec.KeyHash]
	if !ok {
		return errKeyUnknown
	}
	stored.ExpiresAt, stored.RevokedAt = rec.ExpiresAt, rec.RevokedAt
	m.byHash[rec.KeyHash] = stored
	return nil
}

func (m *memoryKeys) changed(context.Context) ([]keyRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []keyRecord
	for _, rec := range m.byHash {
		if rec.isChanged() {
			out = append(out, rec)
		}
	}
	return out, nil
}

// errKeyUnknown is a retire of a key the registry has no record of.
var errKeyUnknown = errors.New("key not recorded")

// sqliteKeys is the registry in the relay's state file, table relay_keys.
type sqliteKeys struct{ db *sql.DB }

const keysTable = `CREATE TABLE IF NOT EXISTS relay_keys (key_hash TEXT PRIMARY KEY, tenant_id TEXT NOT NULL, key_id TEXT NOT NULL UNIQUE, origin TEXT NOT NULL, created_at INTEGER NOT NULL, expires_at INTEGER, revoked_at INTEGER)`

const keyColumns = `key_hash,tenant_id,key_id,origin,label,created_at,expires_at,revoked_at`

func scanKey(row interface{ Scan(...any) error }) (keyRecord, error) {
	var rec keyRecord
	var created int64
	var expires, revoked sql.NullInt64
	if err := row.Scan(&rec.KeyHash, &rec.TenantID, &rec.KeyID, &rec.Origin, &rec.Label, &created, &expires, &revoked); err != nil {
		return keyRecord{}, err
	}
	rec.CreatedAt = time.Unix(0, created).UTC()
	rec.ExpiresAt, rec.RevokedAt = timeOf(expires), timeOf(revoked)
	return rec, nil
}

func (k sqliteKeys) lookup(ctx context.Context, hash string) (keyRecord, bool, error) {
	stored, err := scanKey(k.db.QueryRowContext(ctx, `SELECT `+keyColumns+` FROM relay_keys WHERE key_hash=?`, hash))
	if errors.Is(err, sql.ErrNoRows) {
		return keyRecord{}, false, nil
	}
	if err != nil {
		return keyRecord{}, false, err
	}
	return stored, true, nil
}

func (k sqliteKeys) ensure(ctx context.Context, rec keyRecord) (keyRecord, error) {
	if _, err := k.db.ExecContext(ctx, `INSERT INTO relay_keys(`+keyColumns+`) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(key_hash) DO NOTHING`,
		rec.KeyHash, rec.TenantID, rec.KeyID, rec.Origin, rec.Label, rec.CreatedAt.UnixNano(), nanos(rec.ExpiresAt), nanos(rec.RevokedAt)); err != nil {
		return keyRecord{}, err
	}
	stored, ok, err := k.lookup(ctx, rec.KeyHash)
	if err == nil && !ok {
		err = sql.ErrNoRows
	}
	return stored, err
}

func (k sqliteKeys) retire(ctx context.Context, rec keyRecord) error {
	res, err := k.db.ExecContext(ctx, `UPDATE relay_keys SET expires_at=?, revoked_at=? WHERE key_hash=?`, nanos(rec.ExpiresAt), nanos(rec.RevokedAt), rec.KeyHash)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(errKeyUnknown, err)
	}
	return nil
}

func (k sqliteKeys) changed(ctx context.Context) ([]keyRecord, error) {
	rows, err := k.db.QueryContext(ctx, `SELECT `+keyColumns+` FROM relay_keys WHERE tenant_id <> 'token-' || key_hash OR expires_at IS NOT NULL OR revoked_at IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []keyRecord
	for rows.Next() {
		rec, err := scanKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func nanos(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UnixNano()
}

func timeOf(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := time.Unix(0, v.Int64).UTC()
	return &t
}

// keyRegistryTimeout bounds one registry write; validate has no request
// context, and a key is recorded once.
const keyRegistryTimeout = 2 * time.Second

// keyLog is the registry's failure log, at most once a minute.
type keyLog struct{ last atomic.Int64 }

func (l *keyLog) printf(format string, args ...any) {
	now := time.Now().UnixNano()
	if last := l.last.Load(); now-last < int64(time.Minute) || !l.last.CompareAndSwap(last, now) {
		return
	}
	log.Printf(format, args...)
}

// record registers a key a daemon dialled with, or that register made, once
// per process: after its first success the hash is in registered and no
// store call follows. A key already stored costs one lookup. Only a key new
// to the store spends the client's keyLimit: each such key adds a row, and
// any well-formed key can dial or be registered, so rows would otherwise
// grow as fast as anyone sends keys. Over the limit, or when the store
// fails, nothing changes for the caller (the registry records keys; it does
// not decide which are accepted), the relay logs it at most once a minute,
// and a later dial records the key.
func (s *tokenStore) record(r *http.Request, hash, origin string) {
	if _, ok := s.registered.Load(hash); ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), keyRegistryTimeout)
	defer cancel()
	_, known, err := s.keys.lookup(ctx, hash)
	if err != nil {
		s.keyLog.printf("relay: key registry: %v", err)
		return
	}
	if !known {
		if !s.keyLimit.allow(r) {
			s.limitLog.printf("relay: key registry: new-key limit reached; such keys are recorded on a later dial")
			return
		}
		rec := keyRecord{KeyHash: hash, TenantID: "token-" + hash, KeyID: randomID("key_", 12), Origin: origin, CreatedAt: time.Now().UTC()}
		if _, err := s.keys.ensure(ctx, rec); err != nil {
			s.keyLog.printf("relay: key registry: %v", err)
			return
		}
	}
	s.registered.Store(hash, struct{}{})
}
