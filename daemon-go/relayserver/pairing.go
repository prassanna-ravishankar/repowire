package relayserver

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/time/rate"
)

// Device pairing (#1143). The owner's daemon asks for a one-time code; a
// phone claims it; the owner approves that claim on the computer; then the
// phone collects a key of its own, minted under the owner's tenant. The code
// never grants anything by itself: without the owner's approval a claim gets
// nothing, so a code read off a screen is worth nothing to anyone else.
//
//	POST /api/v1/pair                      owner key → {pair_id, code, expires_at}
//	POST /api/v1/pair/claim                no key: {code, device_name} → {claim_secret, expires_at}
//	GET  /api/v1/pair/{pair_id}?state=&wait=  owner key: the pairing, once its state is not state
//	POST /api/v1/pair/{pair_id}/approve    owner key: {approve} → {state}
//	POST /api/v1/pair/collect              no key: {claim_secret, wait} → {state, api_key?, key_id?}
//	GET  /api/v1/devices                   owner key → {devices}
//	DELETE /api/v1/devices/{key_id}        owner key, or the device itself
//
// A pairing is open (code issued), claimed (a device holds it), approved,
// then collected (the key went out once); or denied, cancelled (a newer code
// replaced it) or expired. It ends pairTTL after its code was issued,
// whatever state it reached.

const pairingsTable = `CREATE TABLE IF NOT EXISTS relay_pairings (pair_id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL, code_hash TEXT NOT NULL UNIQUE, state TEXT NOT NULL, created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL, device_name TEXT NOT NULL DEFAULT '', claim_ip TEXT NOT NULL DEFAULT '', claim_hash TEXT NOT NULL DEFAULT '', key_id TEXT NOT NULL DEFAULT '', owner_ip TEXT NOT NULL DEFAULT '')`

const (
	pairOpen      = "open"
	pairClaimed   = "claimed"
	pairApproved  = "approved"
	pairCollected = "collected"
	pairDenied    = "denied"
	pairCancelled = "cancelled"
	pairExpired   = "expired"
)

var (
	// pairTTL is a pairing's whole life; a var so tests can shorten it.
	pairTTL = 5 * time.Minute
	// pairWaitCap bounds one long-poll.
	pairWaitCap = 60 * time.Second
	// maxDevicesPerTenant bounds an owner's live device keys.
	maxDevicesPerTenant = 20
	// pairKeep is how long an ended pairing's row stays, for its logs.
	pairKeep = 24 * time.Hour
)

var (
	errPairUnknown  = errors.New("that code is not valid, or it has expired")
	errPairGone     = errors.New("this pairing has ended")
	errPairState    = errors.New("this pairing is not waiting for that")
	errDeviceKey    = errors.New("a device key cannot do this; use the key of the computer it was paired from")
	errTooManyDevs  = errors.New("this account has the most paired devices it can; revoke one with `repowire relay devices revoke`")
	errDeviceAbsent = errors.New("no such device")
)

// pairing is one row of relay_pairings.
type pairing struct {
	ID         string
	Tenant     string
	State      string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	DeviceName string
	ClaimIP    string
	KeyID      string
	// OwnerIP is where the owner opened the pairing from: the claim is
	// judged by whether it came from the same network, since the device
	// name is the claimer's to choose.
	OwnerIP string
}

// live is the state as of now: an unfinished pairing past its end has
// expired.
func (p pairing) live(now time.Time) string {
	switch p.State {
	case pairOpen, pairClaimed, pairApproved:
		if !now.Before(p.ExpiresAt) {
			return pairExpired
		}
	}
	return p.State
}

// pairings is the store and the wake-ups of waiting long-polls. Every
// change happens under mu and wakes that pairing's waiters.
type pairings struct {
	mu     sync.Mutex
	wakeup map[string]chan struct{}
	claims *clientLimit // claims per client: the code is the only thing it guesses
}

func newPairings() *pairings {
	// 10 claims per client, one more every 6 s; 50 at once relay-wide.
	return &pairings{wakeup: map[string]chan struct{}{}, claims: newClientLimit(rate.Every(6*time.Second), 10, 5, 50)}
}

// wakeLocked wakes every waiter on id.
func (p *pairings) wakeLocked(id string) {
	if ch, ok := p.wakeup[id]; ok {
		close(ch)
		delete(p.wakeup, id)
	}
}

func (p *pairings) waiter(id string) <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	ch, ok := p.wakeup[id]
	if !ok {
		ch = make(chan struct{})
		p.wakeup[id] = ch
	}
	return ch
}

// codeAlphabet is Crockford's base32: no I, L, O or U to misread.
const codeAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// newPairCode is 10 symbols, 50 bits, shown as XXXXX-XXXXX.
func newPairCode() string {
	raw := make([]byte, 10)
	if _, err := rand.Read(raw); err != nil {
		panic("relay: cryptographic randomness unavailable")
	}
	out := make([]byte, 0, 11)
	for i, b := range raw {
		if i == 5 {
			out = append(out, '-')
		}
		out = append(out, codeAlphabet[b%32]) // 256 is a multiple of 32: unbiased
	}
	return string(out)
}

// normalCode is a typed code as stored: case, dashes and spaces ignored, and
// the letters Crockford reads as digits read as them.
func normalCode(code string) string {
	r := strings.NewReplacer("-", "", " ", "", "O", "0", "I", "1", "L", "1")
	return r.Replace(strings.ToUpper(strings.TrimSpace(code)))
}

const pairColumns = `pair_id,tenant_id,state,created_at,expires_at,device_name,claim_ip,key_id,owner_ip`

func scanPairing(row interface{ Scan(...any) error }) (pairing, error) {
	var p pairing
	var created, expires int64
	if err := row.Scan(&p.ID, &p.Tenant, &p.State, &created, &expires, &p.DeviceName, &p.ClaimIP, &p.KeyID, &p.OwnerIP); err != nil {
		return pairing{}, err
	}
	p.CreatedAt, p.ExpiresAt = time.Unix(0, created).UTC(), time.Unix(0, expires).UTC()
	return p, nil
}

// createPairing issues tenant's one live code; an unfinished earlier one is
// cancelled. Rows that ended long ago are dropped here, on the next pair,
// not by a timer.
func (s *tokenStore) createPairing(ctx context.Context, tenant, ownerIP string) (pairing, string, error) {
	if s.db == nil {
		return pairing{}, "", errNoStateFile
	}
	s.pairs.mu.Lock()
	defer s.pairs.mu.Unlock()
	now := time.Now().UTC()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM relay_pairings WHERE expires_at < ?`, now.Add(-pairKeep).UnixNano()); err != nil {
		return pairing{}, "", err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT pair_id FROM relay_pairings WHERE tenant_id=? AND state IN (?,?,?)`, tenant, pairOpen, pairClaimed, pairApproved)
	if err != nil {
		return pairing{}, "", err
	}
	var earlier []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return pairing{}, "", err
		}
		earlier = append(earlier, id)
	}
	_ = rows.Close()
	for _, id := range earlier {
		if _, err := s.db.ExecContext(ctx, `UPDATE relay_pairings SET state=? WHERE pair_id=?`, pairCancelled, id); err != nil {
			return pairing{}, "", err
		}
		s.pairs.wakeLocked(id)
	}
	code := newPairCode()
	p := pairing{ID: randomID("pair_", 12), Tenant: tenant, State: pairOpen, CreatedAt: now, ExpiresAt: now.Add(pairTTL), OwnerIP: ownerIP}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO relay_pairings(pair_id,tenant_id,code_hash,state,created_at,expires_at,owner_ip) VALUES(?,?,?,?,?,?,?)`,
		p.ID, p.Tenant, secretHash(normalCode(code)), p.State, p.CreatedAt.UnixNano(), p.ExpiresAt.UnixNano(), p.OwnerIP); err != nil {
		return pairing{}, "", err
	}
	return p, code, nil
}

// claimPairing gives an open code to one device, once: a used, ended or
// unknown code is errPairUnknown alike. It returns the secret the device
// collects its key with.
func (s *tokenStore) claimPairing(ctx context.Context, code, device, ip string) (pairing, string, error) {
	if s.db == nil {
		return pairing{}, "", errNoStateFile
	}
	s.pairs.mu.Lock()
	defer s.pairs.mu.Unlock()
	now := time.Now().UTC()
	p, err := scanPairing(s.db.QueryRowContext(ctx, `SELECT `+pairColumns+` FROM relay_pairings WHERE code_hash=?`, secretHash(normalCode(code))))
	if errors.Is(err, sql.ErrNoRows) || (err == nil && p.live(now) != pairOpen) {
		return pairing{}, "", errPairUnknown
	}
	if err != nil {
		return pairing{}, "", err
	}
	secret := randomID("pc_", 24)
	if _, err := s.db.ExecContext(ctx, `UPDATE relay_pairings SET state=?, device_name=?, claim_ip=?, claim_hash=? WHERE pair_id=? AND state=?`,
		pairClaimed, device, ip, secretHash(secret), p.ID, pairOpen); err != nil {
		return pairing{}, "", err
	}
	p.State, p.DeviceName, p.ClaimIP = pairClaimed, device, ip
	s.pairs.wakeLocked(p.ID)
	return p, secret, nil
}

// ownPairing reads tenant's pairing id; another tenant's is unknown.
func (s *tokenStore) ownPairing(ctx context.Context, tenant, id string) (pairing, error) {
	if s.db == nil {
		return pairing{}, errNoStateFile
	}
	p, err := scanPairing(s.db.QueryRowContext(ctx, `SELECT `+pairColumns+` FROM relay_pairings WHERE pair_id=? AND tenant_id=?`, id, tenant))
	if errors.Is(err, sql.ErrNoRows) {
		return pairing{}, errPairUnknown
	}
	return p, err
}

// decidePairing is the owner's answer to a claim.
func (s *tokenStore) decidePairing(ctx context.Context, tenant, id string, approve bool) (pairing, error) {
	s.pairs.mu.Lock()
	defer s.pairs.mu.Unlock()
	p, err := s.ownPairing(ctx, tenant, id)
	if err != nil {
		return pairing{}, err
	}
	switch state := p.live(time.Now()); {
	case state == pairExpired || state == pairCancelled || state == pairDenied || state == pairCollected:
		return p, errPairGone
	case state != pairClaimed:
		return p, errPairState
	}
	next := pairDenied
	if approve {
		if s.deviceCount(tenant) >= maxDevicesPerTenant {
			return p, errTooManyDevs
		}
		next = pairApproved
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE relay_pairings SET state=? WHERE pair_id=? AND state=?`, next, p.ID, pairClaimed); err != nil {
		return pairing{}, err
	}
	p.State = next
	s.pairs.wakeLocked(p.ID)
	return p, nil
}

// collectPairing hands an approved pairing's device its key, once: the key
// is minted here, under the owner's tenant, and only its hash is kept.
func (s *tokenStore) collectPairing(ctx context.Context, secret string) (pairing, APIKey, error) {
	if s.db == nil {
		return pairing{}, APIKey{}, errNoStateFile
	}
	s.pairs.mu.Lock()
	defer s.pairs.mu.Unlock()
	p, err := s.pairingByClaim(ctx, secret)
	if err != nil {
		return pairing{}, APIKey{}, err
	}
	if p.live(time.Now()) != pairApproved {
		return p, APIKey{}, nil
	}
	if s.deviceCount(p.Tenant) >= maxDevicesPerTenant {
		return p, APIKey{}, errTooManyDevs
	}
	raw := randomID("rw_", 24)
	rec, err := s.keys.ensure(ctx, keyRecord{KeyHash: secretHash(raw), TenantID: p.Tenant, KeyID: randomID("key_", 12), Origin: keyDevice, Label: p.DeviceName, CreatedAt: time.Now().UTC()})
	if err != nil {
		return pairing{}, APIKey{}, err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE relay_pairings SET state=?, key_id=? WHERE pair_id=? AND state=?`, pairCollected, rec.KeyID, p.ID, pairApproved); err != nil {
		return pairing{}, APIKey{}, err
	}
	s.noteChanged(rec)
	s.registered.Store(rec.KeyHash, struct{}{})
	p.State, p.KeyID = pairCollected, rec.KeyID
	s.pairs.wakeLocked(p.ID)
	key, _ := s.validate(raw)
	return p, key, nil
}

func (s *tokenStore) pairingByClaim(ctx context.Context, secret string) (pairing, error) {
	if !strings.HasPrefix(secret, "pc_") {
		return pairing{}, errPairUnknown
	}
	p, err := scanPairing(s.db.QueryRowContext(ctx, `SELECT `+pairColumns+` FROM relay_pairings WHERE claim_hash=?`, secretHash(secret)))
	if errors.Is(err, sql.ErrNoRows) {
		return pairing{}, errPairUnknown
	}
	return p, err
}

// waitPairing returns read's pairing once its state is not seen, it ends,
// wait passes or ctx ends. A change wakes it; nothing polls.
func (s *tokenStore) waitPairing(ctx context.Context, wait time.Duration, seen string, read func() (pairing, error)) (pairing, error) {
	deadline := time.Now().Add(min(wait, pairWaitCap))
	for {
		p, err := read()
		if err != nil || seen == "" {
			return p, err
		}
		woken := s.pairs.waiter(p.ID)
		// Read again after registering: a change between the two reads
		// would otherwise be missed until the wait ran out.
		if p, err = read(); err != nil {
			return p, err
		}
		now := time.Now()
		state := p.live(now)
		if state != seen || !now.Before(deadline) {
			return p, nil
		}
		until := deadline
		if state == pairOpen || state == pairClaimed || state == pairApproved {
			until = minTime(until, p.ExpiresAt)
		}
		timer := time.NewTimer(time.Until(until))
		select {
		case <-woken:
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return p, nil
		}
		timer.Stop()
	}
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// deviceCount is tenant's live device keys.
func (s *tokenStore) deviceCount(tenant string) int {
	n := 0
	for _, rec := range s.devices(tenant) {
		if rec.RevokedAt == nil {
			n++
		}
	}
	return n
}

// devices is tenant's device keys, revoked ones included. Every device key
// is a changed key (its tenant is not its own hash), so validate already
// holds them all.
func (s *tokenStore) devices(tenant string) []keyRecord {
	s.keysMu.RLock()
	defer s.keysMu.RUnlock()
	var out []keyRecord
	for _, rec := range s.changedKeys {
		if rec.TenantID == tenant && rec.Origin == keyDevice {
			out = append(out, rec)
		}
	}
	return out
}

// revokeDevices revokes tenant's live device keys whose key_id is keyID, or
// all of them when keyID is "", and returns those it revoked.
func (s *tokenStore) revokeDevices(ctx context.Context, tenant, keyID string) ([]keyRecord, error) {
	s.rotateMu.Lock()
	defer s.rotateMu.Unlock()
	now := time.Now().UTC()
	var revoked []keyRecord
	for _, rec := range s.devices(tenant) {
		if rec.RevokedAt != nil || (keyID != "" && rec.KeyID != keyID) {
			continue
		}
		rec.RevokedAt = &now
		if err := s.keys.retire(ctx, rec); err != nil {
			return revoked, err
		}
		s.noteChanged(rec)
		revoked = append(revoked, rec)
	}
	return revoked, nil
}

// deviceView is a device as its owner sees it.
type deviceView struct {
	KeyID     string `json:"key_id"`
	Label     string `json:"label"`
	CreatedAt string `json:"created_at"`
	Connected bool   `json:"connected"`
}

func (s *Server) deviceViews(tenant string) []deviceView {
	out := []deviceView{}
	for _, rec := range s.tokens.devices(tenant) {
		if rec.RevokedAt == nil {
			out = append(out, deviceView{KeyID: rec.KeyID, Label: rec.Label, CreatedAt: rec.CreatedAt.Format(time.RFC3339), Connected: s.keyUses.active(rec.KeyHash)})
		}
	}
	return out
}

// endDevices cuts what each revoked device key still holds: its streams,
// and the push tokens it bound.
func (s *Server) endDevices(revoked []keyRecord) int {
	dropped := 0
	for _, rec := range revoked {
		s.keyUses.endAt(rec.KeyHash, *rec.RevokedAt)
		dropped += s.pushOwners.dropKey(rec.KeyHash)
		log.Printf("relay: device key %s (%q) revoked for %s", rec.KeyID, rec.Label, shortTenant(rec.TenantID))
	}
	return dropped
}

func shortTenant(tenant string) string {
	if len(tenant) > 14 {
		return tenant[:14] + "…"
	}
	return tenant
}

// ownerKey is a header key that may manage pairing: not a device's.
func (s *Server) ownerKey(w http.ResponseWriter, r *http.Request) (APIKey, bool) {
	key, ok := s.headerKey(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "Invalid API key")
		return APIKey{}, false
	}
	if key.device() {
		writeError(w, http.StatusForbidden, errDeviceKey.Error())
		return APIKey{}, false
	}
	return key, true
}

// sameNetwork reports whether a claim came from where the owner paired
// from: the same public IPv4 address (one home or office behind its NAT),
// or the same IPv6 /64. Unknown either side is not the same.
func sameNetwork(owner, claim string) bool {
	a, okA := plainIP(owner)
	b, okB := plainIP(claim)
	if !okA || !okB || a.Is4() != b.Is4() {
		return false
	}
	if a.Is4() {
		return a == b
	}
	pa, _ := a.Prefix(64)
	pb, _ := b.Prefix(64)
	return pa == pb
}

func pairView(p pairing) map[string]any {
	out := map[string]any{"pair_id": p.ID, "state": p.live(time.Now()), "expires_at": p.ExpiresAt.Format(time.RFC3339)}
	if p.DeviceName != "" {
		out["device_name"], out["claim_ip"] = p.DeviceName, p.ClaimIP
		out["same_network"] = sameNetwork(p.OwnerIP, p.ClaimIP)
	}
	if p.KeyID != "" {
		out["key_id"] = p.KeyID
	}
	return out
}

func (s *Server) writePairError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errPairUnknown):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, errPairGone):
		writeError(w, http.StatusGone, err.Error())
	case errors.Is(err, errPairState):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, errTooManyDevs):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, errNoStateFile):
		writeError(w, http.StatusServiceUnavailable, "this relay keeps no state file (REPOWIRE_RELAY_STATE_DB), so it cannot pair devices")
	default:
		log.Printf("relay: pairing: %v", err)
		writeError(w, http.StatusServiceUnavailable, "pairing store unavailable")
	}
}

func (s *Server) createPairing(w http.ResponseWriter, r *http.Request) {
	key, ok := s.ownerKey(w, r)
	if !ok {
		return
	}
	l := s.tokens.pairs.claims
	p, code, err := s.tokens.createPairing(r.Context(), key.UserID, registrationClientIP(r, l.proxyMode, l.gclbForwardingIP))
	if err != nil {
		s.writePairError(w, err)
		return
	}
	log.Printf("relay: pairing %s opened for %s", p.ID, shortTenant(key.UserID))
	out := pairView(p)
	out["code"] = code
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) claimPairing(w http.ResponseWriter, r *http.Request) {
	if !s.tokens.pairs.claims.allow(r) {
		writeError(w, http.StatusTooManyRequests, "too many pairing attempts; wait a minute")
		return
	}
	var req struct {
		Code       string `json:"code"`
		DeviceName string `json:"device_name"`
	}
	if decodeJSON(r, &req) != nil || req.Code == "" {
		writeError(w, http.StatusBadRequest, "code is required")
		return
	}
	name := strings.TrimSpace(req.DeviceName)
	if name == "" {
		name = "a device"
	}
	if utf8.RuneCountInString(name) > 64 {
		name = string([]rune(name)[:64])
	}
	l := s.tokens.pairs.claims
	p, secret, err := s.tokens.claimPairing(r.Context(), req.Code, name, registrationClientIP(r, l.proxyMode, l.gclbForwardingIP))
	if err != nil {
		s.writePairError(w, err)
		return
	}
	log.Printf("relay: pairing %s claimed by %q", p.ID, name)
	writeJSON(w, http.StatusOK, map[string]any{"state": p.State, "claim_secret": secret, "expires_at": p.ExpiresAt.Format(time.RFC3339)})
}

func waitParam(raw string) time.Duration {
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0
	}
	return time.Duration(n) * time.Second
}

func (s *Server) readPairing(w http.ResponseWriter, r *http.Request) {
	key, ok := s.ownerKey(w, r)
	if !ok {
		return
	}
	id := r.PathValue("pair_id")
	p, err := s.tokens.waitPairing(r.Context(), waitParam(r.URL.Query().Get("wait")), r.URL.Query().Get("state"), func() (pairing, error) {
		return s.tokens.ownPairing(r.Context(), key.UserID, id)
	})
	if err != nil {
		s.writePairError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pairView(p))
}

func (s *Server) approvePairing(w http.ResponseWriter, r *http.Request) {
	key, ok := s.ownerKey(w, r)
	if !ok {
		return
	}
	var req struct {
		Approve bool `json:"approve"`
	}
	if decodeJSON(r, &req) != nil {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	p, err := s.tokens.decidePairing(r.Context(), key.UserID, r.PathValue("pair_id"), req.Approve)
	if err != nil {
		s.writePairError(w, err)
		return
	}
	log.Printf("relay: pairing %s %s by %s", p.ID, p.State, shortTenant(key.UserID))
	writeJSON(w, http.StatusOK, pairView(p))
}

// collectPairing answers the claiming device: still waiting (claimed), its
// key once approved, or 410 with how it ended.
func (s *Server) collectPairing(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ClaimSecret string `json:"claim_secret"`
		Wait        int    `json:"wait"`
	}
	if decodeJSON(r, &req) != nil || req.ClaimSecret == "" {
		writeError(w, http.StatusBadRequest, "claim_secret is required")
		return
	}
	ctx := r.Context()
	if _, err := s.tokens.waitPairing(ctx, time.Duration(max(req.Wait, 0))*time.Second, pairClaimed, func() (pairing, error) {
		return s.tokens.pairingByClaim(ctx, req.ClaimSecret)
	}); err != nil {
		s.writePairError(w, err)
		return
	}
	p, key, err := s.tokens.collectPairing(ctx, req.ClaimSecret)
	if err != nil {
		s.writePairError(w, err)
		return
	}
	switch state := p.live(time.Now()); {
	case key.Key != "":
		log.Printf("relay: pairing %s collected: device key %s for %s", p.ID, p.KeyID, shortTenant(p.Tenant))
		writeJSON(w, http.StatusOK, map[string]any{"state": pairCollected, "api_key": key.Key, "key_id": p.KeyID})
	case state == pairClaimed:
		writeJSON(w, http.StatusOK, map[string]any{"state": state, "expires_at": p.ExpiresAt.Format(time.RFC3339)})
	default:
		writeJSON(w, http.StatusGone, map[string]any{"state": state, "detail": errPairGone.Error()})
	}
}

func (s *Server) listDevices(w http.ResponseWriter, r *http.Request) {
	key, ok := s.ownerKey(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": s.deviceViews(key.UserID)})
}

// revokeDevice is the owner revoking a device, or a device signing itself
// out; a device may not revoke another.
func (s *Server) revokeDevice(w http.ResponseWriter, r *http.Request) {
	key, ok := s.headerKey(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "Invalid API key")
		return
	}
	id := r.PathValue("key_id")
	if key.device() && s.tokens.keyID(key.hash) != id {
		writeError(w, http.StatusForbidden, errDeviceKey.Error())
		return
	}
	revoked, err := s.tokens.revokeDevices(r.Context(), key.UserID, id)
	dropped := s.endDevices(revoked)
	switch {
	case err != nil:
		log.Printf("relay: device revocation: %v", err)
		writeError(w, http.StatusServiceUnavailable, "key registry unavailable")
	case len(revoked) == 0:
		writeError(w, http.StatusNotFound, errDeviceAbsent.Error())
	default:
		writeJSON(w, http.StatusOK, map[string]any{"revoked": len(revoked), "push_tokens_dropped": dropped})
	}
}

// keyID is the registry's id for a key validate knows by hash.
func (s *tokenStore) keyID(hash string) string {
	s.keysMu.RLock()
	defer s.keysMu.RUnlock()
	return s.changedKeys[hash].KeyID
}
