package relayserver

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// rotationRelay is a relay with a state file, no new-key limit in the way
// and the given overlap.
func rotationRelay(t *testing.T, overlap time.Duration) (*httptest.Server, *Server) {
	t.Helper()
	was := keyOverlap
	keyOverlap = overlap
	t.Cleanup(func() { keyOverlap = was })
	s := New("")
	if err := s.EnableShareStore(filepath.Join(t.TempDir(), "state.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.tokens.db.Close() })
	s.tokens.keyLimit = newClientLimit(1000, 1000, 1000, 1000)
	server := httptest.NewServer(s.Handler())
	t.Cleanup(server.Close)
	return server, s
}

// keyCall posts body to path with key in a header and decodes the answer.
func keyCall(t *testing.T, base, path, key string, body any) (int, map[string]any) {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(http.MethodPost, base+path, reader)
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func rotate(t *testing.T, base, key string, body any) string {
	t.Helper()
	status, out := keyCall(t, base, "/api/v1/keys/rotate", key, body)
	next, _ := out["api_key"].(string)
	if status != http.StatusOK || next == "" || next == key {
		t.Fatalf("rotate = %d %v; want 200 and a new key", status, out)
	}
	return next
}

// daemonsStatus is GET /api/v1/daemons with key: 200 while it works.
func daemonsStatus(t *testing.T, base, key string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, base+"/api/v1/daemons", nil)
	req.Header.Set("X-API-Key", key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// closedWith waits for conn to be closed and returns its close status.
func closedWith(t *testing.T, conn *websocket.Conn, within time.Duration) websocket.StatusCode {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	for {
		if _, _, err := conn.Read(ctx); err != nil {
			if ctx.Err() != nil {
				t.Fatal("the connection was not closed")
			}
			return websocket.CloseStatus(err)
		}
	}
}

// During the overlap both keys work under one tenant: the successor sees
// the daemon the old key connected. At the expiry the old key's
// connection is closed and the old key gets 401 everywhere, its dial
// included; the successor goes on.
func TestARotatedKeyWorksUntilItsOverlapEnds(t *testing.T) {
	server, _ := rotationRelay(t, 400*time.Millisecond)
	old := "rw_rotate-overlap-old-key"
	conn := connectDaemon(t, server.URL, old)
	next := rotate(t, server.URL, old, nil)
	waitForDaemon(t, server.URL, next, "test-daemon")
	if got := daemonsStatus(t, server.URL, old); got != http.StatusOK {
		t.Fatalf("old key during the overlap = %d, want 200", got)
	}
	if got := closedWith(t, conn, 3*time.Second); got != 4001 {
		t.Fatalf("old key's connection closed with %d, want 4001", got)
	}
	if got := daemonsStatus(t, server.URL, old); got != http.StatusUnauthorized {
		t.Fatalf("old key after the overlap = %d, want 401", got)
	}
	if got := daemonsStatus(t, server.URL, next); got != http.StatusOK {
		t.Fatalf("successor after the overlap = %d, want 200", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, resp, err := websocket.Dial(ctx, relayWebSocketURL(server.URL, "test-daemon"), keyHeader(old))
	if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old key's dial after the overlap = %v, %v; want 401", resp, err)
	}
}

// --now: the successor revokes the old key at once, closing its
// connection. Only a key that was not itself rotated may revoke, and a
// revoked key can rotate nothing.
func TestRevokingThePreviousKeyEndsItNow(t *testing.T) {
	server, _ := rotationRelay(t, time.Hour)
	old := "rw_rotate-now-old-key"
	conn := connectDaemon(t, server.URL, old)
	next := rotate(t, server.URL, old, nil)
	if status, out := keyCall(t, server.URL, "/api/v1/keys/revoke-previous", old, nil); status != http.StatusConflict {
		t.Fatalf("revoke-previous with the rotated key = %d %v, want 409", status, out)
	}
	if status, out := keyCall(t, server.URL, "/api/v1/keys/revoke-previous", next, nil); status != http.StatusOK || out["revoked"] != float64(1) {
		t.Fatalf("revoke-previous = %d %v, want 200 and 1 revoked", status, out)
	}
	if got := closedWith(t, conn, 3*time.Second); got != 4001 {
		t.Fatalf("old key's connection closed with %d, want 4001", got)
	}
	if got := daemonsStatus(t, server.URL, old); got != http.StatusUnauthorized {
		t.Fatalf("revoked key = %d, want 401", got)
	}
	if status, _ := keyCall(t, server.URL, "/api/v1/keys/rotate", old, nil); status != http.StatusUnauthorized {
		t.Fatalf("rotate with a revoked key = %d, want 401", status)
	}
	if got := daemonsStatus(t, server.URL, next); got != http.StatusOK {
		t.Fatalf("successor = %d, want 200", got)
	}
}

// A key in its overlap cannot be rotated again: only its successor can, so
// one rotation never forks into two successors.
func TestARotatedKeyCannotRotateAgain(t *testing.T) {
	server, _ := rotationRelay(t, time.Hour)
	old := "rw_rotate-twice-old-key"
	next := rotate(t, server.URL, old, nil)
	if status, out := keyCall(t, server.URL, "/api/v1/keys/rotate", old, nil); status != http.StatusConflict {
		t.Fatalf("second rotation of the old key = %d %v, want 409", status, out)
	}
	third := rotate(t, server.URL, next, nil)
	if got := daemonsStatus(t, server.URL, third); got != http.StatusOK {
		t.Fatalf("a successor's successor = %d, want 200", got)
	}
}

// Rotation revokes the tenant's shares and OAuth grants unless keep_shares;
// a share kept is still the tenant's under the successor.
func TestRotationRevokesSharesAndGrantsUnlessKept(t *testing.T) {
	for _, keep := range []bool{false, true} {
		server, s := rotationRelay(t, time.Hour)
		if err := s.EnableMCP(server.URL, filepath.Join(t.TempDir(), "oauth.db")); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		old := "rw_rotate-shares-old-key"
		key, _ := s.tokens.validate(old)
		share, err := s.tokens.createShare(key.UserID, "builder", "", "", "read", 0)
		if err != nil {
			t.Fatal(err)
		}
		grant := oauthGrant{ID: "grant-1", UserID: key.UserID, ClientID: "client-1", Expires: time.Now().Add(time.Hour), Active: true}
		if err := s.oauth.store.update(func(d *oauthData) error { d.Grants.put(grant.ID, grant); return nil }); err != nil {
			t.Fatal(err)
		}
		status, out := keyCall(t, server.URL, "/api/v1/keys/rotate", old, map[string]any{"keep_shares": keep})
		if status != http.StatusOK {
			t.Fatalf("keep=%v: rotate = %d %v", keep, status, out)
		}
		next, _ := s.tokens.validate(out["api_key"].(string))
		shares, _ := s.tokens.listShares(next.UserID)
		var revoked bool
		_ = s.oauth.store.view(func(d *oauthData) error { g, _ := d.Grants.get(grant.ID); revoked = g.Revoked; return nil })
		if keep {
			if len(shares) != 1 || shares[0].ShareID != share.ShareID || revoked || out["shares_revoked"] != float64(0) {
				t.Fatalf("keep_shares: shares %v, grant revoked %v, answer %v; want both kept", shares, revoked, out)
			}
		} else if len(shares) != 0 || !revoked || out["shares_revoked"] != float64(1) || out["grants_revoked"] != float64(1) {
			t.Fatalf("default: shares %v, grant revoked %v, answer %v; want both revoked", shares, revoked, out)
		}
	}
}

// With a state file, a restart keeps both: the successor's tenant and the
// old key's end.
func TestARotationSurvivesARestart(t *testing.T) {
	server, s := rotationRelay(t, time.Hour)
	var path string
	if err := s.tokens.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	old := "rw_rotate-restart-old-key"
	next := rotate(t, server.URL, old, nil)
	if status, _ := keyCall(t, server.URL, "/api/v1/keys/revoke-previous", next, nil); status != http.StatusOK {
		t.Fatalf("revoke-previous = %d", status)
	}
	again := New("")
	if err := again.EnableShareStore(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = again.tokens.db.Close() })
	if _, ok := again.tokens.validate(old); ok {
		t.Fatal("a revoked key works again after a restart")
	}
	oldTenant := "token-" + secretHash(old)
	if key, ok := again.tokens.validate(next); !ok || key.UserID != oldTenant {
		t.Fatalf("successor after a restart = %+v, %v; want the old key's tenant %s", key, ok, oldTenant)
	}
}

// A relay without a state file refuses to rotate: a restart would forget
// the rotation and put the successor in a new, empty tenant.
func TestARelayWithoutAStateFileCannotRotate(t *testing.T) {
	s := New("")
	server := httptest.NewServer(s.Handler())
	t.Cleanup(server.Close)
	if status, out := keyCall(t, server.URL, "/api/v1/keys/rotate", "rw_rotate-memory-relay-key", nil); status != http.StatusServiceUnavailable {
		t.Fatalf("rotate on a memory relay = %d %v, want 503", status, out)
	}
	if got := daemonsStatus(t, server.URL, "rw_rotate-memory-relay-key"); got != http.StatusOK {
		t.Fatalf("the key after a refused rotation = %d, want 200", got)
	}
}

// A rotation refused before anything is minted (here the new-key limit)
// leaves the tenant's shares as they were.
func TestARefusedRotationKeepsTheShares(t *testing.T) {
	server, s := rotationRelay(t, time.Hour)
	s.tokens.keyLimit = newClientLimit(0, 0, 0, 0)
	old := "rw_rotate-limited-old-key"
	key, _ := s.tokens.validate(old)
	if _, err := s.tokens.createShare(key.UserID, "builder", "", "", "read", 0); err != nil {
		t.Fatal(err)
	}
	if status, out := keyCall(t, server.URL, "/api/v1/keys/rotate", old, nil); status != http.StatusTooManyRequests {
		t.Fatalf("rotate over the limit = %d %v, want 429", status, out)
	}
	if shares, _ := s.tokens.listShares(key.UserID); len(shares) != 1 {
		t.Fatalf("shares after a refused rotation = %v, want the one share kept", shares)
	}
	if got := daemonsStatus(t, server.URL, old); got != http.StatusOK {
		t.Fatalf("the key after a refused rotation = %d, want 200", got)
	}
}

// A revocation that fails after the rotation still hands over the new key,
// and says the shares remain.
func TestAFailedRevocationStillReturnsTheKey(t *testing.T) {
	server, s := rotationRelay(t, time.Hour)
	if err := s.EnableMCP(server.URL, filepath.Join(t.TempDir(), "oauth.db")); err != nil {
		t.Fatal(err)
	}
	_ = s.oauth.store.db.Close() // grants cannot be revoked
	old := "rw_rotate-failing-revoke-key"
	status, out := keyCall(t, server.URL, "/api/v1/keys/rotate", old, nil)
	next, _ := out["api_key"].(string)
	if status != http.StatusOK || next == "" || out["revoke_error"] == nil {
		t.Fatalf("rotate with grants failing = %d %v; want 200, the key and revoke_error", status, out)
	}
	if got := daemonsStatus(t, server.URL, next); got != http.StatusOK {
		t.Fatalf("the new key = %d, want 200", got)
	}
}

// A rotation may name a shorter overlap, never a longer one; with none it
// gets the default (a client before overlap_seconds). A refused overlap
// rotates nothing.
func TestARotationNamesItsOverlap(t *testing.T) {
	server, _ := rotationRelay(t, 24*time.Hour)
	for _, bad := range []int64{0, -5, 24*3600 + 1, 9e15, math.MaxInt64, math.MinInt64} {
		status, out := keyCall(t, server.URL, "/api/v1/keys/rotate", "rw_overlap-bad-key-with-entropy", map[string]any{"overlap_seconds": bad})
		if status != http.StatusBadRequest || out["api_key"] != nil {
			t.Fatalf("overlap_seconds %d = %d %v; want 400 and no key", bad, status, out)
		}
	}
	if daemonsStatus(t, server.URL, "rw_overlap-bad-key-with-entropy") != http.StatusOK {
		t.Fatal("a refused overlap ended the key")
	}
	for _, c := range []struct {
		body any
		want time.Duration
	}{{map[string]any{"overlap_seconds": 3600}, time.Hour}, {map[string]any{}, 24 * time.Hour}} {
		key := "rw_overlap-" + randomID("", 8) + "-key-with-entropy"
		before := time.Now()
		status, out := keyCall(t, server.URL, "/api/v1/keys/rotate", key, c.body)
		ends, err := time.Parse(time.RFC3339, fmtString(out["previous_expires_at"]))
		if status != http.StatusOK || err != nil {
			t.Fatalf("rotate %v = %d %v", c.body, status, out)
		}
		if got := ends.Sub(before); got < c.want-2*time.Second || got > c.want+2*time.Second {
			t.Fatalf("rotate %v: the old key ends in %s, want %s", c.body, got, c.want)
		}
	}
}

func fmtString(v any) string { s, _ := v.(string); return s }

// overlapFor checks the seconds before multiplying: no value wraps into the
// accepted range.
func TestOverlapForNeverWraps(t *testing.T) {
	was := keyOverlap
	keyOverlap = 24 * time.Hour
	t.Cleanup(func() { keyOverlap = was })
	for _, n := range []int64{9e15, math.MaxInt64, math.MaxInt64 / int64(time.Second), math.MinInt64, 86401} {
		if d, ok := overlapFor(&n); ok {
			t.Fatalf("overlapFor(%d) = %s, accepted; want refused", n, d)
		}
	}
	for n, want := range map[int64]time.Duration{1: time.Second, 86400: 24 * time.Hour} {
		if d, ok := overlapFor(&n); !ok || d != want {
			t.Fatalf("overlapFor(%d) = %s, %v; want %s", n, d, ok, want)
		}
	}
}
