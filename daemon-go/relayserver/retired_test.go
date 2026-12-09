package relayserver

import (
	"bytes"
	"log"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// logLines captures the relay's log for the test.
type logLines struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logLines) refused() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, line := range strings.Split(l.buf.String(), "\n") {
		if strings.Contains(line, "relay: refused a") || strings.Contains(line, "relay: refused an") {
			out = append(out, line)
		}
	}
	return out
}

func captureLog(t *testing.T) *logLines {
	t.Helper()
	lines := &logLines{}
	was, flags := log.Writer(), log.Flags()
	log.SetOutput(lines)
	t.Cleanup(func() { log.SetOutput(was); log.SetFlags(flags) })
	return lines
}

func get(t *testing.T, url, key string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	if key != "" {
		req.Header.Set("X-API-Key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// A revoked key is refused and logged with its tenant, key id, route and
// network, never the key; again within the minute it is counted, not
// logged, and the next line says how many. A key that is not retired (a new
// one is its own tenant) or a malformed one logs nothing.
func TestARefusedRetiredKeyIsLogged(t *testing.T) {
	was := retiredLogEvery
	retiredLogEvery = 200 * time.Millisecond
	t.Cleanup(func() { retiredLogEvery = was })
	server, s := rotationRelay(t, 24*time.Hour)
	lines := captureLog(t)
	old := "rw_retired-old-key-with-entropy"
	next := rotate(t, server.URL, old, map[string]any{})
	if status, _ := keyCall(t, server.URL, "/api/v1/keys/revoke-previous", next, nil); status != http.StatusOK {
		t.Fatalf("revoke-previous = %d", status)
	}
	rec, _ := s.tokens.retired(old)

	get(t, server.URL+"/api/v1/daemons", "rw_never-seen-key-with-entropy")
	if get(t, server.URL+"/api/v1/daemons", "not-a-key") != http.StatusUnauthorized || len(lines.refused()) != 0 {
		t.Fatalf("a key that is not retired was logged: %v", lines.refused())
	}
	for range 3 {
		if get(t, server.URL+"/api/v1/daemons", old) != http.StatusUnauthorized {
			t.Fatal("a revoked key was accepted")
		}
	}
	got := lines.refused()
	if len(got) != 1 {
		t.Fatalf("lines = %v; want one in the minute", got)
	}
	for _, want := range []string{"refused a revoked key", "key " + rec.KeyID, "of " + rec.TenantID, `on "GET /api/v1/daemons"`, "from 127.0.0.0/24"} {
		if !strings.Contains(got[0], want) {
			t.Fatalf("line %q lacks %q", got[0], want)
		}
	}
	time.Sleep(retiredLogEvery + 50*time.Millisecond)
	get(t, server.URL+"/api/v1/daemons", old)
	got = lines.refused()
	if len(got) != 2 || !strings.Contains(got[1], "refused 2 more times since the last line") {
		t.Fatalf("lines = %v; want a second line counting the 2 not logged", got)
	}
	// A legacy tunnel carries the key in its path: the line names the
	// route's pattern, never the path.
	time.Sleep(retiredLogEvery + 50*time.Millisecond)
	get(t, server.URL+"/d/"+old+"/health", "")
	got = lines.refused()
	if len(got) != 3 || !strings.Contains(got[2], `on "/d/{token}/{path...}"`) {
		t.Fatalf("lines = %v; want the tunnel's pattern", got)
	}
	if all := strings.Join(got, "\n"); strings.Contains(all, old) || strings.Contains(all, next) {
		t.Fatalf("a key reached the log:\n%s", all)
	}
}

// A rotated key past its overlap reads as expired.
func TestARefusedExpiredKeyIsLogged(t *testing.T) {
	server, _ := rotationRelay(t, 100*time.Millisecond)
	lines := captureLog(t)
	old := "rw_expired-old-key-with-entropy"
	rotate(t, server.URL, old, map[string]any{})
	time.Sleep(150 * time.Millisecond)
	if get(t, server.URL+"/api/v1/daemons", old) != http.StatusUnauthorized {
		t.Fatal("an expired key was accepted")
	}
	if got := lines.refused(); len(got) != 1 || !strings.Contains(got[0], "refused an expired key") {
		t.Fatalf("lines = %v; want one expired line", got)
	}
}
