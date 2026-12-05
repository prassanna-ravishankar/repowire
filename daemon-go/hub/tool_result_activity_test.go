package hub

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestToolResultAdmissionSameProfileImmutableConflict(t *testing.T) {
	ctx := context.Background()
	h, s, _, id, conn, a := toolAdmissionFixture(t)
	var count atomic.Int32
	h.reg.ObserveEvents(func(e peer.Event) {
		if e.Type == proto.ActivityEvent {
			count.Add(1)
		}
	})
	emit := func(o proto.ActivityObservation) { raw, _ := json.Marshal(o); h.ingestCommand(ctx, id, conn, raw, a) }
	m := hubTool("mcp")
	emit(m)
	start, ok := proto.NewToolResultObservation(m, proto.EmptyToolResultPreview(proto.ResultNotCapturedStart, nil))
	if !ok {
		t.Fatal("start")
	}
	endMeta := m
	endMeta.Phase = "completed"
	endMeta.Status = "completed"
	f := false
	endMeta.ErrorPresent = &f
	one, zero := 1, 0
	p := proto.ToolResultPreview{Availability: proto.ResultAvailable, EntriesTotal: &one, EntriesScanned: 1, EntriesUnscanned: &zero, TextSeenScanned: 1, Atoms: []proto.ResultTextAtom{{EntryIndex: 0, Text: "APPROVED_PRIVATE_TEXT"}}}
	end, ok := proto.NewToolResultObservation(endMeta, p)
	if !ok {
		t.Fatal("end")
	}
	emit(end)
	if count.Load() != 1 {
		t.Fatal("v1 start authorized v2 end")
	}
	// An admitted inconsistent start is still a real same-profile start. Its row
	// remains unknown, but it must not veto independently eligible ending text.
	start.SourceInconsistent = true
	truth := true
	start.ErrorPresent = &truth
	if err := start.Validate(); err != nil {
		t.Fatal(err)
	}
	emit(start)
	emit(end)
	if count.Load() != 3 {
		t.Fatal("v2 admitted start/end", count.Load())
	}
	first, _ := s.LoadRecentEvents(ctx, 20)
	firstRaw, _ := json.Marshal(first)
	emit(end)
	if count.Load() != 3 {
		t.Fatal("duplicate fanout")
	}
	drift := end
	drift.ResultPreview.Atoms = append([]proto.ResultTextAtom{}, end.ResultPreview.Atoms...)
	drift.ResultPreview.Atoms[0].Text = "CONFLICTING_BODY_MUST_NOT_PERSIST"
	emit(drift)
	emit(drift)
	if count.Load() != 4 {
		t.Fatal("conflict fanout", count.Load())
	}
	rows, _ := s.LoadRecentEvents(ctx, 20)
	raw, _ := json.Marshal(rows)
	if strings.Contains(string(raw), "CONFLICTING_BODY_MUST_NOT_PERSIST") || !strings.Contains(string(raw), "APPROVED_PRIVATE_TEXT") {
		t.Fatal("first body/conflict privacy")
	}
	original := mustRows(t, firstRaw)
	for _, old := range original {
		for _, now := range rows {
			if old["id"] == now["id"] {
				x, _ := json.Marshal(old)
				y, _ := json.Marshal(now)
				if string(x) != string(y) {
					t.Fatal("replay mutated first content/timestamp")
				}
			}
		}
	}
	if !start.State().Conflict && start.State().Outcome != "unknown" {
		t.Fatal("inconsistent start lost unknown")
	}
}
func TestToolResultActualFlatRootCap(t *testing.T) {
	h, _, _, _, _, _ := toolAdmissionFixture(t)
	e := peer.Event{EventID: strings.Repeat("e", 128), Type: proto.ActivityEvent, Timestamp: time.Date(2026, 1, 1, 1, 1, 1, 999999999, time.UTC), PeerID: proto.PeerID(strings.Repeat("p", 128)), SessionID: proto.PeerID(strings.Repeat("s", 128)), Payload: map[string]any{"family": "tool", "kind": "mcp", "machine": strings.Repeat("m", 128), "observation": map[string]any{"text": "PRIVATE_TEXT"}}}
	// Find the exact boundary using ACTUAL served-root serializer, including
	// timestamp and remote refs; no hand-copied approximation of the envelope.
	base, _ := json.Marshal(e.WireMap())
	padding := proto.ActivityLimit - len(base)
	e.Payload["observation"] = map[string]any{"text": "PRIVATE_TEXT" + strings.Repeat("x", padding)}
	if !toolResultRootFits(e) {
		t.Fatal("exact boundary rejected")
	}
	before, _ := json.Marshal(e.WireMap())
	h.reg.PublishStoredEvent(e)
	events := h.reg.GetEvents()
	served, _ := json.Marshal(events[len(events)-1])
	if string(before) != string(served) || len(served) != proto.ActivityLimit {
		t.Fatal("actual publication differs from cap serializer", len(served))
	}
	e.Payload["observation"] = map[string]any{"text": "PRIVATE_TEXT" + strings.Repeat("x", padding+1)}
	if toolResultRootFits(e) {
		t.Fatal("oversize accepted")
	}
	if e.Timestamp.Nanosecond() != 999999999 {
		t.Fatal("cap mutated timestamp")
	}
}

func TestToolResultOversizeRootAndDBFailureNeverFanout(t *testing.T) {
	for _, huge := range []bool{false, true} {
		t.Run(map[bool]string{false: "DB failure", true: "root oversize"}[huge], func(t *testing.T) {
			machine := "fixture"
			if huge {
				machine = strings.Repeat("m", proto.ActivityLimit)
			}
			h, s, path, id, conn, a := toolAdmissionMachineFixture(t, machine)
			var count atomic.Int32
			h.reg.ObserveEvents(func(e peer.Event) {
				if e.Type == proto.ActivityEvent {
					count.Add(1)
				}
			})
			if !huge {
				db, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				if _, err = db.Exec(`CREATE TRIGGER reject_preview BEFORE INSERT ON events WHEN NEW.type='runtime_activity' BEGIN SELECT RAISE(FAIL,'fixture'); END`); err != nil {
					t.Fatal(err)
				}
			}
			start, ok := proto.NewToolResultObservation(hubTool("mcp"), proto.EmptyToolResultPreview(proto.ResultNotCapturedStart, nil))
			if !ok {
				t.Fatal("fixture")
			}
			raw, _ := json.Marshal(start)
			h.ingestCommand(context.Background(), id, conn, raw, a)
			rows, err := s.LoadRecentEvents(context.Background(), 20)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				if r["type"] == proto.ActivityEvent {
					t.Fatal("rejected preview journaled")
				}
			}
			if count.Load() != 0 || len(a.starts) != 0 {
				t.Fatal("rejected preview published or authorized end")
			}
		})
	}
}
