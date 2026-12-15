package hub

import (
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

var (
	serverA = "/nonexistent-repowire-test/a/default"
	serverB = "/nonexistent-repowire-test/b/default"
	paneA0  = proto.Pane{Socket: serverA, ID: "%0"}
	paneA1  = proto.Pane{Socket: serverA, ID: "%1"}
	paneB0  = proto.Pane{Socket: serverB, ID: "%0"}
)

func never(proto.PeerID) epochLapse { return lapseNone }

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

// A hold lapses when its peer is offline or its agent exited, checked when a
// connect needs it; a pending epoch survives that (registration leaves the
// peer offline until its new hook connects), and only a peer gone from the
// registry loses it.
func TestAHoldLapsesWithItsPeer(t *testing.T) {
	e := &hookEpochs{}
	connectAs(t, e, "p", paneA0, presents(""), false)
	next := e.mint("p", paneA0, time.Now())
	offline := func(id proto.PeerID) epochLapse {
		if id == "p" {
			return lapseHold
		}
		return lapseNone
	}
	if v := e.judge(epochConnect{peer: "q", pane: paneA0, epoch: presents("")}, offline); v.refuse {
		t.Fatal("an offline peer still held the pane")
	}
	if v := e.judge(epochConnect{peer: "p", pane: paneA0, epoch: presents(next)}, offline); !v.handover {
		t.Fatalf("the pending epoch did not survive offline: %+v", v)
	}
	e.mint("p", paneA1, time.Now())
	e.judge(epochConnect{peer: "r", pane: paneB0, epoch: presents("")}, func(id proto.PeerID) epochLapse {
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
