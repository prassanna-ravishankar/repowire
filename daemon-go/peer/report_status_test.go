package peer

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

// A runtime's report records one peer_status carrying its status and turn
// state (#865), so a surface applies it in place; a turn state that changed
// with no status records one too, and an unchanged one records none.
func TestReportStatusCarriesTurnState(t *testing.T) {
	r, _ := newRegistry(t)
	ctx := context.Background()
	path := "/w/a"
	id, _, err := r.AllocateAndRegister(ctx, AllocateParams{Circle: "c", Backend: proto.AgentClaudeCode, Path: &path, Role: proto.RoleAgent})
	if err != nil {
		t.Fatal(err)
	}
	statusEvents := func() []map[string]any {
		var out []map[string]any
		for _, e := range r.EventsSince("") {
			if e["type"] == "peer_status" && e["peer_id"] == string(id) {
				out = append(out, e)
			}
		}
		return out
	}
	online, busy := proto.StatusOnline, proto.StatusBusy
	working, awaiting := proto.TurnState("working"), proto.TurnState("awaiting_input")

	before := len(statusEvents())
	if err := r.ReportStatus(ctx, id, &busy, &working); err != nil {
		t.Fatal(err)
	}
	got := statusEvents()
	if len(got) != before+1 || got[len(got)-1]["status"] != "busy" || got[len(got)-1]["turn_state"] != "working" {
		t.Fatalf("status and turn state together: %+v", got[before:])
	}
	// Online with the idle prompt: the event says awaiting_input, not just online.
	if err := r.ReportStatus(ctx, id, &online, &awaiting); err != nil {
		t.Fatal(err)
	}
	got = statusEvents()
	if last := got[len(got)-1]; last["status"] != "online" || last["turn_state"] != "awaiting_input" {
		t.Fatalf("online with the idle prompt: %+v", last)
	}
	// A turn state alone that changed records one, with the status it has.
	n := len(got)
	if err := r.ReportStatus(ctx, id, nil, &working); err != nil {
		t.Fatal(err)
	}
	got = statusEvents()
	if len(got) != n+1 || got[n]["status"] != "online" || got[n]["turn_state"] != "working" {
		t.Fatalf("turn state alone: %+v", got[n:])
	}
	// The same turn state again records nothing.
	if err := r.ReportStatus(ctx, id, nil, &working); err != nil || len(statusEvents()) != n+1 {
		t.Fatalf("an unchanged turn state recorded an event: %v", err)
	}
}

// peer_online carries the peer's status and turn state (#865), so a surface
// adds or patches the row from the event instead of rereading /peers.
func TestPeerOnlineCarriesStatus(t *testing.T) {
	r, _ := newRegistry(t)
	ctx := context.Background()
	path := "/w/b"
	working := proto.TurnState("working")
	id, _, err := r.AllocateAndRegister(ctx, AllocateParams{Circle: "c", Backend: proto.AgentClaudeCode, Path: &path, Role: proto.RoleAgent, TurnState: &working})
	if err != nil {
		t.Fatal(err)
	}
	var online map[string]any
	for _, e := range r.EventsSince("") {
		if e["type"] == "peer_online" && e["peer_id"] == string(id) {
			online = e
		}
	}
	if online == nil || online["status"] != "online" || online["turn_state"] != "working" {
		t.Fatalf("peer_online = %+v", online)
	}
}

// withPeerStatus keeps the payload's own fields and adds status and turn
// state; a nil payload gets a map.
func TestWithPeerStatus(t *testing.T) {
	p := &proto.Peer{Status: proto.StatusOffline}
	got := withPeerStatus(map[string]any{"reason": "no_websocket_no_pane"}, p)
	if got["reason"] != "no_websocket_no_pane" || got["status"] != "offline" || got["turn_state"] != nil {
		t.Fatalf("payload = %+v", got)
	}
	if got := withPeerStatus(nil, &proto.Peer{Status: proto.StatusOnline, TurnState: "idle"}); got["status"] != "online" || got["turn_state"] != "idle" {
		t.Fatalf("nil payload = %+v", got)
	}
}

// A stale-busy repair sets the turn idle and says so in its event: under the
// clients' rule (never guess a turn, keep the row's when absent) an event
// without it would leave the agent shown as working.
func TestStaleBusyRepairCarriesIdleTurn(t *testing.T) {
	r, _ := newRegistry(t)
	ctx := context.Background()
	path := "/w/c"
	id, _, err := r.AllocateAndRegister(ctx, AllocateParams{Circle: "c", Backend: proto.AgentClaudeCode, Path: &path, Role: proto.RoleAgent})
	if err != nil {
		t.Fatal(err)
	}
	busy, working := proto.StatusBusy, proto.TurnWorking
	if err := r.ReportStatus(ctx, id, &busy, &working); err != nil {
		t.Fatal(err)
	}
	r.rec.staleBusyTTL = time.Minute
	old := time.Now().UTC().Add(-time.Hour)
	r.mu.Lock()
	for pid, ps := range r.peers {
		if pid == id {
			ps.peer.LastSeen = &old
		}
	}
	r.mu.Unlock()
	if n := r.repairStaleBusyPeers(ctx); n != 1 {
		t.Fatalf("repaired %d, want 1", n)
	}
	var last map[string]any
	for _, e := range r.EventsSince("") {
		if e["type"] == "peer_status" && e["peer_id"] == string(id) {
			last = e
		}
	}
	if last == nil || last["reason"] != "stale_busy_repair" || last["status"] != "online" || last["turn_state"] != "idle" {
		t.Fatalf("repair event = %+v", last)
	}
}

// Once a newer socket is attached, a report from the older one changes
// nothing, whichever of the two attached last (#1371). A report that came
// from no socket still applies.
func TestReportSocketStatusRefusesAnOlderSocket(t *testing.T) {
	r, _ := newRegistry(t)
	ctx := context.Background()
	path := "/w/a"
	id, _, err := r.AllocateAndRegister(ctx, AllocateParams{Circle: "c", Backend: proto.AgentOpenCode, Path: &path, Role: proto.RoleAgent})
	if err != nil {
		t.Fatal(err)
	}
	online, busy := proto.StatusOnline, proto.StatusBusy
	idle, working := proto.TurnIdle, proto.TurnWorking
	want := func(when string, status proto.PeerStatus, turn proto.TurnState) {
		t.Helper()
		if p, _ := r.GetPeer(id); p.Status != status || p.TurnState != turn {
			t.Fatalf("%s: %s %s, want %s %s", when, p.Status, p.TurnState, status, turn)
		}
	}

	r.SocketAttached(id, 1)
	if err := r.ReportSocketStatus(ctx, id, 1, &online, &idle); err != nil {
		t.Fatal(err)
	}
	r.SocketAttached(id, 2)
	r.SocketAttached(id, 1) // a connect that lost the race reports in late
	if err := r.ReportSocketStatus(ctx, id, 2, &busy, &working); err != nil {
		t.Fatal(err)
	}
	for _, stale := range []struct {
		status *proto.PeerStatus
		turn   *proto.TurnState
	}{{&online, &idle}, {&online, nil}, {nil, &idle}} {
		if err := r.ReportSocketStatus(ctx, id, 1, stale.status, stale.turn); !errors.Is(err, ErrSupersededSocket) {
			t.Fatalf("a report from the older socket: err = %v, want ErrSupersededSocket", err)
		}
		want("after a report from the older socket", busy, working)
	}
	if err := r.ReportStatus(ctx, id, &online, &idle); err != nil {
		t.Fatal(err)
	}
	want("after a report from no socket", online, idle)
}
