package hub

import (
	"context"
	"os/exec"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

var (
	serverA = "/nonexistent-repowire-test/a/default"
	serverB = "/nonexistent-repowire-test/b/default"
	paneA0  = proto.Pane{Socket: serverA, ID: "%0"}
	paneA1  = proto.Pane{Socket: serverA, ID: "%1"}
	paneB0  = proto.Pane{Socket: serverB, ID: "%0"}
)

func never(proto.PeerID, proto.Pane, bool) epochLapse { return lapseNone }

func presents(epoch string) *string { return &epoch }

// connectAs judges one connect and fails the test on an unexpected verdict.
func connectAs(t *testing.T, e *hookEpochs, peer proto.PeerID, pane proto.Pane, epoch *string, wantRefuse bool) epochVerdict {
	t.Helper()
	v := e.judge(epochConnect{peer: peer, pane: pane, epoch: epoch}, never)
	if v.refuse != wantRefuse {
		got := "accepted"
		if v.refuse {
			got = "refused"
		}
		t.Fatalf("connect for %s on %+v presenting %v: %s", peer, pane, epoch, got)
	}
	return v
}

// A minted epoch is only pending: the hook holding the socket keeps working
// until the new hook connects with it (mutation: handover at register).
func TestAMintedEpochRefusesNothingUntilItsHookConnects(t *testing.T) {
	e := &hookEpochs{}
	now := time.Now()
	old := connectAs(t, e, "p", paneA0, presents(""), false).current
	next := e.mint("p", paneA0, now)
	if next == "" || next == old {
		t.Fatalf("minted %q after %q", next, old)
	}
	connectAs(t, e, "p", paneA0, presents(old), false) // the old hook reconnects
	if v := connectAs(t, e, "p", paneA0, presents(next), false); !v.handover || v.current != next {
		t.Fatalf("the new hook's connect = %+v, want the handover", v)
	}
	connectAs(t, e, "p", paneA0, presents(old), true) // now the old hook is stale
	connectAs(t, e, "p", paneA0, nil, true)           // as is one from before epochs
	connectAs(t, e, "p", paneA0, presents(next), false)
}

// An epoch is the peer's and the pane's: another peer presenting it, or the
// peer presenting it from another pane, hands nothing over (mutation: an
// epoch bound to the pane only).
func TestAnEpochIsBoundToItsPeerAndPane(t *testing.T) {
	e := &hookEpochs{}
	now := time.Now()
	connectAs(t, e, "holder", paneA0, presents(""), false)
	stolen := e.mint("p", paneA0, now)
	if v := connectAs(t, e, "q", paneA0, presents(stolen), true); v.handover {
		t.Fatal("another peer's epoch handed the pane over")
	}
	moved := e.mint("r", paneA0, now)
	if v := connectAs(t, e, "r", paneA1, presents(moved), false); v.handover {
		t.Fatal("an epoch minted for %0 handed over %1")
	}
	if v := connectAs(t, e, "p", paneA0, presents(stolen), false); !v.handover {
		t.Fatal("the epoch's own peer and pane were not handed over")
	}
	connectAs(t, e, "holder", paneA0, presents(""), true) // its hold on the pane ended
}

// With no current epoch, any connect is accepted, one presenting an epoch
// the daemon does not know included: a daemon restart forgets every epoch
// (mutation: an unknown epoch treated as a mismatch).
func TestWithoutACurrentEpochAnUnknownOneIsAccepted(t *testing.T) {
	e := &hookEpochs{}
	if v := connectAs(t, e, "p", paneA0, presents("from-before-a-restart"), false); v.current != "from-before-a-restart" {
		t.Fatalf("current = %q, want the presented epoch kept", v.current)
	}
	connectAs(t, e, "q", paneA1, nil, false)
}

// With a current epoch, only it is accepted: an unknown epoch is not the
// same as none (mutation: an unknown epoch treated as none while a current
// one exists).
func TestWithACurrentEpochOnlyItIsAccepted(t *testing.T) {
	e := &hookEpochs{}
	cur := connectAs(t, e, "p", paneA0, presents(""), false).current
	connectAs(t, e, "p", paneA0, presents("unknown"), true)
	connectAs(t, e, "p", paneA0, presents(""), true)
	connectAs(t, e, "p", paneA0, nil, true)
	connectAs(t, e, "p", paneB0, presents(cur), true) // its epoch, another server's pane
	connectAs(t, e, "p", paneA0, presents(cur), false)
}

// Panes are compared by server and id: a peer on another server's %0, or on
// one whose server is not known, is never refused for a hold on server A's
// %0.
func TestAHoldIsOnOneServersPane(t *testing.T) {
	e := &hookEpochs{}
	connectAs(t, e, "holder", paneA0, presents(""), false)
	connectAs(t, e, "b", paneB0, presents(""), false)
	connectAs(t, e, "unknown", proto.Pane{ID: "%0"}, presents(""), false)
	connectAs(t, e, "legacy", proto.Pane{ID: "%0"}, nil, false)
}

// A hold lapses on evidence its hook is gone (its agent exited, or its pane
// died), asked only of the entries a connect consults; a pending epoch
// survives that (registration leaves the peer offline until its new hook
// connects), and only a peer gone from the registry, or retired, loses it.
func TestAHoldLapsesWithItsPeer(t *testing.T) {
	e := &hookEpochs{}
	connectAs(t, e, "p", paneA0, presents(""), false)
	connectAs(t, e, "s", paneB0, presents(""), false)
	next := e.mint("p", paneA0, time.Now())
	var asked []proto.PeerID
	exited := func(id proto.PeerID, _ proto.Pane, deep bool) epochLapse {
		if deep {
			asked = append(asked, id)
		}
		if id == "p" && deep {
			return lapseHold
		}
		return lapseNone
	}
	if v := e.judge(epochConnect{peer: "q", pane: paneA0, epoch: presents("")}, exited); v.refuse {
		t.Fatal("a peer whose agent exited still held the pane")
	}
	if len(asked) != 1 || asked[0] != "p" {
		t.Fatalf("deep evidence asked of %v, want only the pane's holder", asked)
	}
	if v := e.judge(epochConnect{peer: "p", pane: paneA0, epoch: presents(next)}, exited); !v.handover {
		t.Fatalf("the pending epoch did not survive its agent's exit: %+v", v)
	}
	e.mint("p", paneA1, time.Now())
	e.judge(epochConnect{peer: "r", pane: paneB0, epoch: presents("")}, func(id proto.PeerID, _ proto.Pane, _ bool) epochLapse {
		if id == "p" {
			return lapseAll
		}
		return lapseNone
	})
	if _, stalled := e.stalledSince("p", time.Now().Add(time.Hour)); stalled {
		t.Fatal("a peer gone from the registry kept its pending epoch")
	}
}

// A handover that has not happened is reported after handoverStallAfter.
func TestAStalledHandoverIsReported(t *testing.T) {
	e := &hookEpochs{}
	minted := time.Now()
	e.mint("p", paneA0, minted)
	if _, stalled := e.stalledSince("p", minted.Add(handoverStallAfter)); stalled {
		t.Fatal("stalled at the limit")
	}
	if since, stalled := e.stalledSince("p", minted.Add(handoverStallAfter+time.Second)); !stalled || !since.Equal(minted) {
		t.Fatalf("stalled = %v since %v", stalled, since)
	}
	if e.mint("p", proto.Pane{ID: "%0"}, minted) != "" {
		t.Fatal("minted for a pane whose server is not known")
	}
}

// A hook's own report about its peer counts only from the current hook.
func TestOnlyTheCurrentHookSpeaksForItsPeer(t *testing.T) {
	e := &hookEpochs{}
	if !e.holds("p", "anything") {
		t.Fatal("a peer without epochs refused its hook's report")
	}
	cur := connectAs(t, e, "p", paneA0, presents(""), false).current
	if !e.holds("p", cur) || e.holds("p", "old") || e.holds("p", "") {
		t.Fatal("holds does not follow the current epoch")
	}
}

// The evidence a hold lapses on (#1399, rev 3): the registry's (gone,
// retired) always; the agent's or pane's only when asked deep, and the pane's
// only for a peer with no agent pid. A plain offline is no evidence.
func TestAHoldLapsesOnlyOnEvidence(t *testing.T) {
	h := newTestHub(t)
	ctx := context.Background()
	pane := proto.Pane{Socket: service.TestDaemonSocket, ID: "%42"}
	id := registerSocketPeer(t, h.reg, "/w/evidence", pane.Socket, pane.ID)
	gone := false
	h.paneGoneProbe = func(p proto.Pane) bool {
		if !p.Same(pane) {
			t.Fatalf("pane evidence asked of %+v", p)
		}
		return gone
	}
	if _, err := h.reg.MarkOffline(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	if got := h.epochLapse(id, pane, true); got != lapseNone {
		t.Fatalf("a plain offline lapsed the hold: %v", got)
	}
	gone = true
	if got := h.epochLapse(id, pane, false); got != lapseNone {
		t.Fatalf("a shallow check asked the pane: %v", got)
	}
	if got := h.epochLapse(id, pane, true); got != lapseHold {
		t.Fatalf("a dead pane kept the hold: %v", got)
	}
	if _, err := h.reg.MarkOffline(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if got := h.epochLapse(id, pane, false); got != lapseAll {
		t.Fatalf("a retired peer kept its entry: %v", got)
	}
	if got := h.epochLapse("repow-nobody", pane, false); got != lapseAll {
		t.Fatalf("a peer gone from the registry kept its entry: %v", got)
	}
}

// Only tmux's own answer that a pane is gone counts (#1399, D's review): no
// such pane, or no server on the socket. A timeout, or any other failure, is
// not evidence, and the hold stands (mutation: any error is gone).
func TestOnlyTmuxsAnswerProvesAPaneGone(t *testing.T) {
	run := func(script string, timeout time.Duration) ([]byte, error) {
		cmd, cancel := service.BoundedCommand(timeout, "/bin/sh", "-c", script)
		defer cancel()
		return cmd.Output()
	}
	for _, tc := range []struct {
		name, script string
		timeout      time.Duration
		gone, sure   bool
	}{
		{"the pane", `echo %42`, time.Second, false, true},
		{"no such pane", `echo "can't find pane: %42" >&2; exit 1`, time.Second, true, true},
		{"no server", `echo "no server running on /tmp/tmux-1/default" >&2; exit 1`, time.Second, true, true},
		{"no socket", `echo "error connecting to /tmp/tmux-1/default (No such file or directory)" >&2; exit 1`, time.Second, true, true},
		{"a timeout", `sleep 5`, 100 * time.Millisecond, false, false},
		{"another failure", `echo "server busy" >&2; exit 1`, time.Second, false, false},
	} {
		out, err := run(tc.script, tc.timeout)
		if gone, sure := paneGoneFrom("%42", out, err); gone != tc.gone || sure != tc.sure {
			t.Errorf("%s: gone %v sure %v, want %v %v (err %v)", tc.name, gone, sure, tc.gone, tc.sure, err)
		}
	}
	if gone, sure := paneGoneFrom("%42", nil, exec.ErrNotFound); gone || sure {
		t.Error("tmux not running as a command counted as the pane gone")
	}
}
