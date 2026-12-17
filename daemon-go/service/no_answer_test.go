package service

import (
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
)

// switchProbe answers every place with live evidence (or gone when gone is
// set), or with err when set: a place's server that did not answer.
type switchProbe struct {
	mu   sync.Mutex
	err  error
	gone bool
}

func (s *switchProbe) set(err error, gone bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err, s.gone = err, gone
}

func (s *switchProbe) probe(place proto.Pane) (*PlaceEvidence, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.err != nil:
		return nil, s.err
	case s.gone:
		return nil, nil
	}
	return &PlaceEvidence{Kind: "tmux", PlaceID: place.ID, Label: "s:w", CurrentPath: "/p", RootPID: os.Getpid()}, nil
}

// A place whose server did not answer decides nothing in the service layer
// (#1496): ownership is neither proven nor refused as dead, a record is never
// pruned, registration is refused for a retry, and a window spawn waits. Each
// case says what a non-answer must not do.
func TestANonAnswerDecidesNothingInTheServiceLayer(t *testing.T) {
	silent := errors.New("tmux did not answer: signal: killed")
	self := os.Getpid()
	pane := "%5"
	bound := "repow-1-cccc"
	peer := func(withPane bool) *proto.Peer {
		p := &proto.Peer{PeerID: proto.PeerID(bound), Backend: proto.AgentClaudeCode, Circle: "c", Path: "/p", Role: proto.RoleAgent, TmuxSocket: localSocket(), AgentPID: &self}
		if withPane {
			p.PaneID = &pane
		}
		return p
	}
	setup := func(t *testing.T) (*fileOwnership, *switchProbe) {
		t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
		sp := &switchProbe{}
		own := NewFileOwnership("host", sp.probe)
		own.Record(OwnershipRecord{PaneID: pane, PeerID: &bound, Path: "/p", Backend: "claude-code", Circle: "c", Role: "agent", TmuxSession: "s:w"})
		if v := own.ValidateForPeer(peer(true)); !v.OK {
			t.Fatalf("answered: %s (%s)", v.Error, v.Hint)
		}
		sp.set(silent, false)
		return own, sp
	}
	cases := map[string]func(t *testing.T){
		"a recorded pane is not proven or called dead": func(t *testing.T) {
			own, _ := setup(t)
			if v := own.ValidateForPeer(peer(true)); v.OK || !errors.Is(v.Unanswered, silent) || v.Record == nil || v.Record.PaneID != pane {
				t.Fatalf("validate = %+v", v)
			}
		},
		"a pane known only by ownership is not proven or called dead": func(t *testing.T) {
			own, _ := setup(t)
			if v := own.ValidateForPeer(peer(false)); v.OK || !errors.Is(v.Unanswered, silent) || v.Record == nil || v.Record.PaneID != pane {
				t.Fatalf("validate = %+v", v)
			}
		},
		"a record is not pruned": func(t *testing.T) {
			own, sp := setup(t)
			if n := own.PruneDead(); n != 0 {
				t.Fatalf("pruned %d records on a non-answer", n)
			}
			sp.set(nil, false)
			if v := own.ValidateForPeer(peer(true)); !v.OK {
				t.Fatalf("the record did not survive: %s", v.Error)
			}
			sp.set(nil, true) // the server's own word that the pane is gone prunes it
			if n := own.PruneDead(); n != 1 {
				t.Fatalf("a gone pane pruned %d records, want 1", n)
			}
		},
		"registration is refused for a retry, not as dead": func(t *testing.T) {
			own, _ := setup(t)
			if v := own.ValidateBootstrap(LocalPane(pane)); v.OK || !errors.Is(v.Unanswered, silent) || v.Error == "pane_not_live" {
				t.Fatalf("bootstrap = %+v", v)
			}
		},
		"a window spawn waits": func(t *testing.T) {
			svc := NewSpawnService(placementTmux{unanswered: silent}, nil, nil, nil).WithCircleBoundary(proto.CircleBoundaryWindow)
			var spawnErr *SpawnError
			if _, err := svc.PrepareSpawn(SpawnConfig{Circle: "window-7"}); !errors.As(err, &spawnErr) || spawnErr.Status != 503 {
				t.Fatalf("PrepareSpawn = %v, want a 503", err)
			}
		},
		"a proof by ownership is a retryable refusal naming the escape": func(t *testing.T) {
			own, _ := setup(t)
			svc := NewSpawnService(placementTmux{unanswered: silent}, own, nil, nil)
			for _, withPane := range []bool{true, false} {
				proof := svc.DestructivePaneProof(NewProcessControl(), peer(withPane))
				if proof.OK || !proof.Retryable || proof.ErrCode != "tmux_unavailable" || proof.PaneID != pane || !strings.Contains(proof.Hint, "repowire peers unregister "+bound) {
					t.Fatalf("pane recorded %v: proof = %+v", withPane, proof)
				}
			}
		},
	}
	for name, run := range cases {
		t.Run(name, run)
	}
}
