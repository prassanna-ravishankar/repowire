package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// After a rex server restart rex resumes a Claude Code in the restored block
// under the same block id: its SessionStart registration, the same
// conversation in the same place, keeps its peer id and its spawn role, and
// the spawn record moves to the new rex instance. For a registration of
// another conversation in that block the record is forgotten (#1494); which
// peer it becomes is the registry's claim policy, as for a /clear.
func TestAResumedRexAgentKeepsItsPeerAndRole(t *testing.T) {
	for _, tc := range []struct {
		name    string
		session string
		kept    bool
	}{
		{"same conversation", "conv-1", true},
		{"another conversation", "conv-2", false},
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
			transport := service.NewWebSocketTransport()
			reg, err := peer.NewRegistry(context.Background(), memStore{}, procs, transport)
			if err != nil {
				t.Fatal(err)
			}
			h := NewHubWithTransport(reg, transport, "")
			mux := http.NewServeMux()
			h.Routes(mux)

			const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
			path := t.TempDir()
			ev := &service.PlaceEvidence{Kind: "rex", PlaceID: block, SessionName: "work", Label: "work:proj", CurrentPath: path, RootPID: 900, Epoch: 1}
			own := service.NewFileOwnership("test-host", func(place proto.Pane) (*service.PlaceEvidence, error) {
				if place.ID == block {
					return ev, nil
				}
				return nil, nil
			})
			own.Record(service.OwnershipRecord{PaneID: block, Path: path, Backend: string(proto.AgentClaudeCode), Circle: "work",
				Role: string(proto.RoleOrchestrator), TmuxSession: "work:proj", Machine: "test-host", ServerEpoch: 1})
			h.WithSpawn(service.NewSpawnService(nil, own, nil, nil), reg, nil, "test-host", proto.CircleBoundarySession)
			h.spawn.proc = procs

			register := func(pid int, session string, claim string) RegisterResponse {
				t.Helper()
				pane := block
				req := RegisterPeerRequest{Name: "proj", Path: &path, PaneID: &pane, Backend: proto.AgentClaudeCode,
					AgentPID: &pid, Metadata: map[string]any{"hook_session_id": session}}
				if claim != "" {
					req.PeerID = &claim
				}
				rec := postLifecycleJSON(t, mux, "/peers", req)
				var resp RegisterResponse
				_ = json.Unmarshal(rec.Body.Bytes(), &resp)
				if rec.Code != http.StatusOK {
					t.Fatalf("register: %d %s", rec.Code, rec.Body.String())
				}
				return resp
			}
			first := register(901, "conv-1", "")
			if first.Role != proto.RoleOrchestrator {
				t.Fatalf("before the restart: role %q", first.Role)
			}

			// rex restarts: a new instance, a new process tree in the block.
			*ev = service.PlaceEvidence{Kind: "rex", PlaceID: block, SessionName: "work", Label: "work:proj", CurrentPath: path, RootPID: 2900, Epoch: 2}
			procs.alive[901] = false
			procs.alive[2901], procs.root[2901] = true, 2900
			// A session-less registration (a ws connect) reaches the block
			// first; it must leave the record for SessionStart (#1546).
			if v := h.verifiedPaneIdentity(proto.Pane{ID: block}, proto.AgentClaudeCode, path, "", "", runtimeClaim{}); v.status != 0 && v.status != http.StatusOK {
				t.Fatalf("session-less verification: %d %s", v.status, v.detail)
			}
			// The resumed hook claims no peer: its spawn hint was used up.
			after := register(2901, tc.session, "")
			if tc.kept && (after.Role != proto.RoleOrchestrator || after.PeerID != first.PeerID) {
				t.Fatalf("after the restart: %s %q, want %s orchestrator", after.PeerID, after.Role, first.PeerID)
			}
			v := own.ValidateBootstrap(proto.Pane{ID: block})
			if kept := v.Record != nil && v.Record.ServerEpoch == 2; kept != tc.kept {
				t.Fatalf("record after = %+v", v.Record)
			}
		})
	}
}
