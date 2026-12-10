package relayserver

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"
)

// Key rotation (credential plan 3, step 2). A daemon rotates its own key:
// the relay mints a successor under the same tenant, so namespaces, shares
// the caller keeps, homes and push bindings stay where they are, and the old
// key keeps working for keyOverlap so the tenant's other daemons, the phone
// and the dashboard can move over. Ending the overlap early revokes it.

// keyOverlap is how long a rotated key keeps working beside its successor
// when the rotation names no overlap, and the longest one it may name.
var keyOverlap = 24 * time.Hour // a var so tests can shorten it

// overlapFor is the overlap a rotation asked for in overlap_seconds: absent,
// keyOverlap (a client before the field); otherwise 1s to keyOverlap.
func overlapFor(seconds *int64) (time.Duration, bool) {
	if seconds == nil {
		return keyOverlap, true
	}
	// Bounded before the multiply: a huge value would wrap time.Duration to
	// any value, a past expiry or a short one that passes the cap.
	if *seconds < 1 || *seconds > int64(keyOverlap/time.Second) {
		return 0, false
	}
	return time.Duration(*seconds) * time.Second, true
}

var (
	// errKeyRotated is a rotation, or an end of overlap, asked for with a
	// key that was itself rotated: only its successor may do either.
	errKeyRotated = errors.New("this key was rotated; use its successor")
	// errRotateLimit is a rotation over the new-key limit: each one adds rows.
	errRotateLimit = errors.New("too many new keys from this client; try again in a minute")
	// errNoStateFile is a rotation on a relay that keeps no state file: a
	// restart would forget it, the old key would work again and the
	// successor would start a new, empty tenant.
	errNoStateFile = errors.New("this relay keeps no state file (REPOWIRE_RELAY_STATE_DB), so it cannot rotate keys")
)

// loadChangedKeys reads the records validate must know from the registry.
// A relay that cannot read them must not start, or rotated keys would work
// again.
func (s *tokenStore) loadChangedKeys(ctx context.Context) error {
	records, err := s.keys.changed(ctx)
	if err != nil {
		return err
	}
	loaded := make(map[string]keyRecord, len(records))
	for _, rec := range records {
		loaded[rec.KeyHash] = rec
	}
	s.keysMu.Lock()
	s.changedKeys = loaded
	s.keysMu.Unlock()
	return nil
}

func (s *tokenStore) noteChanged(records ...keyRecord) {
	s.keysMu.Lock()
	defer s.keysMu.Unlock()
	for _, rec := range records {
		s.changedKeys[rec.KeyHash] = rec
	}
}

// rotate mints a successor for caller under caller's tenant and sets the
// caller to expire after overlap. The caller is recorded first: the
// registry records keys only at a daemon's dial, under a limit, so it may
// have no row yet. Every write lands before the successor is returned; a
// failure leaves the caller as it was (a successor minted but never
// returned is a row no one holds).
func (s *tokenStore) rotate(r *http.Request, caller APIKey, overlap time.Duration) (APIKey, keyRecord, error) {
	if caller.ends != nil {
		return APIKey{}, keyRecord{}, errKeyRotated
	}
	if s.db == nil {
		return APIKey{}, keyRecord{}, errNoStateFile
	}
	if !s.keyLimit.allow(r) {
		return APIKey{}, keyRecord{}, errRotateLimit
	}
	// One rotation at a time, so two at once cannot both mint a successor.
	s.rotateMu.Lock()
	defer s.rotateMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), keyRegistryTimeout)
	defer cancel()
	now := time.Now().UTC()
	old, err := s.keys.ensure(ctx, keyRecord{KeyHash: caller.hash, TenantID: caller.UserID, KeyID: randomID("key_", 12), Origin: keySeen, CreatedAt: now})
	if err != nil {
		return APIKey{}, keyRecord{}, err
	}
	if old.ends() != nil {
		// Rotated by an earlier request since this one was validated.
		return APIKey{}, keyRecord{}, errKeyRotated
	}
	key := randomID("rw_", 24)
	next, err := s.keys.ensure(ctx, keyRecord{KeyHash: secretHash(key), TenantID: old.TenantID, KeyID: randomID("key_", 12), Origin: keyMinted, CreatedAt: now})
	if err != nil {
		return APIKey{}, keyRecord{}, err
	}
	expires := now.Add(overlap)
	old.ExpiresAt = &expires
	if err := s.keys.retire(ctx, old); err != nil {
		return APIKey{}, keyRecord{}, err
	}
	s.noteChanged(old, next)
	s.registered.Store(old.KeyHash, struct{}{})
	s.registered.Store(next.KeyHash, struct{}{})
	successor, _ := s.validate(key)
	return successor, old, nil
}

// revokePrevious ends the overlap of every key of caller's tenant that was
// rotated and still works: `rotate-key --now`, once the daemon has saved
// its successor. It returns the records it revoked.
func (s *tokenStore) revokePrevious(ctx context.Context, caller APIKey) ([]keyRecord, error) {
	if caller.ends != nil {
		return nil, errKeyRotated
	}
	s.rotateMu.Lock()
	defer s.rotateMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, keyRegistryTimeout)
	defer cancel()
	now := time.Now().UTC()
	s.keysMu.RLock()
	var live []keyRecord
	for _, rec := range s.changedKeys {
		if rec.TenantID == caller.UserID && rec.KeyHash != caller.hash && rec.RevokedAt == nil && rec.ExpiresAt != nil && now.Before(*rec.ExpiresAt) {
			live = append(live, rec)
		}
	}
	s.keysMu.RUnlock()
	var revoked []keyRecord
	for _, rec := range live {
		rec.RevokedAt = &now
		if err := s.keys.retire(ctx, rec); err != nil {
			return revoked, err
		}
		s.noteChanged(rec)
		revoked = append(revoked, rec)
	}
	return revoked, nil
}

// revokeShares removes every share of userID; it commits before reporting.
func (s *tokenStore) revokeShares(userID string) (int, error) {
	if s.db != nil {
		res, err := s.db.Exec(`DELETE FROM relay_shares WHERE user_id=?`, userID)
		if err != nil {
			return 0, errShareStore
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, errShareStore
		}
		return int(n), nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for id, share := range s.shares {
		if share.UserID == userID {
			delete(s.shares, id)
			n++
		}
	}
	return n, nil
}

// revokeGrants revokes every OAuth grant of userID, so remote MCP clients
// consent again. Zero when the relay has no OAuth.
func (s *Server) revokeGrants(userID string) (int, error) {
	if s.oauth == nil {
		return 0, nil
	}
	n := 0
	err := s.oauth.store.update(func(d *oauthData) error {
		for _, g := range d.Grants.list(userID) {
			if g.UserID == userID && !g.Revoked {
				g.Revoked = true
				d.Grants.put(g.ID, g)
				n++
			}
		}
		return nil
	})
	return n, err
}

// keyUses are the long-lived uses of each key, by its hash: daemon
// connections and event streams. A key's end cuts them at that moment, not
// at their next request, which a daemon's connection never makes.
type keyUses struct {
	mu     sync.Mutex
	byHash map[string]map[*keyUse]struct{}
}

type keyUse struct {
	end   context.CancelFunc
	timer *time.Timer
}

func newKeyUses() *keyUses { return &keyUses{byHash: map[string]map[*keyUse]struct{}{}} }

// hold returns a context that ends with ctx or with key, and the release
// to call when the use is over.
func (u *keyUses) hold(ctx context.Context, key APIKey) (context.Context, func()) {
	ctx, end := context.WithCancel(ctx)
	use := &keyUse{end: end}
	u.mu.Lock()
	if u.byHash[key.hash] == nil {
		u.byHash[key.hash] = map[*keyUse]struct{}{}
	}
	u.byHash[key.hash][use] = struct{}{}
	if key.ends != nil {
		use.arm(*key.ends)
	}
	u.mu.Unlock()
	return ctx, func() {
		u.mu.Lock()
		delete(u.byHash[key.hash], use)
		if len(u.byHash[key.hash]) == 0 {
			delete(u.byHash, key.hash)
		}
		if use.timer != nil {
			use.timer.Stop()
		}
		u.mu.Unlock()
		end()
	}
}

// active reports whether hash has a live use (a stream or a connection).
func (u *keyUses) active(hash string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.byHash[hash]) > 0
}

// endAt ends every use of hash at at: now if it has passed.
func (u *keyUses) endAt(hash string, at time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for use := range u.byHash[hash] {
		use.arm(at)
	}
}

func (k *keyUse) arm(at time.Time) {
	if k.timer != nil {
		k.timer.Stop()
	}
	k.timer = time.AfterFunc(time.Until(at), k.end)
}

// rotateKey is POST /api/v1/keys/rotate, authenticated with the key to
// rotate in a header (never the dashboard cookie: a page must not rotate a
// key). Unless keep_shares, the tenant's shares and OAuth grants are revoked
// once the successor is stored: whoever held the old key may have made them,
// and a rotation refused (the limit, a race, the store) must leave them as
// they were. The response carries the successor once, and when the old key
// stops working. A revocation that fails after the rotation is reported in
// revoke_error with the key, never instead of it: the key is in no other
// place, and the old one is ending.
func (s *Server) rotateKey(w http.ResponseWriter, r *http.Request) {
	key, ok := s.ownerKey(w, r)
	if !ok {
		return
	}
	var req struct {
		KeepShares     bool   `json:"keep_shares"`
		OverlapSeconds *int64 `json:"overlap_seconds"`
		// RevokeDevices also revokes every paired device; by default they
		// keep working, since a rotation is about the computer's key.
		RevokeDevices bool `json:"revoke_devices"`
	}
	if r.ContentLength != 0 && decodeJSON(r, &req) != nil {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	overlap, ok := overlapFor(req.OverlapSeconds)
	if !ok {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("overlap_seconds must be 1 to %d", int64(keyOverlap/time.Second)))
		return
	}
	next, old, err := s.tokens.rotate(r, key, overlap)
	switch {
	case errors.Is(err, errKeyRotated):
		writeError(w, http.StatusConflict, err.Error())
		return
	case errors.Is(err, errRotateLimit):
		writeError(w, http.StatusTooManyRequests, err.Error())
		return
	case errors.Is(err, errNoStateFile):
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	case err != nil:
		log.Printf("relay: key rotation: %v", err)
		writeError(w, http.StatusServiceUnavailable, "key registry unavailable; the key was not rotated")
		return
	}
	s.keyUses.endAt(old.KeyHash, *old.ExpiresAt)
	log.Printf("relay: key %s rotated for %s; it expires %s", old.KeyID, key.UserID, old.ExpiresAt.Format(time.RFC3339))
	out := map[string]any{"api_key": next.Key, "previous_expires_at": old.ExpiresAt.Format(time.RFC3339), "shares_revoked": 0, "grants_revoked": 0, "devices_revoked": 0}
	if req.RevokeDevices {
		revoked, err := s.tokens.revokeDevices(r.Context(), key.UserID, "")
		s.endDevices(revoked)
		out["devices_revoked"] = len(revoked)
		if err != nil {
			log.Printf("relay: key rotation: revoking devices for %s: %v", shortTenant(key.UserID), err)
			out["device_revoke_error"] = "the key was rotated, but not every paired device was revoked: run `repowire relay devices` to see which remain"
		}
	}
	// The paired devices that still work: a rotation leaves them unless asked.
	out["devices"] = s.deviceViews(key.UserID)
	if !req.KeepShares {
		shares, err := s.tokens.revokeShares(key.UserID)
		grants := 0
		if err == nil {
			grants, err = s.revokeGrants(key.UserID)
		}
		out["shares_revoked"], out["grants_revoked"] = shares, grants
		if err != nil {
			log.Printf("relay: key rotation: revoking shares and grants for %s: %v", key.UserID, err)
			out["revoke_error"] = "the key was rotated, but its shares and OAuth grants were not all revoked: rotate the new key to revoke them"
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// revokePreviousKeys is POST /api/v1/keys/revoke-previous, authenticated
// with a successor: it ends its tenant's overlap now, and cuts what still
// uses the old key.
func (s *Server) revokePreviousKeys(w http.ResponseWriter, r *http.Request) {
	key, ok := s.ownerKey(w, r)
	if !ok {
		return
	}
	revoked, err := s.tokens.revokePrevious(r.Context(), key)
	for _, rec := range revoked {
		s.keyUses.endAt(rec.KeyHash, *rec.RevokedAt)
		log.Printf("relay: key %s revoked for %s", rec.KeyID, key.UserID)
	}
	switch {
	case errors.Is(err, errKeyRotated):
		writeError(w, http.StatusConflict, err.Error())
	case err != nil:
		log.Printf("relay: key revocation: %v", err)
		writeError(w, http.StatusServiceUnavailable, "key registry unavailable")
	default:
		writeJSON(w, http.StatusOK, map[string]any{"revoked": len(revoked)})
	}
}
