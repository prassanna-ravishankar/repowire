package service

import (
	"errors"
	"os"
	"os/exec"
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
	n    int // probes asked
}

func (s *switchProbe) set(err error, gone bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err, s.gone = err, gone
}

func (s *switchProbe) probe(place proto.Pane) (*PlaceEvidence, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n++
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
		"a recorded pane is not proven or called dead, and is asked once": func(t *testing.T) {
			own, sp := setup(t)
			sp.mu.Lock()
			sp.n = 0
			sp.mu.Unlock()
			if v := own.ValidateForPeer(peer(true)); v.OK || !errors.Is(v.Unanswered, silent) || v.Record == nil || v.Record.PaneID != pane {
				t.Fatalf("validate = %+v", v)
			}
			if sp.n != 1 {
				t.Fatalf("the silent pane was asked %d times, want once", sp.n)
			}
		},
		"a pane known only by ownership is not proven or called dead": func(t *testing.T) {
			own, _ := setup(t)
			if v := own.ValidateForPeer(peer(false)); v.OK || !errors.Is(v.Unanswered, silent) || v.Record == nil || v.Record.PaneID != pane {
				t.Fatalf("validate = %+v", v)
			}
		},
		"a stale pane read gone does not outweigh a candidate that did not answer": func(t *testing.T) {
			own, sp := setup(t)
			sp.set(nil, false)
			stale := "%9"
			own.probe = func(place proto.Pane) (*PlaceEvidence, error) {
				if place.ID == stale {
					return nil, nil
				}
				return nil, silent
			}
			p := peer(false)
			p.PaneID = &stale
			if v := own.ValidateForPeer(p); v.OK || !errors.Is(v.Unanswered, silent) || v.Record == nil || v.Record.PaneID != pane {
				t.Fatalf("validate = %+v, want the unanswered candidate", v)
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
		"with the daemon's server unknown on a non-answer, a record is unread and the proof retryable": func(t *testing.T) {
			t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
			sp := &switchProbe{}
			own := NewFileOwnership("host", sp.probe)
			own.Record(OwnershipRecord{PaneID: pane, PeerID: &bound, Path: "/p", Backend: "claude-code", Circle: "c", Role: "agent", TmuxSession: "s:w", TmuxSocket: *localSocket()})
			socket, unread := LocalServerSocket, LocalServerUnread
			t.Cleanup(func() { LocalServerSocket, LocalServerUnread = socket, unread })
			LocalServerSocket = func() string { return "" }
			LocalServerUnread = func() error { return silent }
			if v := own.ValidateForPeer(peer(false)); v.OK || !errors.Is(v.Unanswered, silent) {
				t.Fatalf("validate = %+v, want unread", v)
			}
			svc := NewSpawnService(placementTmux{}, own, nil, nil)
			for _, withPane := range []bool{true, false} {
				if proof := svc.DestructivePaneProof(NewProcessControl(), peer(withPane)); proof.OK || !proof.Retryable {
					t.Fatalf("pane recorded %v: proof = %+v, want a retryable refusal", withPane, proof)
				}
			}
		},
	}
	for name, run := range cases {
		t.Run(name, run)
	}
}

// A rex window is gone only when rex listed every session and none has it; a
// session that went unread is no answer (#1496 review).
func TestARexWindowIsGoneOnlyOnACompleteListing(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
case "$*" in
*"ls --json"*) if [ -e "` + dir + `/nolist" ]; then printf '{}'; exit 0; fi; printf '{"sessions":[{"session_id":"session:1"}]}' ;;
*"inspect session:1"*) if [ -e "` + dir + `/fail" ]; then echo "connection reset" >&2; exit 1; fi; printf '{"windows":[]}' ;;
*) exit 2 ;;
esac
`
	if err := os.WriteFile(dir+"/rex", []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REX_BIN_DIR", dir)
	if ev, err := rexEvidence("window:01a27fb9-0000-7000-8000-000000000000"); ev != nil || err != nil {
		t.Fatalf("a window no session has = %+v %v, want gone", ev, err)
	}
	if err := os.WriteFile(dir+"/fail", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if ev, err := rexEvidence("window:01a27fb9-0000-7000-8000-000000000000"); ev != nil || err == nil {
		t.Fatalf("with a session unread = %+v %v, want no answer", ev, err)
	}
	if err := os.WriteFile(dir+"/nolist", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if ev, err := rexEvidence("window:01a27fb9-0000-7000-8000-000000000000"); ev != nil || err == nil {
		t.Fatalf("with no sessions array = %+v %v, want no answer", ev, err)
	}
}

// tmux saying no server runs is an answer; any other failure to name the
// daemon's server is none (#1496 review).
func TestTmuxServerUnread(t *testing.T) {
	run := func(script string) ([]byte, error) { return exec.Command("sh", "-c", script).Output() }
	out, err := run(`echo "no server running on /tmp/tmux-0/default" >&2; exit 1`)
	if got := tmuxServerUnread(err, out); got != nil {
		t.Fatalf("no server = %v, want an answer", got)
	}
	out, err = run(`echo "server exited unexpectedly" >&2; exit 1`)
	if got := tmuxServerUnread(err, out); got == nil {
		t.Fatal("a failure read as no server")
	}
}

// Only a place running a program is runtime evidence: an exited rex block
// (root pid 0) is not (#1496 review).
func TestOnlyARunningPlaceIsEvidence(t *testing.T) {
	var none *PlaceEvidence
	for ev, want := range map[*PlaceEvidence]bool{none: false, {Kind: "rex"}: false, {Kind: "rex", RootPID: 7}: true} {
		if got := ev.Running(); got != want {
			t.Errorf("%+v running = %v, want %v", ev, got, want)
		}
	}
}

// The probe asks the pane's own recorded server (#1496 review): a peer on
// another local server is read there, so its pane reads gone when that
// server says none runs. The fake tmux contacts no server; it answers as a
// tmux whose -S socket has no server would, and as the default server
// otherwise.
func TestTheProbeAsksTheRecordedServer(t *testing.T) {
	dir := t.TempDir()
	recorded := dir + "/other/tmux-0/default"
	script := `#!/bin/sh
while [ "$1" = -u ]; do shift; done
if [ "$1" = -S ]; then echo "no server running on $2" >&2; exit 1; fi
echo "` + dir + `/default\t%3\t" ; exit 0
`
	if err := os.WriteFile(dir+"/tmux", []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if ev, err := (tmuxContainer{}).Probe(proto.Pane{Socket: recorded, ID: "%3"}); ev != nil || err != nil {
		t.Fatalf("a pane whose own server is not running = %+v %v, want gone", ev, err)
	}
}

// A kill names the daemon's own server, the one every proof reads: a bare
// tmux that now reaches another server is never what kills (#1496 review).
// The fake tmux contacts no server; it succeeds only for that socket.
func TestAKillNamesTheServerItsProofRead(t *testing.T) {
	dir := t.TempDir()
	own := dir + "/own/tmux-0/default"
	script := `#!/bin/sh
echo "$*" >> "` + dir + `/calls"
while [ "$1" = -u ]; do shift; done
[ "$1" = -S ] && [ "$2" = "` + own + `" ] && [ "$3" = kill-pane ] && exit 0
exit 1
`
	if err := os.WriteFile(dir+"/tmux", []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	socket := LocalServerSocket
	t.Cleanup(func() { LocalServerSocket = socket })
	LocalServerSocket = func() string { return own }
	if !(tmuxContainer{}).Stop("%3") {
		t.Fatal("a kill on the daemon's own server did not name it")
	}
	_ = os.Remove(dir + "/calls")
	LocalServerSocket = func() string { return "" }
	if (tmuxContainer{}).Stop("%3") {
		t.Fatal("a kill ran with the daemon's server not identified")
	}
	if calls, _ := os.ReadFile(dir + "/calls"); len(calls) != 0 {
		t.Fatalf("tmux was run with the daemon's server not identified: %s", calls)
	}
}
