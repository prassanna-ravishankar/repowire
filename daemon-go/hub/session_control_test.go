package hub

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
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

// #1581: a resume's message reaches the resumed runtime. It is held for the
// pane the resume launched, as a restart's message is: ordinary mail, not a
// brief.
func TestAResumeHoldsItsMessageForTheResumedRuntime(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	// Never a running daemon's ownership file or hint queue.
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	t.Setenv("REPOWIRE_CACHE_DIR", t.TempDir())
	s := newInboxStack(t)
	tmux := &fakeTmux{spawnResult: service.SpawnResult{DisplayName: "worker", TmuxSession: "1:worker", PaneID: "%77"}}
	root := t.TempDir()
	svc := newHermeticSpawnService(t, tmux, service.NewFileOwnership("test-host", tmux.Probe), map[proto.AgentType]string{proto.AgentClaudeCode: "claude"}, []string{root})
	s.h.WithSpawn(svc, s.h.reg, service.NewAskTracker(0), "test-host", proto.CircleBoundarySession)

	path, runtimeID := root, "5e1f0c2a-0000-4000-8000-0000000001ab"
	dir := service.ClaudeProjectDirs(path)[0]
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, runtimeID+".jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	binding, err := s.store.UpsertObservation(context.Background(), state.Observation{Backend: "claude-code", ProjectPath: &path, RuntimeSessionID: &runtimeID,
		Status: state.BindingActive, Metadata: map[string]any{"circle": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	s.h.registerSessionControlRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	resp := postJSON(t, srv.URL+"/sessions/"+binding.RepowireSessionID+"/controls/resume", map[string]any{"dry_run": false, "message": "pick up the review", "from_peer": "human"})
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("resume = %d %s", resp.StatusCode, raw)
	}
	body := decodeBody(t, resp)
	if body["action"] != "spawned" || body["seed_state"] != "awaiting_registration" {
		t.Fatalf("resume = %+v, want the message awaiting the runtime's registration", body)
	}
	held := s.h.seeds.held("%77")
	if held == nil || held.text != "pick up the review" || held.brief || held.from != "human" {
		t.Fatalf("held seed = %+v, want the message, not a brief, from the human", held)
	}
	held.stop()

	// Its sender is checked as a brief's is: free text launches nothing.
	launched := tmux.spawnConfig.Command
	tmux.spawnConfig = service.SpawnConfig{}
	if refused := postJSON(t, srv.URL+"/sessions/"+binding.RepowireSessionID+"/controls/resume", map[string]any{"dry_run": false, "message": "go", "from_peer": "the-boss"}); refused.StatusCode != http.StatusUnprocessableEntity || tmux.spawnConfig.Command != "" {
		t.Fatalf("an unknown sender: %d, launched %q (first launch %q)", refused.StatusCode, tmux.spawnConfig.Command, launched)
	}
}
