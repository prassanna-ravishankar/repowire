package hub

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/repowire/repowire/daemon-go/state"
)

// #795: a dry run on a session whose executor is running answers what can be
// done (nudge it), so the agent view enables nudges; a real resume of that
// session still refuses.
func TestResumeDryRunReportsALiveExecutor(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	peerID, path := string(alpha.id), "/work/alpha"
	binding, err := s.store.UpsertObservation(context.Background(), state.Observation{PeerID: &peerID, Backend: "claude-code", ProjectPath: &path, Status: state.BindingActive})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	s.h.registerSessionControlRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	url := srv.URL + "/sessions/" + binding.RepowireSessionID + "/controls/resume"
	dry := postJSON(t, url, map[string]any{"dry_run": true})
	if dry.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(dry.Body)
		t.Fatalf("dry run = %d %s", dry.StatusCode, raw)
	}
	body := decodeBody(t, dry)
	if dry.StatusCode != http.StatusOK || body["capability"] != "active_executor" || body["status"] != "active_executor" || body["executor_peer_id"] != peerID {
		t.Fatalf("dry run = %d %+v", dry.StatusCode, body)
	}
	if real := postJSON(t, url, map[string]any{"dry_run": false}); real.StatusCode != http.StatusConflict {
		t.Fatalf("a real resume of a live session = %d, want 409", real.StatusCode)
	}
}
