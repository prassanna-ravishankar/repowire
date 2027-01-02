package peer

import (
	"context"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

// A peer whose socket attaches while lazy repair probes runtime evidence off
// the lock is not demoted: the demote pass re-checks the socket under the lock.
func TestDemoteDisconnectedRechecksTheSocketAfterTheProbe(t *testing.T) {
	ctx := context.Background()
	transport := &pingTransport{connected: map[proto.PeerID]bool{}}
	r, _ := newRegistryWith(t, transport, fakeLive{alive: map[int]bool{}})
	pane := "%7"
	id, _, err := r.AllocateAndRegister(ctx, AllocateParams{Circle: "c", Backend: proto.AgentClaudeCode, Path: ptr("/w"), PaneID: &pane, Machine: "m", Role: proto.RoleAgent})
	if err != nil {
		t.Fatal(err)
	}
	r.WithReconciliation(nil, nil, runtimeProbeFunc(func(*proto.Peer) bool {
		transport.mu.Lock()
		transport.connected[id] = true // the socket attaches mid-probe
		transport.mu.Unlock()
		return false
	}), 0, 0)

	r.LazyRepair(ctx)

	if p, _ := r.GetPeer(id); p.Status != proto.StatusOnline {
		t.Fatalf("status = %s, want online", p.Status)
	}
}

// A WebSocket connect registers its peer before attaching the socket; lazy
// repair (which that connect starts) must not demote it in between, and judges
// it by its socket again once attached (#569).
func TestLazyRepairSparesAPeerWhoseSocketIsAttaching(t *testing.T) {
	ctx := context.Background()
	transport := &pingTransport{connected: map[proto.PeerID]bool{}}
	r, _ := newRegistryWith(t, transport, fakeLive{alive: map[int]bool{}})
	id, _, err := r.AllocateAndRegister(ctx, AllocateParams{AttachingSocket: true, Circle: "c", Backend: proto.AgentClaudeCode, Path: ptr("/w"), Machine: "m", Role: proto.RoleAgent})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Attaching(id) {
		t.Fatal("want attaching after a socket registration")
	}
	// A registration without a socket (HTTP) meanwhile keeps the window closed.
	if _, _, err := r.AllocateAndRegister(ctx, AllocateParams{ClaimedPeerID: &id, Circle: "c", Backend: proto.AgentClaudeCode, Path: ptr("/w"), Machine: "m", Role: proto.RoleAgent}); err != nil || !r.Attaching(id) {
		t.Fatalf("re-register: err=%v attaching=%v, want still attaching", err, r.Attaching(id))
	}
	r.LazyRepair(ctx)
	if p, _ := r.GetPeer(id); p.Status != proto.StatusOnline {
		t.Fatalf("attaching: status = %s, want online", p.Status)
	}

	r.SocketAttached(id, 1) // the attach failed to stick: no socket after all
	r.repairMu.Lock()
	r.lastRepair = time.Time{}
	r.repairMu.Unlock()
	r.LazyRepair(ctx)
	if p, _ := r.GetPeer(id); p.Status != proto.StatusOffline {
		t.Fatalf("attached without a socket: status = %s, want offline", p.Status)
	}
}

// A peer whose pane's server did not answer is left as it is by every lazy
// repair pass (#1496): a disconnected online peer is not demoted, and an
// offline one past the reap TTL is neither reaped nor reported as having
// evidence. Once the server answers that the pane is gone, both proceed.
func TestLazyRepairLeavesAPeerWhosePaneDidNotAnswer(t *testing.T) {
	ctx := context.Background()
	transport := &pingTransport{connected: map[proto.PeerID]bool{}, pongs: map[proto.PeerID][]map[string]any{}}
	r, store := newRegistryWith(t, transport, fakeLive{alive: map[int]bool{}})
	paneA, paneB := "%7", "%8"
	online, _, err := r.AllocateAndRegister(ctx, AllocateParams{Circle: "c", Backend: proto.AgentClaudeCode, Path: ptr("/w"), PaneID: &paneA, Machine: "m", Role: proto.RoleAgent})
	if err != nil {
		t.Fatal(err)
	}
	offline, _, err := r.AllocateAndRegister(ctx, AllocateParams{Circle: "c", Backend: proto.AgentClaudeCode, Path: ptr("/v"), PaneID: &paneB, Machine: "m", Role: proto.RoleAgent})
	if err != nil {
		t.Fatal(err)
	}
	probe := fakeProbe{evidence: map[proto.PeerID]bool{}, unanswered: map[proto.PeerID]bool{online: true, offline: true}}
	r.WithReconciliation(newFakeAsks(), &fakeDelivery{}, probe, 0, 0)
	r.ConfigureDurations(0, 30*time.Minute)
	if _, err := r.MarkOffline(ctx, offline, false); err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-time.Hour)
	r.mu.Lock()
	r.peers[offline].peer.LastSeen = &old
	r.mu.Unlock()

	r.demoteDisconnected(ctx)
	r.reapDangling(ctx)
	if p, _ := r.GetPeer(online); p.Status != proto.StatusOnline {
		t.Fatalf("a peer whose pane did not answer was demoted: %s", p.Status)
	}
	if p, ok := r.GetPeer(offline); !ok || p.Status != proto.StatusOffline {
		t.Fatalf("a peer whose pane did not answer was reaped: %+v", p)
	}
	if n := len(eventsOfType(store, "offline_peer_still_has_runtime_evidence")); n != 0 {
		t.Fatalf("a non-answer was reported as evidence %d times", n)
	}

	delete(probe.unanswered, online) // its server answers: no pane
	delete(probe.unanswered, offline)
	r.demoteDisconnected(ctx)
	r.reapDangling(ctx)
	if p, _ := r.GetPeer(online); p.Status != proto.StatusOffline {
		t.Fatalf("an answered dead pane was not demoted: %s", p.Status)
	}
	if _, ok := r.GetPeer(offline); ok {
		t.Fatal("an answered dead pane was not reaped")
	}
}

// The end of a socket takes its peer offline, unless a newer socket is
// attached or a connect is about to attach one (#1617).
func TestSocketDetachedLeavesAPeerWithANewerSocket(t *testing.T) {
	r, _ := newRegistry(t)
	ctx := context.Background()
	path := "/w/a"
	params := AllocateParams{Circle: "c", Backend: proto.AgentOpenCode, Path: &path, Role: proto.RoleAgent, AttachingSocket: true}
	id, _, err := r.AllocateAndRegister(ctx, params)
	if err != nil {
		t.Fatal(err)
	}
	want := func(when string, status proto.PeerStatus) {
		t.Helper()
		if p, _ := r.GetPeer(id); p.Status != status {
			t.Fatalf("%s: %s, want %s", when, p.Status, status)
		}
	}
	r.SocketAttached(id, 1)
	params.ClaimedPeerID = &id
	if again, _, err := r.AllocateAndRegister(ctx, params); err != nil || again != id {
		t.Fatalf("reconnect = %s, %v; want %s", again, err, id)
	}
	r.SocketDetached(ctx, id, 1)
	want("a reconnect is attaching", proto.StatusOnline)
	r.SocketAttached(id, 2)
	r.SocketDetached(ctx, id, 1)
	want("a newer socket is attached", proto.StatusOnline)
	r.SocketDetached(ctx, id, 2)
	want("the newest socket ended", proto.StatusOffline)
}
