package peer

import (
	"context"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
)

// TestTurnState_AppliedOnFreshAndReconnect is the regression for turn_state being
// dropped: AllocateParams.TurnState must reach the peer on both a fresh register
// and a same-id reconnect (so pending_first_turn from hooks survives).
func TestTurnState_AppliedOnFreshAndReconnect(t *testing.T) {
	ctx := context.Background()
	r, _ := newRegistry(t)
	working := proto.TurnState("working")

	id, _, err := r.AllocateAndRegister(ctx, AllocateParams{
		Circle: "ops", Backend: proto.AgentClaudeCode, Path: ptr("/w/x"), Machine: "m",
		Role: proto.RoleAgent, TurnState: &working,
	})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if p, _ := r.GetPeer(id); p.TurnState != working {
		t.Fatalf("fresh turn_state = %q, want working", p.TurnState)
	}

	idle := proto.TurnState("idle")
	if _, _, err := r.AllocateAndRegister(ctx, AllocateParams{
		ClaimedPeerID: &id, Backend: proto.AgentClaudeCode, Path: ptr("/w/x"), Machine: "m",
		TurnState: &idle,
	}); err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	if p, _ := r.GetPeer(id); p.TurnState != idle {
		t.Fatalf("reconnect turn_state = %q, want idle", p.TurnState)
	}
}

// TestReclaim_MappingWinsOverCallerDefaults is the regression for a fresh reclaim
// (daemon restart / eviction) silently demoting role, moving circle, or dropping
// description: when a persisted mapping exists for the reclaimed id it is the
// durable source of truth and wins over the caller's per-transport defaults.
func TestReclaim_MappingWinsOverCallerDefaults(t *testing.T) {
	ctx := context.Background()
	r, _ := newRegistry(t)

	idA, _, err := r.AllocateAndRegister(ctx, AllocateParams{
		Circle: "ops", Backend: proto.AgentClaudeCode, Path: ptr("/w/x"), Machine: "m",
		Role: proto.RoleOrchestrator,
	})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	r.mappings[idA].Description = "long running task"
	// Simulate eviction: the durable mapping outlives the live peer record.
	delete(r.peers, idA)

	// Reborn ws-hook reclaims the id with caller DEFAULTS (agent / global).
	idB, _, err := r.AllocateAndRegister(ctx, AllocateParams{
		ClaimedPeerID: &idA, Circle: "global", Backend: proto.AgentClaudeCode, Path: ptr("/w/x"),
		Machine: "m", Role: proto.RoleAgent,
	})
	if err != nil {
		t.Fatalf("reclaim: %v", err)
	}
	if idB != idA {
		t.Fatalf("reclaim minted %s, want reuse of %s", idB, idA)
	}
	p, _ := r.GetPeer(idA)
	if p.Role != proto.RoleOrchestrator {
		t.Fatalf("reclaim demoted role to %q, want orchestrator", p.Role)
	}
	if p.Circle != "ops" {
		t.Fatalf("reclaim moved circle to %q, want ops", p.Circle)
	}
	if p.Description != "long running task" {
		t.Fatalf("reclaim dropped description: %q", p.Description)
	}
}
