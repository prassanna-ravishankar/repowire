package hub

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// TestClaimRoleEndpoint is the primary handler test: POST /peers/claim-role
// promotes an existing live peer to orchestrator and returns the Python wire
// shape. The registry must reflect the new role keyed by peer_id, and the
// circle's orchestrator lookup must then find it.
func TestClaimRoleEndpoint(t *testing.T) {
	h := newTestHub(t)
	mux := http.NewServeMux()
	h.Routes(mux)

	path := "/work/myproj"
	reg := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{
		Name:    "myproj-claude-code",
		Path:    &path,
		Backend: proto.AgentClaudeCode,
		Circle:  strptr("default"),
	})
	if reg.Code != http.StatusOK {
		t.Fatalf("setup register: want 200, got %d (%s)", reg.Code, reg.Body.String())
	}
	var regResp RegisterResponse
	if err := json.Unmarshal(reg.Body.Bytes(), &regResp); err != nil {
		t.Fatalf("decode register: %v", err)
	}

	rec := postLifecycleJSON(t, mux, "/peers/claim-role", ClaimRoleRequest{
		PeerName: "myproj-claude-code",
		Role:     proto.RoleOrchestrator,
		Circle:   strptr("default"),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("claim-role: want 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	var resp ClaimRoleResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode ClaimRoleResponse: %v", err)
	}
	if resp.PeerID != regResp.PeerID {
		t.Fatalf("peer_id: want %q, got %q", regResp.PeerID, resp.PeerID)
	}
	if resp.PeerName != "myproj-claude-code" {
		t.Fatalf("peer_name: want myproj-claude-code, got %q", resp.PeerName)
	}
	if resp.Role != proto.RoleOrchestrator {
		t.Fatalf("role: want orchestrator, got %q", resp.Role)
	}
	if resp.Circle != "default" {
		t.Fatalf("circle: want default, got %q", resp.Circle)
	}
	if resp.AlreadyHeld {
		t.Fatalf("already_held must be false on a fresh claim")
	}
	if resp.PreviousHolders == nil {
		t.Fatalf("previous_holders must serialize as [] not null")
	}

	p, ok := h.reg.GetPeer(proto.PeerID(regResp.PeerID))
	if !ok || p.Role != proto.RoleOrchestrator {
		t.Fatalf("registry must reflect orchestrator role on the claimed peer")
	}
	if orch, ok := h.reg.GetOrchestrator("default"); !ok || orch.PeerID != p.PeerID {
		t.Fatalf("GetOrchestrator must return the claimed peer")
	}
}

// TestClaimRoleRejectsNonOrchestrator: only orchestrator is claimable; any other
// role is a 400 before the registry is touched.
func TestClaimRoleRejectsNonOrchestrator(t *testing.T) {
	h := newTestHub(t)
	mux := http.NewServeMux()
	h.Routes(mux)

	rec := postLifecycleJSON(t, mux, "/peers/claim-role", ClaimRoleRequest{
		PeerName: "whoever",
		Role:     proto.RoleAgent,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("non-orchestrator role: want 400, got %d (%s)", rec.Code, rec.Body.String())
	}
}

// TestClaimRoleUnknownPeer: claiming for a peer that does not exist is a 404.
func TestClaimRoleUnknownPeer(t *testing.T) {
	h := newTestHub(t)
	mux := http.NewServeMux()
	h.Routes(mux)

	rec := postLifecycleJSON(t, mux, "/peers/claim-role", ClaimRoleRequest{
		PeerName: "ghost",
		Role:     proto.RoleOrchestrator,
	})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown peer: want 404, got %d (%s)", rec.Code, rec.Body.String())
	}
}

// #707: claim-role writes the role through to the pane's ownership record, so a
// re-registration from that pane (which takes its role from the record) comes
// back as orchestrator instead of the role it was spawned with.
func TestClaimRoleSurvivesPaneReRegistration(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	path, pane := t.TempDir(), "%14"
	evidence := &service.PlaceEvidence{PlaceID: pane, Label: "repowire:orch", CurrentPath: path}
	ownership := service.NewFileOwnership("test-host", func(place proto.Pane) (*service.PlaceEvidence, error) {
		if place.ID == pane {
			return evidence, nil
		}
		return nil, nil
	})
	spawnRecord := service.OwnershipRecord{
		PaneID: pane, Path: path, Backend: string(proto.AgentClaudeCode), Circle: "repowire",
		Role: string(proto.RoleAgent), TmuxSession: evidence.Label, Machine: "test-host",
	}
	ownership.Record(spawnRecord)

	h := newTestHub(t)
	h.WithSpawn(service.NewSpawnService(nil, ownership, nil, nil), nil, nil, "test-host", proto.CircleBoundarySession)
	mux := http.NewServeMux()
	h.Routes(mux)
	register := func() proto.PeerRole {
		t.Helper()
		rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{
			Name: "orchestrator-claude-code", Path: &path, PaneID: &pane, Backend: proto.AgentClaudeCode,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("pane registration: want 200, got %d (%s)", rec.Code, rec.Body.String())
		}
		var resp RegisterResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		p, ok := h.reg.GetPeer(proto.PeerID(resp.PeerID))
		if !ok {
			t.Fatalf("registered peer %s missing", resp.PeerID)
		}
		id := resp.PeerID
		spawnRecord.PeerID = &id
		return p.Role
	}

	if role := register(); role != proto.RoleAgent {
		t.Fatalf("first registration role = %q, want agent", role)
	}
	ownership.Record(spawnRecord) // bound to the peer id, as spawn and backfill leave it

	claim := postLifecycleJSON(t, mux, "/peers/claim-role", ClaimRoleRequest{
		PeerName: *spawnRecord.PeerID, Role: proto.RoleOrchestrator, Circle: strptr("repowire"),
	})
	if claim.Code != http.StatusOK {
		t.Fatalf("claim-role: want 200, got %d (%s)", claim.Code, claim.Body.String())
	}
	if v := ownership.ValidateBootstrap(service.LocalPane(pane)); v.Record == nil || v.Record.Role != string(proto.RoleOrchestrator) {
		t.Fatalf("ownership record after claim = %+v, want role orchestrator", v.Record)
	}
	if role := register(); role != proto.RoleOrchestrator {
		t.Fatalf("re-registration role = %q, want orchestrator", role)
	}
}
