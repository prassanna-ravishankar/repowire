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
	ct := &stopContainer{evidence: map[string]*PlaceEvidence{
		"%5": {PlaceID: "%5", SessionName: "1", Label: "1:work", CurrentPath: path, RootPID: 1},
	}}
	own := NewFileOwnership("test-host", ct.Probe)
	own.MarkSpawned(LocalPane("%5"), 0)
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

// twoServers is a tmux container over two servers whose panes share ids: a
// read or a stop reaches exactly the server the place names.
type twoServers struct {
	stopContainer
	panes   map[proto.Pane]*PlaceEvidence
	stopped []proto.Pane
}

func (c *twoServers) Probe(place proto.Pane) (*PlaceEvidence, error) {
	ev, ok := c.panes[proto.Pane{Socket: proto.CanonicalSocket(place.Socket), ID: place.ID}]
	if !ok {
		return nil, nil
	}
	read := *ev
	if !place.Same(LocalPane(place.ID)) {
		read.Server = place.Socket
	}
	return &read, nil
}

func (c *twoServers) Stop(place proto.Pane) bool {
	c.stopped = append(c.stopped, place)
	return true
}

// A peer on another tmux server is stopped there when that server's live
// pane metadata names it: the stop reaches that server's pane, never the
// daemon's own pane with the same id, however well that one is proven
// (#1400). Without such metadata it is refused, and nothing stops. A peer
// that never named its server is asked to rehook first.
func TestAPeerOnAnotherServerIsStoppedThereOnlyOnItsOwnProof(t *testing.T) {
	setup := func(t *testing.T, socket *string, metaThere bool) (*SpawnService, *twoServers, *proto.Peer) {
		_, ct, p, own := foreignFixture(t, socket)
		ev := *ct.evidence["%5"]
		ev.RootPID = os.Getpid() // the agent (this process) is the pane's root
		ts := &twoServers{panes: map[proto.Pane]*PlaceEvidence{
			{Socket: proto.CanonicalSocket(*localSocket()), ID: "%5"}: &ev,
			{Socket: proto.CanonicalSocket(otherServer), ID: "%5"}:    &ev,
		}}
		if metaThere {
			// The other server's hook metadata, naming the pane it was written for.
			there := proto.Pane{Socket: otherServer, ID: "%5"}
			raw, _ := json.Marshal(map[string]any{"peer_id": string(p.PeerID), "agent_pid": os.Getpid(), "tmux_socket": there.Socket, "pane_id": there.ID})
			if err := os.WriteFile(hooks.WSHookMetaPath(there), raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return NewSpawnService(ts, own, nil, nil), ts, p
	}
	other := otherServer
	t.Run("its metadata there names it", func(t *testing.T) {
		svc, ts, p := setup(t, &other, true)
		out := svc.StopProven(NewProcessControl(), p, "")
		if !out.Stopped || len(ts.stopped) != 1 || !ts.stopped[0].Same(proto.Pane{Socket: otherServer, ID: "%5"}) {
			t.Fatalf("stop = %+v, stopped %v; want %%5 on %s only", out, ts.stopped, otherServer)
		}
		if out.Proof.Mode != "verified_pane_metadata" {
			t.Fatalf("proven by %q: only the pane's own metadata proves another server's pane", out.Proof.Mode)
		}
	})
	for _, tc := range []struct {
		name   string
		socket *string
		want   string
	}{
		{"no metadata there names it", &other, "missing_pane_metadata"},
		{"no server named", nil, "rehook_first"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, ts, p := setup(t, tc.socket, false)
			out := svc.StopProven(NewProcessControl(), p, "")
			if out.Stopped || len(ts.stopped) != 0 || out.Proof.ErrCode != tc.want || out.Proof.Hint == "" {
				t.Fatalf("stop = %+v, stopped %v; want %s with a hint and no stop", out, ts.stopped, tc.want)
			}
		})
	}
	// The control: the same peer on the daemon's own server is proven by its
	// ownership, and stopped on the daemon's own server.
	svc, ts, p := setup(t, nil, false)
	local := localSocket()
	p.TmuxSocket = local
	out := svc.StopProven(NewProcessControl(), p, "")
	if !out.Stopped || len(ts.stopped) != 1 || !ts.stopped[0].Same(LocalPane("%5")) {
		t.Fatalf("own server's peer: %+v, stopped %v", out, ts.stopped)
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
	own.MarkSpawned(proto.Pane{Socket: otherServer, ID: "%6"}, 0)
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
	ct := &stopContainer{evidence: map[string]*PlaceEvidence{
		"%5": {PlaceID: "%5", SessionName: "1", Label: "1:work", CurrentPath: path, RootPID: 1},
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
