package service

import (
	"encoding/json"
	"os"
	"strconv"
	"testing"

	"github.com/repowire/repowire/daemon-go/hooks"
	"github.com/repowire/repowire/daemon-go/internal/tmuxtest"
	"github.com/repowire/repowire/daemon-go/proto"
)

// A peer whose pane is on another tmux server is read and stopped on that
// server: the stop reaches its pane, never the daemon's own server's pane
// with the same id, which this daemon spawned (#1400).
func TestAPeerOnAnotherTmuxServerIsStoppedThere(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	theirs := tmuxtest.New(t)
	theirs.Start("-s", "theirs", "sleep 300")
	daemon := tmuxtest.New(t) // a bare tmux reaches this one: the daemon's own
	daemon.Start("-s", "daemon", "sleep 300")
	daemon.Admit(theirs)
	prev := LocalServerSocket
	LocalServerSocket = func() string { return daemon.Socket }
	t.Cleanup(func() { LocalServerSocket = prev })

	read := func(srv *tmuxtest.Server, session, format string) string {
		t.Helper()
		out, err := srv.Run("display-message", "-p", "-t", session+":", format)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	id := read(theirs, "theirs", "#{pane_id}")
	if own := read(daemon, "daemon", "#{pane_id}"); own != id {
		t.Fatalf("the two servers' first panes are %s and %s; the test needs the same id on both", own, id)
	}
	pid, err := strconv.Atoi(read(theirs, "theirs", "#{pane_pid}"))
	if err != nil {
		t.Fatal(err)
	}
	pane := proto.Pane{Socket: theirs.Socket, ID: id}
	peerID := "repow-1-theirs"
	raw, _ := json.Marshal(map[string]any{"peer_id": peerID, "agent_pid": pid, "tmux_socket": pane.Socket, "pane_id": id})
	if err := os.WriteFile(hooks.WSHookMetaPath(pane), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	ct := NewTmuxContainer()
	own := NewFileOwnership("test-host", ct.Probe)
	own.MarkSpawned(LocalPane(id), 0) // the daemon's own pane with that id is proven
	svc := NewSpawnService(ct, own, nil, nil)
	p := &proto.Peer{PeerID: proto.PeerID(peerID), PaneID: &id, TmuxSocket: &pane.Socket,
		Backend: proto.AgentClaudeCode, Circle: "1", Role: proto.RoleAgent, AgentPID: &pid}

	out := svc.StopProven(NewProcessControl(), p, "")
	if !out.Stopped || out.Proof.Mode != "verified_pane_metadata" {
		t.Fatalf("stop = %+v; want stopped on its own metadata", out)
	}
	if _, err := theirs.Run("has-session", "-t", "theirs"); err == nil {
		t.Fatal("the peer's pane on its own server still runs")
	}
	if _, err := daemon.Run("has-session", "-t", "daemon"); err != nil {
		t.Fatalf("the daemon's own pane %s was stopped instead: %v", id, err)
	}
}
