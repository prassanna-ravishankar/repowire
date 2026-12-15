package hub

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The read-only pane view was removed (#665): the daemon no longer reads a
// pane's screen, so neither route exists, even with the spawn service wired.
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
		if resp.StatusCode != http.StatusNotFound || strings.Contains(string(body), "peer_not_found") {
			t.Fatalf("GET %s = %d %s, want the mux's own 404", path, resp.StatusCode, body)
		}
	}
}
