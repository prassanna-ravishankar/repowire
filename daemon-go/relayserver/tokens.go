package relayserver

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type APIKey struct {
	Key    string `json:"api_key"`
	UserID string `json:"user_id"`
	// hash is sha256(Key); ends is when the key stops working (a rotated
	// key's expiry or revocation), nil for a key with neither. origin is
	// the registry's, for a key validate knows (keyDevice matters).
	hash   string
	ends   *time.Time
	origin string
}

// device reports whether k is a paired device's key (#1143).
func (k APIKey) device() bool { return k.origin == keyDevice }

type ShareToken struct {
	ShareID  string `json:"share_id"`
	UserID   string `json:"-"`
	PeerName string `json:"peer_name"`
	// PeerID is the shared peer's identity when the daemon sent one (#652). A
	// peer's name follows its runtime's session name and can change, or pass
	// to another peer, while the link is live; its peer_id cannot. Empty for
	// a share made by a daemon that predates it: the name is then the scope.
	PeerID      string `json:"peer_id,omitempty"`
	Permissions string `json:"permissions"`
	// Machine is the machine that made the share, where its peer runs
	// (rfcs/machines.md); empty for a share made before it was recorded,
	// which goes to the owner's home.
	Machine   string     `json:"machine,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at"`
}

func (t ShareToken) expired(now time.Time) bool {
	return t.ExpiresAt != nil && !now.Before(*t.ExpiresAt)
}

// tokenStore holds share links. With a database (rfcs/relay-deploys.md) they
// survive restarts: every create and revoke commits before it succeeds, and
// every lookup reads the table, so there is no cache to diverge. Without one
// they live in memory, as a relay without a state file always did.
type tokenStore struct {
	mu     sync.Mutex
	shares map[string]ShareToken // memory mode only
	homes  map[string]homeRow    // memory mode only: owner → home machine
	db     *sql.DB               // durable mode when set
	// keys records every key the relay accepts (credential plan 3, step 1);
	// registered holds the hashes already recorded by this process.
	keys       keyRegistry
	registered sync.Map
	keyLimit   *clientLimit // new keys, per client; see record
	keyLog     keyLog       // store failures
	limitLog   keyLog       // keys left for a later dial by keyLimit
	// changedKeys holds the records validate must know (keyRegistry.changed):
	// successors and rotated keys, a handful per rotation. Loaded when the
	// store opens and kept current by rotation, so validate reads no store.
	keysMu      sync.RWMutex
	changedKeys map[string]keyRecord
	rotateMu    sync.Mutex // serializes rotations and revocations
	pairs       *pairings  // device pairing (pairing.go)
}

// errShareStore is a share database failure; callers answer 503 rather than
// treat a share as absent, so a revoked link cannot come back.
var errShareStore = errors.New("share store unavailable")

func newTokenStore() *tokenStore {
	return &tokenStore{shares: map[string]ShareToken{}, homes: map[string]homeRow{}, keys: newMemoryKeys(), keyLimit: newKeyRecordLimit(), changedKeys: map[string]keyRecord{}, pairs: newPairings()}
}

func randomID(prefix string, bytes int) string {
	raw := make([]byte, bytes)
	if _, err := rand.Read(raw); err != nil {
		panic("relay: cryptographic randomness unavailable")
	}
	return prefix + base64.RawURLEncoding.EncodeToString(raw)
}

// Relay keys are bearer capabilities: the entire secret defines the namespace.
// Never let the public registration endpoint choose another user's identity.
func (s *tokenStore) register(r *http.Request) APIKey {
	key := randomID("rw_", 24)
	s.record(r, secretHash(key), keyMinted)
	result, _ := s.validate(key)
	return result
}

func secretHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// validate accepts a well-formed key under its tenant: its own hash's, or
// for a successor the tenant of the key it replaced. A rotated key works
// until its expiry or revocation, then never again.
// validKeyShape: a relay key is rw_ and 10 to 512 characters.
func validKeyShape(key string) bool {
	return strings.HasPrefix(key, "rw_") && len(key) >= 10 && len(key) <= 512
}

func (s *tokenStore) validate(key string) (APIKey, bool) {
	if !validKeyShape(key) {
		return APIKey{}, false
	}
	hash := secretHash(key)
	out := APIKey{Key: key, UserID: "token-" + hash, hash: hash}
	s.keysMu.RLock()
	rec, changed := s.changedKeys[hash]
	s.keysMu.RUnlock()
	if changed {
		if end := rec.ends(); end != nil && !time.Now().Before(*end) {
			return APIKey{}, false
		}
		out.UserID, out.ends, out.origin = rec.TenantID, rec.ends(), rec.Origin
	}
	return out, true
}

// defaultShareTTL is the lifetime of a share made without one. A link used to
// last until revoked, so the share list only grew (#666).
const defaultShareTTL = 30 * 24 * time.Hour

func (s *tokenStore) createShare(userID, peerName, peerID, machine, permissions string, ttl time.Duration) (ShareToken, error) {
	if ttl <= 0 {
		ttl = defaultShareTTL
	}
	now := time.Now().UTC()
	share := ShareToken{ShareID: randomID("sh_", 12), UserID: userID, PeerName: peerName, PeerID: peerID, Machine: machine, Permissions: permissions, CreatedAt: now}
	if ttl > 0 {
		expires := now.Add(ttl)
		share.ExpiresAt = &expires
	}
	if s.db != nil {
		var expires any
		if share.ExpiresAt != nil {
			expires = share.ExpiresAt.UnixNano()
		}
		if _, err := s.db.Exec(`INSERT INTO relay_shares(share_id,user_id,peer_name,peer_id,machine,permissions,created_at,expires_at) VALUES(?,?,?,?,?,?,?,?)`,
			share.ShareID, share.UserID, share.PeerName, share.PeerID, share.Machine, share.Permissions, share.CreatedAt.UnixNano(), expires); err != nil {
			return ShareToken{}, errShareStore
		}
		return share, nil
	}
	s.mu.Lock()
	s.shares[share.ShareID] = share
	s.mu.Unlock()
	return share, nil
}

const shareColumns = `share_id,user_id,peer_name,peer_id,machine,permissions,created_at,expires_at`

func scanShare(row interface{ Scan(...any) error }) (ShareToken, error) {
	var share ShareToken
	var created int64
	var expires sql.NullInt64
	if err := row.Scan(&share.ShareID, &share.UserID, &share.PeerName, &share.PeerID, &share.Machine, &share.Permissions, &created, &expires); err != nil {
		return ShareToken{}, err
	}
	share.CreatedAt = time.Unix(0, created).UTC()
	if expires.Valid {
		at := time.Unix(0, expires.Int64).UTC()
		share.ExpiresAt = &at
	}
	return share, nil
}

// share looks a share up; an expired one is dropped and reported absent.
func (s *tokenStore) share(id string) (ShareToken, bool, error) {
	now := time.Now().UTC()
	if s.db != nil {
		share, err := scanShare(s.db.QueryRow(`SELECT `+shareColumns+` FROM relay_shares WHERE share_id=?`, id))
		if errors.Is(err, sql.ErrNoRows) {
			return ShareToken{}, false, nil
		}
		if err != nil {
			return ShareToken{}, false, errShareStore
		}
		if share.expired(now) {
			if _, err := s.db.Exec(`DELETE FROM relay_shares WHERE share_id=?`, id); err != nil {
				return ShareToken{}, false, errShareStore
			}
			return ShareToken{}, false, nil
		}
		return share, true, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	share, ok := s.shares[id]
	if ok && share.expired(now) {
		delete(s.shares, id)
		return ShareToken{}, false, nil
	}
	return share, ok, nil
}

func (s *tokenStore) listShares(userID string) ([]ShareToken, error) {
	now := time.Now().UTC()
	out := []ShareToken{}
	if s.db != nil {
		if _, err := s.db.Exec(`DELETE FROM relay_shares WHERE expires_at IS NOT NULL AND expires_at<=?`, now.UnixNano()); err != nil {
			return nil, errShareStore
		}
		rows, err := s.db.Query(`SELECT `+shareColumns+` FROM relay_shares WHERE user_id=? ORDER BY created_at`, userID)
		if err != nil {
			return nil, errShareStore
		}
		defer rows.Close()
		for rows.Next() {
			share, err := scanShare(rows)
			if err != nil {
				return nil, errShareStore
			}
			out = append(out, share)
		}
		if rows.Err() != nil {
			return nil, errShareStore
		}
		return out, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, share := range s.shares {
		if share.expired(now) {
			delete(s.shares, id)
			continue
		}
		if share.UserID == userID {
			out = append(out, share)
		}
	}
	return out, nil
}

// revokeShare removes a share; it commits before reporting success.
func (s *tokenStore) revokeShare(id string) (bool, error) {
	if s.db != nil {
		res, err := s.db.Exec(`DELETE FROM relay_shares WHERE share_id=?`, id)
		if err != nil {
			return false, errShareStore
		}
		n, err := res.RowsAffected()
		if err != nil {
			return false, errShareStore
		}
		return n > 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.shares[id]; !ok {
		return false, nil
	}
	delete(s.shares, id)
	return true, nil
}

// openShareStore makes shares durable in the SQLite file at path, in their
// own table (shares may never expire, unlike OAuth records). It fails when
// the table cannot be created or read, so a relay never starts with its
// shares silently gone.
func openShareStore(path string) (*sql.DB, error) {
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, q := range []string{
		"PRAGMA journal_mode=WAL", // see openOAuthStore
		"PRAGMA busy_timeout=5000",
		`CREATE TABLE IF NOT EXISTS relay_shares (share_id TEXT PRIMARY KEY, user_id TEXT NOT NULL, peer_name TEXT NOT NULL, peer_id TEXT NOT NULL DEFAULT '', permissions TEXT NOT NULL, created_at INTEGER NOT NULL, expires_at INTEGER)`,
		"CREATE INDEX IF NOT EXISTS relay_shares_user ON relay_shares(user_id)",
		// Each owner's home machine (rfcs/machines.md): the relay's one
		// stored fact about machines.
		"CREATE TABLE IF NOT EXISTS relay_homes (user_id TEXT PRIMARY KEY, machine TEXT NOT NULL, install TEXT NOT NULL DEFAULT '', seen_at INTEGER NOT NULL DEFAULT 0)",
		// Every relay key the relay has accepted, by hash (keys.go).
		keysTable,
		"SELECT count(*) FROM relay_shares",
	} {
		if _, err := db.Exec(q); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	// Columns added to tables that may predate them: the machine a share
	// was made on (rfcs/machines.md), a device key's label (#1143).
	for _, q := range []string{
		"ALTER TABLE relay_shares ADD COLUMN machine TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE relay_keys ADD COLUMN label TEXT NOT NULL DEFAULT ''",
	} {
		if _, err := db.Exec(q); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			_ = db.Close()
			return nil, err
		}
	}
	if _, err := db.Exec(pairingsTable); err != nil {
		_ = db.Close()
		return nil, err
	}
	if path != ":memory:" {
		_ = os.Chmod(path, 0o600)
	}
	return db, nil
}

// address is how the relay names the shared peer to the daemon: its peer_id
// when known, else the name the share was made with.
func (t ShareToken) address() string {
	if t.PeerID != "" {
		return t.PeerID
	}
	return t.PeerName
}

// shows decides what a share viewer sees: events about the shared peer. The
// human's inbox, and the conversation signals about it (#740), are never part
// of a shared session. With a peer_id the match is
// on the peer_id fields only, so a rename keeps the stream and a peer that
// later takes the old name never shows up in it. Name fields and a runtime
// session_id are not identities: either can equal the shared id by chance.
// Without a peer_id the match is by name, as before.
func (t ShareToken) shows(event map[string]any) bool {
	switch typ := stringValue(event["type"]); {
	case strings.HasPrefix(typ, "inbox_"), typ == "conversation_item", typ == "activity_item", typ == "runtime_activity":
		return false
	}
	keys, want := []string{"peer", "peer_name", "from", "from_peer", "to", "to_peer", "display_name"}, t.PeerName
	if t.PeerID != "" {
		keys, want = []string{"peer_id", "from_peer_id", "to_peer_id"}, t.PeerID
	}
	for _, key := range keys {
		if stringValue(event[key]) == want {
			return true
		}
	}
	return false
}
