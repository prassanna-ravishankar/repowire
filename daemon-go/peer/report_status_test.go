package peer

import (
	"context"
	"testing"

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
