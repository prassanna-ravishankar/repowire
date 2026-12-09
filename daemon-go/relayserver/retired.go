package relayserver

import (
	"log"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"

	lru "github.com/hashicorp/golang-lru/v2"
)

// A key the relay refuses is answered with a bare 401. One it recognises as
// retired (rotated past its overlap, or revoked) is also logged: a dial with
// a retired key is the best sign that a key leaked, or that a machine was
// left on the old one (#1087). The line names the tenant, the key's public
// id, the route pattern and the caller's network, never the key. Any other
// refusal (a malformed key) stays silent, so random keys cannot fill the log.

// retiredLogEvery is how often one retired key is logged; the refusals in
// between are counted on its next line.
var retiredLogEvery = time.Minute // a var so tests can shorten it

type retiredSeen struct {
	at         time.Time
	suppressed int
}

// retiredLog rate-limits the lines per key id. Bounded: retired keys are
// few, and an evicted one only logs again sooner.
type retiredLog struct {
	mu   sync.Mutex
	seen *lru.Cache[string, retiredSeen]
}

func newRetiredLog() *retiredLog {
	seen, _ := lru.New[string, retiredSeen](1024)
	return &retiredLog{seen: seen}
}

// due reports whether keyID gets a line now, and how many refusals were not
// logged since its last one.
func (l *retiredLog) due(keyID string, now time.Time) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	last, ok := l.seen.Get(keyID)
	if ok && now.Sub(last.at) < retiredLogEvery {
		last.suppressed++
		l.seen.Add(keyID, last)
		return false, 0
	}
	l.seen.Add(keyID, retiredSeen{at: now})
	return true, last.suppressed
}

// retired is the record of a key the relay refuses because it was rotated
// past its overlap or revoked; false for any other key.
func (s *tokenStore) retired(key string) (keyRecord, bool) {
	if !validKeyShape(key) {
		return keyRecord{}, false
	}
	s.keysMu.RLock()
	rec, changed := s.changedKeys[secretHash(key)]
	s.keysMu.RUnlock()
	if !changed {
		return keyRecord{}, false
	}
	end := rec.ends()
	return rec, end != nil && !time.Now().Before(*end)
}

// keyFor validates a key the request carries, logging one it refuses as
// retired. Every route that reads a key goes through it.
func (s *Server) keyFor(r *http.Request, raw string) (APIKey, bool) {
	key, ok := s.tokens.validate(raw)
	if !ok {
		s.noteRetired(r, raw)
	}
	return key, ok
}

func (s *Server) noteRetired(r *http.Request, raw string) {
	rec, ok := s.tokens.retired(raw)
	if !ok {
		return
	}
	due, suppressed := s.retiredLog.due(rec.KeyID, time.Now())
	if !due {
		return
	}
	how := "an expired"
	if rec.RevokedAt != nil && (rec.ExpiresAt == nil || !rec.ExpiresAt.Before(*rec.RevokedAt)) {
		how = "a revoked"
	}
	// The pattern, never the path: a legacy tunnel's path holds the key.
	route := r.Pattern
	if route == "" {
		route = r.Method
	}
	more := ""
	if suppressed > 0 {
		more = "; refused " + strconv.Itoa(suppressed) + " more times since the last line"
	}
	log.Printf("relay: refused %s key: key %s of %s, on %q, from %s%s", how, rec.KeyID, rec.TenantID, route, s.callerNetwork(r), more)
}

// callerNetwork is the caller's network, not its address: a /24 for IPv4, a
// /48 for IPv6, read as the abuse limits read it (behind a verified proxy,
// the address it forwards).
func (s *Server) callerNetwork(r *http.Request) string {
	host := registrationClientIP(r, s.tokens.keyLimit.proxyMode, s.tokens.keyLimit.gclbForwardingIP)
	ip, ok := plainIP(host)
	if !ok {
		return "an unknown address"
	}
	bits := 48
	if ip.Is4() {
		bits = 24
	}
	return netip.PrefixFrom(ip, bits).Masked().String()
}
