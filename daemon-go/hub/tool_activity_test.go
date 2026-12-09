package hub

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/repowire/repowire/daemon-go/internal/statetest"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

func toolAdmissionFixture(t *testing.T) (*Hub, *state.Store, string, proto.PeerID, *websocket.Conn, *commandAdmission) {
	return toolAdmissionMachineFixture(t, "fixture")
}
func toolAdmissionMachineFixture(t *testing.T, machine string) (*Hub, *state.Store, string, proto.PeerID, *websocket.Conn, *commandAdmission) {
	t.Helper()
	ctx := context.Background()
	h := newTestHub(t)
	path := filepath.Join(t.TempDir(), "tool.db")
	s := statetest.NewStore(t, path)
	h.store = s
	t.Cleanup(h.CloseBackground) // runs before the store's own cleanup (#1099)
	cwd := t.TempDir()
	id, _, err := h.reg.AllocateAndRegister(ctx, peer.AllocateParams{Circle: "fixture", Backend: proto.AgentCodex, Path: &cwd, Machine: machine, Role: proto.RoleAgent, Provenance: &proto.Provenance{Source: proto.SourceCodexAppServer, Addressable: true}})
	if err != nil {
		t.Fatal(err)
	}
	who, runtime := string(id), "fixture-thread"
	if _, err := s.UpsertObservation(ctx, state.Observation{PeerID: &who, Backend: "codex", ProjectPath: &cwd, RuntimeSessionID: &runtime}); err != nil {
		t.Fatal(err)
	}
	conn := activitySocket(t)
	h.transport.Connect(ctx, &service.ConnectionInfo{SessionID: id, WS: conn})
	return h, s, path, id, conn, h.commandAdmissionFor(ctx, id)
}
func hubTool(kind string) proto.ToolObservation {
	server := "fixture-server"
	o := proto.ToolObservation{Type: proto.FrameActivity, Profile: proto.MCPProfile, RuntimeSessionID: "fixture-thread", TurnID: "turn", ItemID: "item", Phase: "started", Status: "inProgress", Server: &server, Tool: "fixture-tool", InputOmitted: true, ResultTextOmitted: true, ErrorTextOmitted: true}
	if kind == "dynamic" {
		o.Profile = proto.DynamicProfile
		o.Server = nil
	}
	return o
}
func TestToolAdmissionSharedBindingDBBeforeFanoutAndConflict(t *testing.T) {
	for _, kind := range []string{"mcp", "dynamic"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			h, s, path, id, first, a := toolAdmissionFixture(t)
			var count atomic.Int32
			h.reg.ObserveEvents(func(e peer.Event) {
				if e.Type == proto.ActivityEvent {
					count.Add(1)
				}
			})
			emit := func(conn *websocket.Conn, o proto.ToolObservation) {
				raw, _ := json.Marshal(o)
				h.ingestCommand(ctx, id, conn, raw, a)
			}
			start := hubTool(kind)
			wrong := start
			wrong.RuntimeSessionID = "wrong-thread"
			emit(first, wrong)
			if count.Load() != 0 {
				t.Fatal("wrong binding accepted")
			}
			emit(first, start)
			emit(first, start)
			if count.Load() != 1 {
				t.Fatal("duplicate fanout")
			}
			rows, _ := s.LoadRecentEvents(ctx, 20)
			firstBytes, _ := json.Marshal(rows)
			second := activitySocket(t)
			h.transport.Connect(ctx, &service.ConnectionInfo{SessionID: id, WS: second})
			a = h.commandAdmissionFor(ctx, id)
			end := start
			end.Phase = "completed"
			end.Status = "completed"
			if kind == "dynamic" {
				v := true
				end.Success = &v
			}
			emit(first, end)
			if count.Load() != 1 {
				t.Fatal("superseded socket accepted")
			}
			emit(second, end)
			if count.Load() != 2 {
				t.Fatal("retained-start late end not admitted")
			}
			drift := end
			drift.Tool = "CONFLICTING_LABEL_SENTINEL"
			emit(second, drift)
			emit(second, drift)
			if count.Load() != 3 {
				t.Fatal("conflict marker/fanout")
			}
			emit(second, start)
			rows, _ = s.LoadRecentEvents(ctx, 20)
			raw, _ := json.Marshal(rows)
			if strings.Contains(string(raw), drift.Tool) {
				t.Fatal("conflicting raw label retained")
			}
			var oldStamp any
			for _, r := range mustRows(t, firstBytes) {
				if r["type"] == proto.ActivityEvent {
					oldStamp = r["timestamp"]
				}
			}
			found := false
			for _, r := range rows {
				if r["id"] == start.EventID("fixture", a.durableSessionID) {
					found = true
					if r["timestamp"] != oldStamp {
						t.Fatal("duplicate timestamp renewed")
					}
				}
			}
			if !found {
				t.Fatal("missing start")
			}
			external, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer external.Close()
			if _, err := external.Exec(`CREATE TRIGGER reject_tool BEFORE INSERT ON events WHEN NEW.type='runtime_activity' BEGIN SELECT RAISE(FAIL,'fixture'); END`); err != nil {
				t.Fatal(err)
			}
			next := start
			next.ItemID = "next"
			emit(second, next)
			if count.Load() != 3 {
				t.Fatal("DB failure fanned out")
			}
		})
	}
}
func mustRows(t *testing.T, raw []byte) []map[string]any {
	t.Helper()
	var out []map[string]any
	if json.Unmarshal(raw, &out) != nil {
		t.Fatal("rows")
	}
	return out
}
func TestToolCommandAndFamiliesShareRateAndStartCap(t *testing.T) {
	h, _, _, id, conn, a := toolAdmissionFixture(t)
	ctx := context.Background()
	var count atomic.Int32
	h.reg.ObserveEvents(func(e peer.Event) {
		if e.Type == proto.ActivityEvent {
			count.Add(1)
		}
	})
	fixed := time.Unix(100, 0)
	accepted := 0
	// The SAME source-independent quota is used before every decoded family.
	for n := 0; n < 17; n++ {
		if a.acceptRate(fixed) {
			accepted++
		}
	}
	if accepted != 16 || a.count != 17 {
		t.Fatal("shared quota", accepted, a.count)
	}
	if !a.acceptRate(fixed.Add(time.Second)) || a.count != 1 {
		t.Fatal("quota clock reset")
	}
	a.count = 0
	a.second = time.Now().Unix()
	a.starts = map[string]bool{}
	for n := 0; n < 128; n++ {
		a.starts[fmt.Sprint(n)] = true
	}
	// Existing command and both new families are stopped by the SAME start map.
	for _, kind := range []string{"command", "mcp", "dynamic"} {
		var o proto.ActivityObservation = hubTool(kind)
		if kind == "command" {
			o = proto.CommandObservation{Type: proto.FrameActivity, Profile: proto.CommandProfile, RuntimeSessionID: "fixture-thread", TurnID: "turn", ItemID: "over-cap", Phase: "started", Status: "inProgress", Command: "fixture"}
		}
		raw, _ := json.Marshal(o)
		h.ingestCommand(ctx, id, conn, raw, a)
	}
	if count.Load() != 0 {
		t.Fatal("family bypassed shared start cap")
	}
}
