package hub

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The read-only pane view was removed (#665): the daemon no longer reads a
// pane's screen, so neither route exists, even with the spawn service wired:
// both fall through to the peer routes' own 404, as the HTTP docs say.
func TestThePaneViewRoutesAreGone(t *testing.T) {
	s := newACPStack(t)
	mux := http.NewServeMux()
	s.h.Routes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	for _, path := range []string{"/peers/nobody/pane", "/peers/nobody/pane/stream"} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), "Peer route not found") {
			t.Fatalf("GET %s = %d %s, want the peer routes' fallback 404", path, resp.StatusCode, body)
		}
	}
}
