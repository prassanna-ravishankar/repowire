package service

import (
	"testing"

	"github.com/repowire/repowire/daemon-go/internal/tmuxtest"
	"github.com/repowire/repowire/daemon-go/proto"
)

// A real tmux names every session a window is in, linked or grouped, in the
// one answer Probe reads, whichever of them it picks as the pane's (#1543).
func TestProbeNamesEverySessionOfALinkedWindow(t *testing.T) {
	srv := tmuxtest.New(t)
	srv.Start("-s", "first", "-n", "work")
	pane, err := srv.Run("display-message", "-p", "-t", "first:work", "#{pane_id}")
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"new-session", "-d", "-s", "second one"},
		{"link-window", "-d", "-s", "first:work", "-t", "second one:"},
		{"new-session", "-d", "-s", "grouped", "-t", "first"},
	} {
		if out, err := srv.Run(args...); err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
	}
	ev, err := tmuxContainer{}.Probe(proto.PaneOf(srv.Socket, pane))
	if err != nil || ev == nil || len(ev.Sessions) != 3 {
		t.Fatalf("Probe = %+v %v, want three sessions", ev, err)
	}
	for _, session := range ev.Sessions {
		if in := ev.In(session); in.SessionName != session || in.Label != session+":work" || in.WindowID != ev.WindowID {
			t.Errorf("In(%q) = %+v", session, in)
		}
	}
	if in := ev.In("fir"); in != ev {
		t.Errorf("In a session it is not in = %+v, want the evidence as it is", in)
	}
}

// tmux before 3.1 does not say which sessions a window is in: the one it names
// stands, whatever circle the agent was in or if it has none yet (#1543).
func TestEvidenceWithoutASessionListStandsAsItIs(t *testing.T) {
	ev := tmuxEvidenceFrom("%7", "first\t@1\twork\t/tmp\t42\t1\t1\t")
	if ev == nil {
		t.Fatal("no evidence")
	}
	for _, session := range []string{"", "first", "second"} {
		if in := ev.In(session); in.SessionName != "first" || in.Label != "first:work" {
			t.Errorf("In(%q) = %+v", session, in)
		}
	}
}
