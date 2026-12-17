package peer

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

// --- reconcile test doubles ---

// fakeAsk is one open ask the fake tracker holds.
type fakeAsk struct {
	CorrelationID string
	FromPeerID    proto.PeerID
	FromPeerName  proto.DisplayName
	ToPeerID      proto.PeerID
	ToPeerName    proto.DisplayName
}

// fakeAsks is an in-memory AskTracker double. Asks are stored by
// correlation_id and mutated under the lock, as the real tracker does.
type fakeAsks struct {
	mu            sync.Mutex
	asks          map[string]*fakeAsk
	forgotten     []proto.PeerID
	evictedTo     int
	closedInbound []ClosedAsk
	expired       map[string]bool // cids whose created_at < ttl cutoff
}

func newFakeAsks() *fakeAsks {
	return &fakeAsks{
		asks:    map[string]*fakeAsk{},
		expired: map[string]bool{},
	}
}

func (f *fakeAsks) add(a fakeAsk) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := a
	f.asks[a.CorrelationID] = &cp
}

func (f *fakeAsks) CloseInboundForPeer(id proto.PeerID, reason string) []ClosedAsk {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []ClosedAsk
	for cid, a := range f.asks {
		if a.ToPeerID == id {
			out = append(out, ClosedAsk{CorrelationID: cid, FromPeerID: a.FromPeerID})
			delete(f.asks, cid)
		}
	}
	f.closedInbound = append(f.closedInbound, out...)
	return out
}

func (f *fakeAsks) EvictExpired() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for cid := range f.expired {
		if _, ok := f.asks[cid]; ok {
			delete(f.asks, cid)
			n++
		}
	}
	f.evictedTo += n
	return n
}

func (f *fakeAsks) ForgetPeer(id proto.PeerID) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forgotten = append(f.forgotten, id)
	n := 0
	for cid, a := range f.asks {
		if a.ToPeerID == id || a.FromPeerID == id {
			delete(f.asks, cid)
			n++
		}
	}
	return n
}

// fakeDelivery records notify calls and can be told to fail.
type fakeDelivery struct {
	mu    sync.Mutex
	calls []deliveryCall
	err   error
}

type deliveryCall struct {
	from proto.PeerID
	to   proto.PeerID
	text string
}

func (d *fakeDelivery) Notify(_ context.Context, from, to proto.PeerID, text string, _ bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err != nil {
		return d.err
	}
	d.calls = append(d.calls, deliveryCall{from, to, text})
	return nil
}

// fakeProbe answers HasRuntimeEvidence from a set keyed by peer_id.
type fakeProbe struct{ evidence, unanswered map[proto.PeerID]bool }

func (p fakeProbe) HasRuntimeEvidence(peer *proto.Peer) (bool, error) {
	if p.unanswered[peer.PeerID] {
		return false, errors.New("tmux did not answer")
	}
	return p.evidence[peer.PeerID], nil
}

// pingTransport answers Ping from a per-peer queue of pong maps; IsConnected
// from a set. A nil pong with non-nil err is a ping failure (inconclusive).
type pingTransport struct {
	mu        sync.Mutex
	connected map[proto.PeerID]bool
	pongs     map[proto.PeerID][]map[string]any
}

func (t *pingTransport) IsConnected(id proto.PeerID) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.connected[id]
}
func (t *pingTransport) Close(proto.PeerID) error { return nil }
func (t *pingTransport) Ping(_ context.Context, id proto.PeerID, _ time.Duration) (map[string]any, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	q := t.pongs[id]
	if len(q) == 0 {
		return map[string]any{}, nil // no info -> inconclusive
	}
	pong := q[0]
	if len(q) > 1 {
		t.pongs[id] = q[1:]
	}
	return pong, nil
}

func newRegistryWith(t *testing.T, transport Transport, live Liveness) (*Registry, *memStore) {
	t.Helper()
	store := newMemStore()
	r, err := NewRegistry(context.Background(), store, live, transport)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	return r, store
}

func eventsOfType(s *memStore, typ string) []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Event
	for _, e := range s.events {
		if e.Type == typ {
			out = append(out, e)
		}
	}
	return out
}

// --- 2. three-strike PANE_MISSING terminal demotion ---

func TestDemoteUnsafeConnectedPeers_ThreeStrikes(t *testing.T) {
	ctx := context.Background()
	pane := "%42"
	pid := 9001
	transport := &pingTransport{
		connected: map[proto.PeerID]bool{},
		pongs:     map[proto.PeerID][]map[string]any{},
	}
	r, store := newRegistryWith(t, transport, fakeLive{alive: map[int]bool{9001: true}})
	r.WithReconciliation(nil, nil, fakeProbe{}, 0, 0)

	id, _, err := r.AllocateAndRegister(ctx, AllocateParams{
		Circle: "alpha", Backend: proto.AgentClaudeCode, Path: ptr("/work/x"), Machine: "m",
		Role: proto.RoleAgent, PaneID: &pane, AgentPID: &pid,
	})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	transport.connected[id] = true

	// Each LazyRepair-equivalent call pings once. Queue pane_alive=false thrice.
	// (pingTransport returns the head and keeps the last; queue exact count.)
	transport.pongs[id] = []map[string]any{
		{"pane_alive": false}, {"pane_alive": false}, {"pane_alive": false},
	}

	// Strike 1 + 2: still connected, no demotion.
	for i := 1; i <= 2; i++ {
		if n := r.demoteUnsafeConnectedPeers(ctx); n != 0 {
			t.Fatalf("strike %d: demoted %d, want 0", i, n)
		}
		if p, _ := r.GetPeer(id); p.Status != proto.StatusOnline {
			t.Fatalf("strike %d: status %q, want online", i, p.Status)
		}
	}

	// Strike 3: terminal demotion -> retired + PANE_MISSING contradiction.
	if n := r.demoteUnsafeConnectedPeers(ctx); n != 1 {
		t.Fatalf("strike 3: demoted %d, want 1", n)
	}
	// Terminal offline retires the identity and removes it from the live set's
	// reach: a reclaim without a live agent must now be refused.
	store.mu.Lock()
	_, retired := store.retired[id]
	store.mu.Unlock()
	if !retired {
		t.Fatalf("third strike did not retire the identity")
	}
	contras := eventsOfType(store, "peer_contradiction")
	var sawPaneMissing bool
	for _, e := range contras {
		if e.Payload["code"] == ContradictionPaneMissing {
			sawPaneMissing = true
		}
	}
	if !sawPaneMissing {
		t.Fatalf("no PANE_MISSING contradiction emitted on terminal demotion")
	}
}

// --- 3. evidence-gated evict spares a peer with live runtime evidence ---

func TestEvictStalePeers_EvidenceGate_SparesLivePeer(t *testing.T) {
	ctx := context.Background()
	transport := &pingTransport{connected: map[proto.PeerID]bool{}, pongs: map[proto.PeerID][]map[string]any{}}
	r, store := newRegistryWith(t, transport, fakeLive{alive: map[int]bool{}})

	paneAlive := "%alive"
	paneDead := "%dead"
	pidAlive := 1111
	pidDead := 2222

	// Peer SPARED: has runtime evidence (probe says yes).
	spared, _, err := r.AllocateAndRegister(ctx, AllocateParams{
		Circle: "alpha", Backend: proto.AgentClaudeCode, Path: ptr("/work/a"), Machine: "m",
		Role: proto.RoleAgent, PaneID: &paneAlive, AgentPID: &pidAlive,
	})
	if err != nil {
		t.Fatalf("register spared: %v", err)
	}
	// Peer DOOMED: no runtime evidence.
	doomed, _, err := r.AllocateAndRegister(ctx, AllocateParams{
		Circle: "alpha", Backend: proto.AgentClaudeCode, Path: ptr("/work/b"), Machine: "m",
		Role: proto.RoleAgent, PaneID: &paneDead, AgentPID: &pidDead,
	})
	if err != nil {
		t.Fatalf("register doomed: %v", err)
	}

	// Peer UNANSWERED: its pane's server did not answer, so nothing is known
	// and it stays (#1496).
	paneSilent, pidSilent := "%silent", 3333
	silent, _, err := r.AllocateAndRegister(ctx, AllocateParams{
		Circle: "alpha", Backend: proto.AgentClaudeCode, Path: ptr("/work/c"), Machine: "m",
		Role: proto.RoleAgent, PaneID: &paneSilent, AgentPID: &pidSilent,
	})
	if err != nil {
		t.Fatalf("register silent: %v", err)
	}

	probe := fakeProbe{evidence: map[proto.PeerID]bool{spared: true, doomed: false}, unanswered: map[proto.PeerID]bool{silent: true}}
	asks := newFakeAsks()
	// evictMaxAge tiny so both peers are immediately past it once OFFLINE.
	r.WithReconciliation(asks, &fakeDelivery{}, probe, 0, time.Nanosecond)

	// Drive both OFFLINE (non-terminal) and backdate last_seen past the cutoff.
	for _, id := range []proto.PeerID{spared, doomed, silent} {
		if _, err := r.MarkOffline(ctx, id, false); err != nil {
			t.Fatalf("MarkOffline %s: %v", id, err)
		}
	}
	old := time.Now().UTC().Add(-time.Hour)
	r.mu.Lock()
	r.peers[spared].peer.LastSeen = &old
	r.peers[doomed].peer.LastSeen = &old
	r.peers[silent].peer.LastSeen = &old
	r.mu.Unlock()

	// An ask the doomed peer opened is forgotten with it.
	asks.add(fakeAsk{
		CorrelationID: "ask-doomed", FromPeerID: doomed, FromPeerName: "asker",
		ToPeerID: "repow-alpha-ans", ToPeerName: "ans",
	})

	n := r.evictStalePeers(ctx)
	if n != 1 {
		t.Fatalf("evicted %d, want 1 (only the no-evidence peer)", n)
	}
	if _, ok := r.GetPeer(spared); !ok {
		t.Fatalf("peer with live runtime evidence was evicted; must be spared")
	}
	if _, ok := r.GetPeer(doomed); ok {
		t.Fatalf("peer with no runtime evidence survived; must be evicted")
	}
	if _, ok := r.GetPeer(silent); !ok {
		t.Fatalf("a peer whose pane did not answer was evicted; a non-answer changes nothing")
	}

	// Spared peer emits the evidence event; the doomed peer's asks are forgotten.
	if len(eventsOfType(store, "offline_peer_still_has_runtime_evidence")) != 1 {
		t.Fatalf("expected one offline_peer_still_has_runtime_evidence event")
	}
	asks.mu.Lock()
	forgot := append([]proto.PeerID(nil), asks.forgotten...)
	asks.mu.Unlock()
	var forgotDoomed bool
	for _, id := range forgot {
		if id == doomed {
			forgotDoomed = true
		}
	}
	if !forgotDoomed {
		t.Fatalf("doomed peer's asks were not forgotten")
	}
	// Evict does NOT retire (asymmetry vs reap).
	store.mu.Lock()
	_, retired := store.retired[doomed]
	store.mu.Unlock()
	if retired {
		t.Fatalf("evictStalePeers retired %s; evict must delete without retirement", doomed)
	}
}

// Lazy repair evicts TTL-expired asks and leaves the rest.
func TestLazyRepairEvictsExpiredAsks(t *testing.T) {
	r, _ := newRegistry(t)
	asks := newFakeAsks()
	r.WithReconciliation(asks, &fakeDelivery{}, fakeProbe{}, 0, 0)
	asks.add(fakeAsk{CorrelationID: "ask-old", FromPeerID: "repow-a", ToPeerID: "repow-b"})
	asks.add(fakeAsk{CorrelationID: "ask-new", FromPeerID: "repow-a", ToPeerID: "repow-b"})
	asks.mu.Lock()
	asks.expired["ask-old"] = true
	asks.mu.Unlock()

	r.LazyRepair(context.Background())

	asks.mu.Lock()
	defer asks.mu.Unlock()
	if _, ok := asks.asks["ask-old"]; ok || asks.evictedTo != 1 {
		t.Fatalf("expired ask not evicted (evicted %d)", asks.evictedTo)
	}
	if _, ok := asks.asks["ask-new"]; !ok {
		t.Fatal("an unexpired ask was evicted")
	}
}
