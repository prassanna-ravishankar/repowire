package service

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/repowire/repowire/daemon-go/hooks"
	"github.com/repowire/repowire/daemon-go/proto"
)

const otherServer = "/nonexistent-repowire-test/other/tmux-0/default"

// foreignFixture is the daemon's own pane %5, proven every way a destructive
// proof accepts (spawned this life, a durable ownership record, and pane
// metadata naming the peer, whose agent is the pane's root process), and a
// peer that names the same pane id on another tmux server.
func foreignFixture(t *testing.T, socket *string) (*SpawnService, *stopContainer, *proto.Peer, *fileOwnership) {
	t.Helper()
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	path, pid := t.TempDir(), os.Getpid()
	ct := &stopContainer{evidence: map[string]*TmuxPaneEvidence{
		"%5": {PaneID: "%5", SessionName: "1", TmuxSession: "1:work", CurrentPath: path, PanePID: "1", WindowPanes: 1},
	}}
	own := NewFileOwnership("test-host", ct.Probe)
	own.MarkSpawned(LocalPane("%5"))
	peerID := "repow-1-foreign"
	own.Record(OwnershipRecord{PaneID: "%5", Path: path, Backend: string(proto.AgentClaudeCode), Circle: "1",
		Role: string(proto.RoleAgent), TmuxSession: "1:work", PeerID: &peerID})
	writePaneMetaFor(t, LocalPane("%5"), map[string]any{"peer_id": peerID, "agent_pid": pid})
	pane := "%5"
	p := &proto.Peer{PeerID: proto.PeerID(peerID), PaneID: &pane, TmuxSocket: socket, Path: path,
		Backend: proto.AgentClaudeCode, Circle: "1", Role: proto.RoleAgent, AgentPID: &pid}
	return NewSpawnService(ct, own, nil, nil), ct, p, own
}

func writePaneMetaFor(t *testing.T, pane proto.Pane, meta map[string]any) {
	t.Helper()
	meta["tmux_socket"], meta["pane_id"] = pane.Socket, pane.ID
	writePaneMeta(t, hooks.WSHookMetaPath(pane), meta)
}

// A peer whose pane is on another tmux server is refused by name, however
// well the daemon's own pane with that id is proven: the daemon kills on its
// own server, where that id is someone else's (#1399). A peer that never
// named its server is asked to rehook first.
func TestDestructiveProofRefusesAPaneOffTheDaemonsServer(t *testing.T) {
	other := otherServer
	for _, tc := range []struct {
		name   string
		socket *string
		want   string
	}{
		{"another server", &other, "foreign_tmux_server"},
		{"no server named", nil, "rehook_first"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, ct, p, _ := foreignFixture(t, tc.socket)
			out := svc.StopProven(NewProcessControl(), p, "")
			if out.Stopped || len(ct.stopped) != 0 || out.Proof.ErrCode != tc.want || out.Proof.Hint == "" {
				t.Fatalf("stop = %+v, stopped %v; want %s with a hint and no stop", out, ct.stopped, tc.want)
			}
		})
	}
	// The control: the same peer on the daemon's own server is proven.
	svc, _, p, _ := foreignFixture(t, localSocket())
	if proof := svc.DestructivePaneProof(NewProcessControl(), p); proof.ErrCode == "foreign_tmux_server" || proof.ErrCode == "rehook_first" {
		t.Fatalf("own server's peer refused as foreign: %+v", proof)
	}
}

// Spawn ownership is keyed by server and pane, not by the pane id alone, so
// it refuses another server's pane by itself: the gate at the top of the
// destructive proof is defence in depth, not the only check.
func TestOwnershipIsKeyedByServer(t *testing.T) {
	_, _, p, own := foreignFixture(t, nil)
	foreign := proto.Pane{Socket: otherServer, ID: "%5"}
	p.TmuxSocket = &foreign.Socket

	if !own.IsSpawned(LocalPane("%5")) {
		t.Fatal("the daemon's own spawned pane is not spawned")
	}
	if own.IsSpawned(foreign) {
		t.Fatal("another server's %5 counts as spawned by this daemon")
	}
	own.MarkSpawned(proto.Pane{Socket: otherServer, ID: "%6"})
	if own.IsSpawned(LocalPane("%6")) {
		t.Fatal("marking another server's %6 marked the daemon's own")
	}
	if v := own.ValidateForPeer(p); v.OK || v.Error != "foreign_tmux_server" {
		t.Fatalf("ValidateForPeer(foreign) = %+v", v)
	}
	if v := own.ValidateBootstrap(foreign); v.OK || v.Error != "foreign_tmux_server" {
		t.Fatalf("ValidateBootstrap(foreign) = %+v", v)
	}
	own.Forget(foreign)
	if v := own.ValidateBootstrap(LocalPane("%5")); !v.OK || v.Record == nil {
		t.Fatalf("forgetting another server's %%5 dropped the daemon's own record: %+v", v)
	}
	if pids := PeerAgentPIDs(foreign, &proto.Peer{PeerID: p.PeerID}); len(pids) != 0 {
		t.Fatalf("another server's pane read the daemon's pane metadata: %v", pids)
	}
}

// A pane whose only record of its owner is a pre-#1399 hook's bare-numbered
// file is still refused, but by name, with how it heals: the legacy file is
// never proof. A legacy file naming another peer, or none, is the plain
// missing_pane_metadata, and current metadata proves as before (#1467).
func TestALegacyHookMetaIsNamedNotTrusted(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	path, pid := t.TempDir(), os.Getpid()
	ct := &stopContainer{evidence: map[string]*TmuxPaneEvidence{
		"%5": {PaneID: "%5", SessionName: "1", TmuxSession: "1:work", CurrentPath: path, PanePID: "1", WindowPanes: 1},
	}}
	svc := NewSpawnService(ct, NewFileOwnership("test-host", ct.Probe), nil, nil)
	pane := "%5"
	p := &proto.Peer{PeerID: "repow-1-old", PaneID: &pane, TmuxSocket: localSocket(), Path: path,
		Backend: proto.AgentClaudeCode, Circle: "1", Role: proto.RoleAgent, AgentPID: &pid}
	legacy := filepath.Join(home, ".cache", "repowire", "logs", "ws-hook-5.meta.json")
	if err := os.MkdirAll(filepath.Dir(legacy), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ owner, want string }{
		{"repow-1-old", "hook_meta_too_old"},
		{"repow-1-someone-else", "missing_pane_metadata"},
		{"", "missing_pane_metadata"},
	} {
		if err := os.WriteFile(legacy, []byte(`{"peer_id":"`+tc.owner+`","cwd":"`+path+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		out := svc.StopProven(NewProcessControl(), p, "")
		if out.Stopped || len(ct.stopped) != 0 || out.Proof.ErrCode != tc.want || out.Proof.Hint == "" {
			t.Fatalf("legacy owner %q: %+v, stopped %v; want %s with a hint and no stop", tc.owner, out, ct.stopped, tc.want)
		}
	}
	// Current metadata is read first, even beside a legacy file naming the peer.
	if err := os.WriteFile(legacy, []byte(`{"peer_id":"repow-1-old"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	current, _ := json.Marshal(map[string]any{"peer_id": "repow-1-old", "agent_pid": pid,
		"tmux_socket": LocalPane("%5").Socket, "pane_id": "%5"})
	if err := os.WriteFile(hooks.WSHookMetaPath(LocalPane("%5")), current, 0o600); err != nil {
		t.Fatal(err)
	}
	// The current file is read (the agent here is not the pane's process,
	// so it reads stale, not missing or legacy).
	if proof := svc.DestructivePaneProof(NewProcessControl(), p); proof.ErrCode != "pane_metadata_stale" {
		t.Fatalf("current metadata not read past a legacy file: %+v", proof)
	}
}
