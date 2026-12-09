package relayserver

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// pushBindings records which relay user holds each APNs device token, and
// the relay sends a daemon's push only to tokens bound to its own user, so one
// tenant cannot put alerts on another tenant's phone.
//
// Knowing a token proves nothing (Apple treats tokens as identifiers), so a
// registration alone never binds. When a tunneled POST /push/devices
// succeeds, the relay opens a challenge: a background push carrying a random
// nonce, which only the device holding the token receives. The app echoes it
// to POST /push/devices/verify under its own relay key, and the token binds to
// the user that opened the challenge only if that is the verifier's user. A
// later verified registration by another user moves the token: only the
// device's real holder can complete one. With a path the bindings survive
// relay restarts; without one they live in memory and the app's next launch
// re-registers and re-verifies them.
type pushBindings struct {
	mu         sync.Mutex
	owners     map[string]binding
	challenges map[challengeKey]challenge
	db         *sql.DB
}

type binding struct {
	user string
	at   time.Time
	// key is the hash of the relay key that verified the binding, so
	// revoking a paired device drops the tokens it bound (#1143); empty for
	// a binding from before it was recorded.
	key string
}

// challengeKey is per (token, user): one tenant registering a token never
// replaces another tenant's open challenge for it, so it cannot keep the
// device's real holder from verifying.
type challengeKey struct{ token, user string }

type challenge struct {
	nonce   string
	expires time.Time
}

const (
	// maxTokensPerUser bounds one user's bindings; the oldest is dropped first.
	maxTokensPerUser = 20
	// challengeTTL is how long a device has to echo its nonce.
	challengeTTL = 10 * time.Minute
	// maxChallenges bounds open challenges relay-wide, and
	// maxChallengesPerUser bounds one user's share of them; full refuses.
	maxChallenges        = 4096
	maxChallengesPerUser = 20
)

func newPushBindings() *pushBindings {
	return &pushBindings{owners: map[string]binding{}, challenges: map[challengeKey]challenge{}}
}

func openPushBindings(path string) (*pushBindings, error) {
	b := newPushBindings()
	if path == "" {
		return b, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS push_bindings (token TEXT PRIMARY KEY, user_id TEXT NOT NULL, bound_at INTEGER NOT NULL)`); err != nil {
		_ = db.Close()
		return nil, err
	}
	if _, err := db.Exec(`ALTER TABLE push_bindings ADD COLUMN key_hash TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
		_ = db.Close()
		return nil, err
	}
	rows, err := db.Query(`SELECT token, user_id, bound_at, key_hash FROM push_bindings`)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var token, user, key string
		var at int64
		if err := rows.Scan(&token, &user, &at, &key); err != nil {
			_ = db.Close()
			return nil, err
		}
		b.owners[token] = binding{user: user, at: time.Unix(at, 0), key: key}
	}
	b.db = db
	return b, rows.Err()
}

func (b *pushBindings) bind(token, user, key string, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.owners[token] = binding{user: user, at: now, key: key}
	b.persist(`INSERT INTO push_bindings(token, user_id, bound_at, key_hash) VALUES (?, ?, ?, ?)
		ON CONFLICT(token) DO UPDATE SET user_id = excluded.user_id, bound_at = excluded.bound_at, key_hash = excluded.key_hash`, token, user, now.Unix(), key)
	var mine []string
	for t, o := range b.owners {
		if o.user == user {
			mine = append(mine, t)
		}
	}
	for len(mine) > maxTokensPerUser {
		oldest := 0
		for i, t := range mine {
			if b.owners[t].at.Before(b.owners[mine[oldest]].at) {
				oldest = i
			}
		}
		b.dropLocked(mine[oldest])
		mine = append(mine[:oldest], mine[oldest+1:]...)
	}
}

// unbind forgets token only when user owns it.
func (b *pushBindings) unbind(token, user string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.owners[token].user == user {
		b.dropLocked(token)
	}
}

// dropKey forgets every token the key with hash bound, and returns how many.
func (b *pushBindings) dropKey(hash string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for token, o := range b.owners {
		if hash != "" && o.key == hash {
			b.dropLocked(token)
			n++
		}
	}
	return n
}

func (b *pushBindings) owner(token string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.owners[token].user
}

func (b *pushBindings) dropLocked(token string) {
	delete(b.owners, token)
	b.persist(`DELETE FROM push_bindings WHERE token = ?`, token)
}

func (b *pushBindings) persist(query string, args ...any) {
	if b.db == nil {
		return
	}
	if _, err := b.db.Exec(query, args...); err != nil {
		// The in-memory binding still holds; it is lost on the next restart.
		log.Printf("relay APNs: persist token binding: %v", err)
	}
}

// open starts a challenge for token on behalf of user and returns its nonce.
// A newer challenge from the same user for the same token replaces its older
// one; other users' challenges for the token are untouched.
func (b *pushBindings) open(token, user string, now time.Time) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	mine := 0
	for k, c := range b.challenges {
		switch {
		case now.After(c.expires):
			delete(b.challenges, k)
		case k.user == user:
			mine++
		}
	}
	key := challengeKey{token, user}
	if _, exists := b.challenges[key]; !exists && (len(b.challenges) >= maxChallenges || mine >= maxChallengesPerUser) {
		return "", false
	}
	nonce := randomID("pv_", 24)
	b.challenges[key] = challenge{nonce: nonce, expires: now.Add(challengeTTL)}
	return nonce, true
}

// verify binds token to user when user has a live challenge for token and
// nonce matches it. A matched challenge is spent; a mismatch leaves it open.
func (b *pushBindings) verify(token, nonce, user, keyHash string, now time.Time) bool {
	b.mu.Lock()
	key := challengeKey{token, user}
	c, ok := b.challenges[key]
	matched := ok && now.Before(c.expires) && subtle.ConstantTimeCompare([]byte(c.nonce), []byte(nonce)) == 1
	if matched {
		delete(b.challenges, key)
	}
	b.mu.Unlock()
	if matched {
		b.bind(token, user, keyHash, now)
	}
	return matched
}

func (b *pushBindings) close() {
	if b.db != nil {
		_ = b.db.Close()
	}
}

// registration reports the device token a tunneled request registers (POST
// /push/devices) or removes (DELETE /push/devices/{token}), once the daemon
// accepted it.
func registration(method, path string, body []byte, status int) (token, environment string, removed bool) {
	if status < 200 || status >= 300 {
		return "", "", false
	}
	switch {
	case method == http.MethodPost && path == "/push/devices":
		var req struct {
			Token       string `json:"token"`
			Environment string `json:"environment"`
		}
		if json.Unmarshal(body, &req) != nil || !validDeviceToken(normalToken(req.Token)) {
			return "", "", false
		}
		if req.Environment == "" {
			req.Environment = "production"
		}
		return normalToken(req.Token), req.Environment, false
	case method == http.MethodDelete && strings.HasPrefix(path, "/push/devices/"):
		return normalToken(strings.TrimPrefix(path, "/push/devices/")), "", true
	}
	return "", "", false
}

func normalToken(token string) string {
	return strings.ToLower(strings.TrimSpace(token))
}

// validDeviceToken accepts lowercase hex APNs tokens, the same rule the
// daemon's registry applies.
func validDeviceToken(token string) bool {
	if len(token) < 32 || len(token) > 200 {
		return false
	}
	for _, c := range token {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
