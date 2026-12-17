package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// After a rex server restart rex resumes a Claude Code in the restored block
// under the same block id: its registration, the same conversation in the
// same place, keeps its peer id and its spawn role, and the spawn record
// moves to the new rex instance. The record is judged by the session it
// holds, so the order registrations arrive in, and a daemon restarted
// between, change nothing (#1550). For another conversation in that block
// the record is forgotten (#1494); which peer it becomes is the registry's
// claim policy, as for a /clear.
func TestAResumedRexAgentKeepsItsPeerAndRole(t *testing.T) {
	for _, tc := range []struct {
		name          string
		session       string
		wsFirst       bool
		daemonRestart bool
		kept          bool
	}{
		{"same conversation", "conv-1", false, false, true},
		{"same conversation, its hook connects first", "conv-1", true, false, true},
		{"same conversation, daemon restarted too", "conv-1", false, true, true},
		{"another conversation", "conv-2", false, false, false},
		{"race", "conv-2", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
			// A rex server the daemon knows, so the block is its own and a
			// forgotten record is really gone.
			rexDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(rexDir, "rex"), []byte("#!/bin/sh\nfor a in \"$@\"; do [ \"$a\" = whoami ] && echo '{\"endpoint\":\"unix:///run/rex/test-restart.sock\"}' && exit 0; done\nexit 2\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("REX_BIN_DIR", rexDir)
			service.ResetRexServerAddress()
			t.Cleanup(service.ResetRexServerAddress)
			if got := service.RexServerAddress(); got != "unix:///run/rex/test-restart.sock" {
				t.Fatalf("rex server %q", got)
			}
			procs := paneProcs{alive: map[int]bool{901: true}, root: map[int]int{901: 900}}

			const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
			path := t.TempDir()
			ev := &service.PlaceEvidence{Kind: "rex", PlaceID: block, SessionName: "work", Label: "work:proj", CurrentPath: path, RootPID: 900, Epoch: 1}
			probe := func(place proto.Pane) (*service.PlaceEvidence, error) {
				if place.ID == block {
					return ev, nil
				}
				return nil, nil
			}
			own := service.NewFileOwnership("test-host", probe).WithProcessControl(procs)
			own.Record(service.OwnershipRecord{PaneID: block, Path: path, Backend: string(proto.AgentClaudeCode), Circle: "work",
				Role: string(proto.RoleOrchestrator), TmuxSession: "work:proj", Machine: "test-host", ServerEpoch: 1})
			store := memStore{}
			var h *Hub
			var mux *http.ServeMux
			daemon := func() {
				transport := service.NewWebSocketTransport()
				reg, err := peer.NewRegistry(context.Background(), store, procs, transport)
				if err != nil {
					t.Fatal(err)
				}
				h = NewHubWithTransport(reg, transport, "")
				mux = http.NewServeMux()
				h.Routes(mux)
				// The store is the ownership file: a restarted daemon reads
				// the same records.
				h.WithSpawn(service.NewSpawnService(nil, service.NewFileOwnership("test-host", probe).WithProcessControl(procs), nil, nil), reg, nil, "test-host", proto.CircleBoundarySession)
				h.spawn.proc = procs
			}
			daemon()

			register := func(pid int, session string) RegisterResponse {
				t.Helper()
				pane := block
				req := RegisterPeerRequest{Name: "proj", Path: &path, PaneID: &pane, Backend: proto.AgentClaudeCode,
					AgentPID: &pid, Metadata: map[string]any{"hook_session_id": session}}
				rec := postLifecycleJSON(t, mux, "/peers", req)
				var resp RegisterResponse
				_ = json.Unmarshal(rec.Body.Bytes(), &resp)
				if rec.Code != http.StatusOK {
					t.Fatalf("register: %d %s", rec.Code, rec.Body.String())
				}
				return resp
			}
			first := register(901, "conv-1")
			if first.Role != proto.RoleOrchestrator {
				t.Fatalf("before the restart: role %q", first.Role)
			}

			// rex restarts: a new instance, a new process tree in the block.
			*ev = service.PlaceEvidence{Kind: "rex", PlaceID: block, SessionName: "work", Label: "work:proj", CurrentPath: path, RootPID: 2900, Epoch: 2}
			procs.alive[901] = false
			procs.alive[2901], procs.root[2901] = true, 2900
			if tc.daemonRestart {
				daemon()
			}
			// A session-less registration (an MCP lazy one, an older hook)
			// reaches the block first; it leaves the record pending (#1546).
			if v := h.verifiedPaneIdentity(proto.Pane{ID: block}, proto.AgentClaudeCode, path, "", "", service.RuntimeClaim{}); v.status != http.StatusOK || v.carry != nil || v.bind {
				t.Fatalf("session-less verification: %+v", v)
			}
			if tc.name == "race" {
				// SessionStart of another conversation judges (forget, staged),
				// then a connect with the record's session carries it first.
				claim := service.RuntimeClaim{Session: "conv-2", AgentPID: 2901}
				start := h.verifiedPaneIdentity(proto.Pane{ID: block}, proto.AgentClaudeCode, path, "", "", claim)
				ws := h.verifiedPaneIdentity(proto.Pane{ID: block}, proto.AgentClaudeCode, path, "", "", service.RuntimeClaim{Session: "conv-1", AgentPID: 2901})
				if start.carry == nil || start.carry.To != 0 || ws.carry == nil || ws.carry.To != 2 {
					t.Fatalf("verdicts: start %+v ws %+v", start.carry, ws.carry)
				}
				h.commitPlace(proto.PeerID(first.PeerID), proto.Pane{ID: block}, ws, service.RuntimeClaim{Session: "conv-1", AgentPID: 2901}, false)
				h.commitPlace(proto.PeerID(first.PeerID), proto.Pane{ID: block}, start, claim, true)
				// The SessionStart is judged again on the carried record: the
				// block's record now describes its conversation.
				if v := own.ValidateBootstrap(proto.Pane{ID: block}); v.Record == nil || v.Record.ServerEpoch != 2 || v.Record.RuntimeSession != "conv-2" {
					t.Fatalf("after the race the record is %+v", v.Record)
				}
				return
			}
			if tc.wsFirst {
				// The resumed agent's ws-hook names its session too.
				v := h.verifiedPaneIdentity(proto.Pane{ID: block}, proto.AgentClaudeCode, path, "", "", service.RuntimeClaim{Session: tc.session, AgentPID: 2901})
				if v.status != http.StatusOK || v.carry == nil {
					t.Fatalf("ws verification: %+v", v)
				}
				// What ws.go does once the connect is accepted for the peer
				// holding the block (its peer id, after a restart, is the
				// registry's; here the daemon stayed up).
				h.commitPlace(proto.PeerID(first.PeerID), proto.Pane{ID: block}, v, service.RuntimeClaim{Session: tc.session, AgentPID: 2901}, false)
			}
			after := register(2901, tc.session)
			// The peer id across a daemon restart is the registry's state
			// store's to keep (this test's store keeps none); the role and
			// the record are this seam's.
			if tc.kept && (after.Role != proto.RoleOrchestrator || (!tc.daemonRestart && after.PeerID != first.PeerID)) {
				t.Fatalf("after the restart: %s %q, want %s orchestrator", after.PeerID, after.Role, first.PeerID)
			}
			v := own.ValidateBootstrap(proto.Pane{ID: block})
			if kept := v.Record != nil && v.Record.ServerEpoch == 2 && v.Record.RuntimeSession == "conv-1"; kept != tc.kept {
				t.Fatalf("record after = %+v", v.Record)
			}
		})
	}
}

// commitPlace changes the record only for the peer the registry gave the
// pane, and from a WebSocket connect it neither rebinds the session nor
// forgets the record: that connect's session may be an older hook's, across
// a /clear (#1570 review).
func TestCommitPlaceGuardsTheRecord(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	procs := paneProcs{alive: map[int]bool{901: true}, root: map[int]int{901: 900}}
	transport := service.NewWebSocketTransport()
	reg, err := peer.NewRegistry(context.Background(), memStore{}, procs, transport)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHubWithTransport(reg, transport, "")
	mux := http.NewServeMux()
	h.Routes(mux)
	const pane = "%31"
	path := t.TempDir()
	ev := &service.PlaceEvidence{PlaceID: pane, SessionName: "work", Label: "work:proj", CurrentPath: path, RootPID: 900, Epoch: 1}
	own := service.NewFileOwnership("test-host", func(proto.Pane) (*service.PlaceEvidence, error) { return ev, nil }).WithProcessControl(procs)
	own.Record(service.OwnershipRecord{PaneID: pane, Path: path, Backend: string(proto.AgentClaudeCode), Circle: "work",
		Role: string(proto.RoleAgent), TmuxSession: "work:proj", Machine: "test-host"})
	h.WithSpawn(service.NewSpawnService(nil, own, nil, nil), reg, nil, "test-host", proto.CircleBoundarySession)
	pid, p := 901, pane
	rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{Name: "proj", Path: &path, PaneID: &p, Backend: proto.AgentClaudeCode,
		AgentPID: &pid, Metadata: map[string]any{"hook_session_id": "conv-1"}})
	var holder RegisterResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &holder)
	session := func() string {
		t.Helper()
		v := own.ValidateBootstrap(proto.Pane{ID: pane})
		if v.Record == nil {
			return "<gone>"
		}
		return v.Record.RuntimeSession
	}
	if got := session(); got != "conv-1" {
		t.Fatalf("SessionStart bound %q", got)
	}
	// A registered peer the registry left pane-less (as beside an incumbent).
	circle, otherPath := "work", t.TempDir()
	rec = postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{Name: "other", Path: &otherPath, Circle: &circle, Backend: proto.AgentClaudeCode})
	var other RegisterResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &other)
	if other.PeerID == "" {
		t.Fatalf("pane-less register: %d %s", rec.Code, rec.Body.String())
	}
	bind := paneVerdict{bind: true}
	h.commitPlace(proto.PeerID(other.PeerID), proto.Pane{ID: pane}, bind, service.RuntimeClaim{Session: "conv-x"}, true)
	h.commitPlace(proto.PeerID(holder.PeerID), proto.Pane{ID: pane}, bind, service.RuntimeClaim{Session: "conv-old"}, false)
	h.commitPlace(proto.PeerID(holder.PeerID), proto.Pane{ID: pane}, paneVerdict{carry: &service.RexCarry{PaneID: pane}}, service.RuntimeClaim{Session: ""}, false)
	if got := session(); got != "conv-1" {
		t.Fatalf("after guarded commits the record holds %q, want conv-1", got)
	}
	// A spawn record written after its agent's SessionStart holds no
	// session: the connect fills it.
	own.Record(service.OwnershipRecord{PaneID: pane, Path: path, Backend: string(proto.AgentClaudeCode), Circle: "work",
		Role: string(proto.RoleAgent), TmuxSession: "work:proj", Machine: "test-host"})
	h.commitPlace(proto.PeerID(holder.PeerID), proto.Pane{ID: pane}, bind, service.RuntimeClaim{Session: "conv-1"}, false)
	if got := session(); got != "conv-1" {
		t.Fatalf("a connect left the late record with %q", got)
	}
	h.commitPlace(proto.PeerID(holder.PeerID), proto.Pane{ID: pane}, bind, service.RuntimeClaim{Session: "conv-2"}, true)
	if got := session(); got != "conv-2" {
		t.Fatalf("SessionStart after /clear bound %q", got)
	}
}

// POST /peers for a rex block rex did not answer for refuses with the
// retryable tmux_unavailable, never pane_not_live, which a Codex bridge reads
// as the block gone and drops the thread's placement for (#1500).
func TestRegisteringARexBlockRexDidNotAnswerForIsRetryable(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	procs := paneProcs{alive: map[int]bool{}, root: map[int]int{}}
	transport := service.NewWebSocketTransport()
	reg, err := peer.NewRegistry(context.Background(), memStore{}, procs, transport)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHubWithTransport(reg, transport, "")
	mux := http.NewServeMux()
	h.Routes(mux)
	own := service.NewFileOwnership("test-host", func(proto.Pane) (*service.PlaceEvidence, error) {
		return nil, errors.New("rex: request timed out")
	})
	h.WithSpawn(service.NewSpawnService(nil, own, nil, nil), reg, nil, "test-host", proto.CircleBoundarySession)
	path, block, pid := t.TempDir(), "block:01a27fb9-8a0b-7afc-9340-08e7336abbac", 4242
	rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{Name: "proj", Path: &path, PaneID: &block, Backend: proto.AgentCodex, AgentPID: &pid})
	if rec.Code == http.StatusOK || !strings.Contains(rec.Body.String(), "tmux_unavailable") || strings.Contains(rec.Body.String(), "pane_not_live") {
		t.Fatalf("register: %d %s", rec.Code, rec.Body.String())
	}
}
