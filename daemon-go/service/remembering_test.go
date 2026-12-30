package service

import (
	"errors"
	"os"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
)

// switchTmux is a Container whose probe is sp's.
type switchTmux struct {
	placementTmux
	sp *switchProbe
}

func (c switchTmux) Probe(place proto.Pane) (*PlaceEvidence, error) { return c.sp.probe(place) }

// Within one destructive control, a place whose server did not answer is
// asked once: two candidate records for a peer with no pane, both silent,
// cost the adoption and the proof two reads, not four (#1510).
func TestAControlAsksASilentPlaceOnce(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	silent := errors.New("tmux did not answer: signal: killed")
	self := os.Getpid()
	bound := "repow-1-cccc"
	sp := &switchProbe{}
	own := NewFileOwnership("host", sp.probe)
	for _, pane := range []string{"%5", "%6"} {
		own.Record(OwnershipRecord{PaneID: pane, PeerID: &bound, Path: "/p", Backend: "claude-code", Circle: "c", Role: "agent", TmuxSession: "s:w"})
	}
	svc := NewSpawnService(switchTmux{sp: sp}, own, nil, nil)
	peer := &proto.Peer{PeerID: proto.PeerID(bound), Backend: proto.AgentClaudeCode, Circle: "c", Path: "/p", Role: proto.RoleAgent, TmuxSocket: localSocket(), AgentPID: &self}
	sp.set(silent, false)

	view := svc.Remembering()
	if v := view.Ownership().ValidateForPeer(peer); v.OK || !errors.Is(v.Unanswered, silent) {
		t.Fatalf("adoption = %+v", v)
	}
	proof := view.DestructivePaneProof(NewProcessControl(), peer)
	if proof.OK || !proof.Retryable || proof.ErrCode != "tmux_unavailable" {
		t.Fatalf("proof = %+v", proof)
	}
	sp.mu.Lock()
	n := sp.n
	sp.mu.Unlock()
	if n != 2 {
		t.Fatalf("the control asked %d times, want 2 (each silent place once)", n)
	}
}

// An answer is not remembered: each read asks again, since an answer can go
// stale while a control waits (a pane tmux reused) and must not be acted on.
func TestAControlReadsAnAnsweringPlaceAfresh(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	sp := &switchProbe{}
	view := NewSpawnService(switchTmux{sp: sp}, NewFileOwnership("host", sp.probe), nil, nil).Remembering()
	place := LocalPane("%5")
	for i := 0; i < 2; i++ {
		if ev, err := view.Container().Probe(place); err != nil || ev == nil {
			t.Fatalf("read %d: %v %v", i, ev, err)
		}
	}
	sp.mu.Lock()
	n := sp.n
	sp.mu.Unlock()
	if n != 2 {
		t.Fatalf("an answering place was asked %d times, want 2", n)
	}
}

// A peer with a pane: the adoption's read of it and the proof's (through the
// container) are one read when tmux is silent.
func TestAControlAsksASilentPaneOnce(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	silent := errors.New("tmux did not answer: signal: killed")
	self := os.Getpid()
	bound, pane := "repow-1-cccc", "%5"
	sp := &switchProbe{}
	own := NewFileOwnership("host", sp.probe)
	own.Record(OwnershipRecord{PaneID: pane, PeerID: &bound, Path: "/p", Backend: "claude-code", Circle: "c", Role: "agent", TmuxSession: "s:w"})
	svc := NewSpawnService(switchTmux{sp: sp}, own, nil, nil)
	peer := &proto.Peer{PeerID: proto.PeerID(bound), Backend: proto.AgentClaudeCode, Circle: "c", Path: "/p", Role: proto.RoleAgent, PaneID: &pane, TmuxSocket: localSocket(), AgentPID: &self}
	sp.set(silent, false)
	view := svc.Remembering()
	_ = view.Ownership().ValidateForPeer(peer)
	if proof := view.DestructivePaneProof(NewProcessControl(), peer); !proof.Retryable {
		t.Fatalf("proof = %+v", proof)
	}
	sp.mu.Lock()
	n := sp.n
	sp.mu.Unlock()
	if n != 1 {
		t.Fatalf("the control asked the silent pane %d times, want once", n)
	}
}
