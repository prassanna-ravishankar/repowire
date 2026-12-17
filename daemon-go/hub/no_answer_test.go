package hub

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// fakeTmuxOnPath puts a tmux on this test process's PATH whose every call
// runs body. It never reaches a real server.
func fakeTmuxOnPath(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A hook's hold on its pane stands while tmux does not answer for the pane:
// only the pane's own server saying it is gone lapses it (#1496).
func TestAHoldStandsWhileTmuxDoesNotAnswer(t *testing.T) {
	h := newTestHub(t)
	pane := proto.Pane{Socket: service.TestDaemonSocket, ID: "%7"}
	fakeTmuxOnPath(t, "echo 'server busy' >&2; exit 1")
	if h.paneGone(pane) {
		t.Fatal("a pane tmux did not answer for read gone")
	}
	fakeTmuxOnPath(t, "echo \"no server running on "+service.TestDaemonSocket+"\" >&2; exit 1")
	if !h.paneGone(pane) {
		t.Fatal("a pane whose own server is not running did not read gone")
	}
	// A pane on another server is read there (-S), and is gone only by that
	// server's word: the daemon's own server being down says nothing of it.
	other := proto.Pane{Socket: "/nonexistent-repowire-test/other/tmux-0/default", ID: "%7"}
	if h.paneGone(other) {
		t.Fatal("another server's pane read gone by the daemon's own server's word")
	}
	fakeTmuxOnPath(t, `[ "$2" = -S ] && [ "$3" = "`+other.Socket+`" ] && { echo "no server running on $3" >&2; exit 1; }; echo 'wrong server' >&2; exit 1`)
	if !h.paneGone(other) {
		t.Fatal("another server's pane did not read gone when its own server is not running")
	}
	if h.paneGone(proto.Pane{ID: "%7"}) {
		t.Fatal("a pane on an unknown server read gone")
	}
}

// A connect whose pane tmux did not answer for is not refused for it: the
// agent-in-pane check needs the pane read, and a non-answer decides nothing
// (#1496).
func TestAConnectIsNotRefusedOnANonAnswer(t *testing.T) {
	h := newTestHub(t)
	tmux := &fakeTmux{evidence: map[string]*service.PlaceEvidence{}, unanswered: errors.New("tmux did not answer: signal: killed")}
	h.WithSpawn(service.NewSpawnService(tmux, service.NewFileOwnership("test-host", tmux.Probe), nil, nil), nil, nil, "test-host", proto.CircleBoundarySession)
	pid := 4242
	if code := h.paneConnectRefusal(context.Background(), "%7", &pid, nil, "0.24.0", false); code != "" {
		t.Fatalf("refused %q on a non-answer", code)
	}
}
