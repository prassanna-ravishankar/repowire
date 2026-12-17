package service

import (
	"os"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
)

func TestValidateBootstrapForgetsRecordFromReusedPaneID(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	path := t.TempDir()
	ownership := NewFileOwnership("host", func(place proto.Pane) (*PlaceEvidence, error) {
		return &PlaceEvidence{
			PlaceID: "%26", SessionName: "current", Label: "current:agent-dj", CurrentPath: path,
		}, nil
	})
	ownership.Record(OwnershipRecord{
		PaneID: "%26", Path: "/old/project", Backend: "codex", Circle: "old", Role: "agent",
		TmuxSession: "old:repowire", Machine: "host",
	})

	got := ownership.ValidateBootstrap(LocalPane("%26"))
	if !got.OK || got.Record != nil || got.Evidence == nil {
		t.Fatalf("reused-pane bootstrap = %#v, want live evidence without stale ownership", got)
	}
	if _, exists := ownership.loadLocked()["%26"]; exists {
		t.Fatal("stale ownership record was not forgotten")
	}
}

func TestValidateBootstrapRejectsMismatchWithinSameSession(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	ownership := NewFileOwnership("host", func(place proto.Pane) (*PlaceEvidence, error) {
		return &PlaceEvidence{
			PlaceID: "%26", SessionName: "mesh", Label: "mesh:renamed", CurrentPath: "/other/project",
		}, nil
	})
	ownership.Record(OwnershipRecord{
		PaneID: "%26", Path: "/expected/project", Backend: "claude-code", Circle: "mesh", Role: "agent",
		TmuxSession: "mesh:original", Machine: "host",
	})

	got := ownership.ValidateBootstrap(LocalPane("%26"))
	if got.OK || got.Error != "pane_identity_mismatch" {
		t.Fatalf("same-session mismatch = %#v, want pane_identity_mismatch", got)
	}
	if _, exists := ownership.loadLocked()["%26"]; !exists {
		t.Fatal("same-session ownership record must remain for fail-loud reconciliation")
	}
}

// A record written before the live tmux server started belongs to a recycled
// pane id. Same session name, different path: without the server-start check
// this is the false-positive pane_identity_mismatch that blocked registration.
func TestValidateBootstrapForgetsRecordOlderThanTmuxServer(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	serverStart := 1790683206.0 // tmux server came up
	ownership := NewFileOwnership("host", func(place proto.Pane) (*PlaceEvidence, error) {
		return &PlaceEvidence{
			PlaceID: "%76", SessionName: "1", Label: "1:turns", CurrentPath: "/work/turn-counting",
			Epoch: serverStart,
		}, nil
	})
	ownership.Record(OwnershipRecord{
		PaneID: "%76", Path: "/work/gen-ui-databook", Backend: "claude-code", Circle: "1", Role: "agent",
		TmuxSession: "1:gen-ui-databook", Machine: "host", CreatedAt: serverStart - 8*24*3600,
	})

	got := ownership.ValidateBootstrap(LocalPane("%76"))
	if !got.OK || got.Record != nil || got.Evidence == nil {
		t.Fatalf("pre-server record bootstrap = %#v, want live evidence without stale ownership", got)
	}
	if _, exists := ownership.loadLocked()["%76"]; exists {
		t.Fatal("record older than the tmux server was not forgotten")
	}

	// Same shape but written after the server started: still a real same-session
	// mismatch and still fail-loud.
	ownership.Record(OwnershipRecord{
		PaneID: "%76", Path: "/work/gen-ui-databook", Backend: "claude-code", Circle: "1", Role: "agent",
		TmuxSession: "1:gen-ui-databook", Machine: "host", CreatedAt: serverStart + 60,
	})
	if got := ownership.ValidateBootstrap(LocalPane("%76")); got.OK || got.Error != "pane_identity_mismatch" {
		t.Fatalf("post-server mismatch = %#v, want pane_identity_mismatch", got)
	}
}

func TestValidateBootstrapDoesNotCompareForeignMachineTimestamps(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	ownership := NewFileOwnership("local", func(place proto.Pane) (*PlaceEvidence, error) {
		return &PlaceEvidence{
			PlaceID: "%76", SessionName: "1", Label: "1:turns", CurrentPath: "/work/turn-counting",
			Epoch: 200,
		}, nil
	})
	ownership.Record(OwnershipRecord{
		PaneID: "%76", Path: "/work/gen-ui-databook", TmuxSession: "1:gen-ui-databook",
		Machine: "remote", CreatedAt: 100,
	})

	got := ownership.ValidateBootstrap(LocalPane("%76"))
	if got.Error != "ownership_machine_mismatch" {
		t.Fatalf("foreign record bootstrap = %#v, want ownership_machine_mismatch", got)
	}
	if _, exists := ownership.loadLocked()["%76"]; !exists {
		t.Fatal("foreign-machine ownership record was deleted using an incomparable timestamp")
	}
}

// TestValidateForPeerSurvivesARoleChange: a pane spawned as an agent whose peer
// later claimed the orchestrator role is still proven by its record bound to
// that peer id. A record that names no peer still needs the role to match.
func TestValidateForPeerSurvivesARoleChange(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	path := t.TempDir()
	ownership := NewFileOwnership("host", func(place proto.Pane) (*PlaceEvidence, error) {
		return &PlaceEvidence{PlaceID: "%14", SessionName: "1", Label: "1:orchestrator", CurrentPath: path}, nil
	})
	pid := "repow-1-orch"
	ownership.Record(OwnershipRecord{
		PaneID: "%14", Path: path, Backend: "claude-code", Circle: "1", Role: "agent",
		TmuxSession: "1:orchestrator", Machine: "host", PeerID: &pid,
	})
	pane := "%14"
	peer := &proto.Peer{PeerID: proto.PeerID(pid), PaneID: &pane, TmuxSocket: localSocket(), Path: path, Backend: "claude-code", Circle: "1", Role: proto.RoleOrchestrator}
	if got := ownership.ValidateForPeer(peer); !got.OK {
		t.Fatalf("a bound record after claim-role = %#v, want OK", got)
	}

	other := proto.PeerID("repow-1-other")
	if got := ownership.validateDirect(&proto.Peer{PeerID: other, PaneID: &pane, TmuxSocket: localSocket(), Path: path, Backend: "claude-code", Circle: "1", Role: proto.RoleOrchestrator}); got.OK {
		t.Fatalf("another peer id = %#v, want refused", got)
	}

	ownership.Record(OwnershipRecord{
		PaneID: "%14", Path: path, Backend: "claude-code", Circle: "1", Role: "agent",
		TmuxSession: "1:orchestrator", Machine: "host",
	})
	if got := ownership.validateDirect(peer); got.OK || got.Error != "ownership_identity_mismatch" {
		t.Fatalf("an unbound record with another role = %#v, want ownership_identity_mismatch", got)
	}

	// A rehydrated peer with no pane id is found through its bound record too.
	ownership.Record(OwnershipRecord{
		PaneID: "%14", Path: path, Backend: "claude-code", Circle: "1", Role: "agent",
		TmuxSession: "1:orchestrator", Machine: "host", PeerID: &pid,
	})
	rehydrated := *peer
	rehydrated.PaneID = nil
	if got := ownership.ValidateForPeer(&rehydrated); !got.OK || got.Record == nil || got.Record.PaneID != "%14" {
		t.Fatalf("a rehydrated peer after claim-role = %#v, want its bound pane", got)
	}
}

// #707: SetRoleForPeer rewrites only records bound to that peer id.
func TestSetRoleForPeerRewritesOnlyBoundRecords(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	own := NewFileOwnership("host", func(place proto.Pane) (*PlaceEvidence, error) {
		return &PlaceEvidence{PlaceID: place.ID, Label: "s:w", CurrentPath: "/p"}, nil
	})
	bound, other := "repow-1-aaaa", "repow-1-bbbb"
	own.Record(OwnershipRecord{PaneID: "%1", PeerID: &bound, Path: "/p", Backend: "claude-code", Circle: "c", Role: "agent", TmuxSession: "s:w"})
	own.Record(OwnershipRecord{PaneID: "%2", PeerID: &other, Path: "/p", Backend: "claude-code", Circle: "c", Role: "agent", TmuxSession: "s:w"})
	own.Record(OwnershipRecord{PaneID: "%3", Path: "/p", Backend: "claude-code", Circle: "c", Role: "agent", TmuxSession: "s:w"})

	if n := own.SetRoleForPeer(&proto.Peer{PeerID: proto.PeerID(bound)}, proto.RoleOrchestrator); n != 1 {
		t.Fatalf("changed %d records, want 1", n)
	}
	if n := own.SetRoleForPeer(&proto.Peer{PeerID: proto.PeerID(bound)}, proto.RoleOrchestrator); n != 0 {
		t.Fatalf("repeat changed %d records, want 0", n)
	}
	if n := own.SetRoleForPeer(&proto.Peer{}, proto.RoleOrchestrator); n != 0 {
		t.Fatalf("empty peer id changed %d records", n)
	}
	want := map[string]string{"%1": "orchestrator", "%2": "agent", "%3": "agent"}
	for pane, role := range want {
		if v := own.ValidateBootstrap(LocalPane(pane)); v.Record == nil || v.Record.Role != role {
			t.Fatalf("%s record = %+v, want role %s", pane, v.Record, role)
		}
	}
}

// #707: most spawned panes have a record that names no peer. A role change
// binds that record to the peer when it proves the peer in every way but the
// role, then updates it; a record that does not prove the peer is left alone.
func TestSetRoleForPeerAdoptsUnboundRecordAtItsPane(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	self := os.Getpid()
	own := NewFileOwnership("host", func(place proto.Pane) (*PlaceEvidence, error) {
		return &PlaceEvidence{PlaceID: place.ID, Label: "s:w", CurrentPath: "/p", RootPID: self}, nil
	})
	own.Record(OwnershipRecord{PaneID: "%5", Path: "/p", Backend: "claude-code", Circle: "c", Role: "agent", TmuxSession: "s:w"})
	own.Record(OwnershipRecord{PaneID: "%6", Path: "/elsewhere", Backend: "claude-code", Circle: "c", Role: "agent", TmuxSession: "s:w"})
	pane5, pane6 := "%5", "%6"
	peer := &proto.Peer{PeerID: "repow-1-cccc", Backend: proto.AgentClaudeCode, Circle: "c", Path: "/p", Role: proto.RoleOrchestrator, PaneID: &pane5, TmuxSocket: localSocket(), AgentPID: &self}

	if n := own.SetRoleForPeer(peer, proto.RoleOrchestrator); n != 1 {
		t.Fatalf("changed %d records, want 1", n)
	}
	v := own.ValidateBootstrap(LocalPane(pane5))
	if v.Record == nil || v.Record.Role != "orchestrator" || v.Record.PeerID == nil || *v.Record.PeerID != "repow-1-cccc" {
		t.Fatalf("%%5 record = %+v, want bound to the peer with role orchestrator", v.Record)
	}
	if got := own.ValidateForPeer(peer); !got.OK {
		t.Fatalf("destructive proof after claim: %s (%s)", got.Error, got.Hint)
	}

	// Same backend, path and circle, but its agent is not in the pane's tree.
	own.Record(OwnershipRecord{PaneID: "%7", Path: "/p", Backend: "claude-code", Circle: "c", Role: "agent", TmuxSession: "s:w"})
	pane7, launchd := "%7", 1
	stranger := *peer
	stranger.PeerID, stranger.PaneID, stranger.AgentPID = "repow-1-eeee", &pane7, &launchd
	if n := own.SetRoleForPeer(&stranger, proto.RoleOrchestrator); n != 0 {
		t.Fatalf("a pane not running the peer's agent changed %d records", n)
	}
	if v := own.ValidateBootstrap(LocalPane(pane7)); v.Record == nil || v.Record.PeerID != nil || v.Record.Role != "agent" {
		t.Fatalf("%%7 record = %+v, want untouched", v.Record)
	}

	other := *peer
	other.PeerID, other.PaneID = "repow-1-dddd", &pane6
	if n := own.SetRoleForPeer(&other, proto.RoleOrchestrator); n != 0 {
		t.Fatalf("a record for another path changed %d records", n)
	}
	if v := own.ValidateBootstrap(LocalPane(pane6)); v.Record == nil || v.Record.PeerID != nil || v.Record.Role != "agent" {
		t.Fatalf("%%6 record = %+v, want untouched", v.Record)
	}
}
