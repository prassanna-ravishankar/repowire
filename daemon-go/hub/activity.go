package hub

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

type commandAdmission struct {
	mu sync.Mutex
	// All fields guarded by mu. Bound tracked starts, not a general activity store.
	runtimeSessionID string
	durableSessionID string
	starts           map[string]bool
	count            int
	second           int64
}

// commandAdmissionFor pins server-selected session ownership to this socket.
// The producer may name a call, but cannot choose an older binding of its peer.
func (h *Hub) commandAdmissionFor(ctx context.Context, id proto.PeerID) *commandAdmission {
	if h.store == nil {
		return nil
	}
	p, ok := h.reg.GetPeer(id)
	if !ok || p.Backend != proto.AgentCodex || p.Source != proto.SourceCodexAppServer {
		return nil
	}
	bindings, err := h.store.ListBindingsByPeer(ctx, string(id))
	if err != nil {
		return nil
	}
	for _, b := range bindings {
		if b.Backend == "codex" && b.ProjectPath == p.Path && b.Status == state.BindingActive && b.CurrentExecutorPeerID != nil && *b.CurrentExecutorPeerID == string(id) && b.RuntimeSessionID != nil && *b.RuntimeSessionID != "" {
			return &commandAdmission{runtimeSessionID: *b.RuntimeSessionID, durableSessionID: b.RepowireSessionID}
		}
	}
	return nil
}

func (h *Hub) ingestCommand(ctx context.Context, id proto.PeerID, conn *websocket.Conn, raw []byte, a *commandAdmission) {
	if h.store == nil || a == nil || !h.transport.IsCurrentConnection(id, conn) {
		return
	}
	o, err := proto.DecodeCommandObservation(raw)
	if err != nil {
		return
	}
	p, ok := h.reg.GetPeer(id)
	if !ok || p.Backend != proto.AgentCodex || p.Source != proto.SourceCodexAppServer {
		return
	}
	if o.RuntimeSessionID != a.runtimeSessionID {
		return
	}
	current := h.commandAdmissionFor(ctx, id)
	if current == nil || current.runtimeSessionID != a.runtimeSessionID || current.durableSessionID != a.durableSessionID {
		return
	}
	binding, err := h.store.GetSessionBinding(ctx, a.durableSessionID)
	if err != nil || binding == nil || binding.Status != state.BindingActive || binding.CurrentExecutorPeerID == nil || *binding.CurrentExecutorPeerID != string(id) {
		return
	}
	// Recheck after DB lookup: the previous socket may have been replaced.
	if !h.transport.IsCurrentConnection(id, conn) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now().UTC()
	second := now.Unix()
	if a.second != second {
		a.second = second
		a.count = 0
	}
	a.count++
	if a.count > 16 {
		return
	} // telemetry is lossy/partial, never retry in a tight loop
	subject := o.SubjectID(p.Machine, binding.RepowireSessionID)
	if a.starts == nil {
		a.starts = map[string]bool{}
	}
	if o.Phase == "started" && !a.starts[subject] && len(a.starts) >= 128 {
		return
	}
	if o.Phase == "completed" && !a.starts[subject] {
		start := o
		start.Phase = "started"
		found, readErr := h.store.RetainedActivity(ctx, start.EventID(p.Machine, binding.RepowireSessionID), h.attachmentRetention.ContentCutoff(now))
		if readErr != nil || !found {
			return
		}
	}
	// Ownership is server-derived. Exclude changing peer labels from the durable
	// payload so the exact same source observation is stable across reconnects.
	data := map[string]any{"version": 1, "family": "tool", "kind": "command", "subject_id": subject,
		"runtime_session_id": o.RuntimeSessionID, "repowire_session_id": binding.RepowireSessionID, "machine": p.Machine, "turn_id": o.TurnID,
		"observation": o, "state": o.State(), "authority": "bridge_observed", "coverage": "partial", "freshness": "last_observed"}
	e := peer.Event{EventID: o.EventID(p.Machine, binding.RepowireSessionID), Type: proto.ActivityEvent, Timestamp: now, PeerID: id, SessionID: proto.PeerID(binding.RepowireSessionID), Payload: data}
	result, err := h.store.InsertActivity(ctx, e)
	if err != nil {
		log.Printf("activity: insert failed for peer %s", id)
		return
	}
	if result == "conflict" {
		// Preserve the first observation, but make ambiguity durable and visible.
		// This marker carries references only, never the conflicting preview.
		marker := peer.Event{EventID: e.EventID + "-conflict", Type: proto.ActivityEvent, Timestamp: now, PeerID: id, SessionID: e.SessionID, Payload: map[string]any{
			"version": 1, "family": "tool", "kind": "command", "subject_id": subject, "runtime_session_id": o.RuntimeSessionID,
			"repowire_session_id": binding.RepowireSessionID, "machine": p.Machine, "turn_id": o.TurnID, "conflict_phase": o.Phase,
			"state": proto.CommandState{Lifecycle: "unknown", Outcome: "unknown", Conflict: true}, "authority": "daemon_recorded", "coverage": "partial", "freshness": "last_observed"}}
		inserted, markerErr := h.store.InsertActivity(ctx, marker)
		if markerErr != nil {
			log.Printf("activity: conflict marker insert failed for peer %s", id)
			return
		}
		if inserted == "inserted" {
			h.reg.PublishStoredEvent(marker)
		}
		return
	}
	if o.Phase == "started" {
		a.starts[subject] = true
	}
	if o.Phase == "completed" {
		delete(a.starts, subject)
	}
	if result == "inserted" {
		h.reg.PublishStoredEvent(e)
	}
}

// filterActivity applies the same content cutoff to DB-hydrated and live
// memory-window reads. Advancing stream cursors still uses the unfiltered batch.
func (h *Hub) filterActivity(events []map[string]any, now time.Time) []map[string]any {
	cutoff := h.attachmentRetention.ContentCutoff(now)
	out := make([]map[string]any, 0, len(events))
	for _, e := range events {
		if e["type"] == proto.ActivityEvent {
			stamp, _ := e["timestamp"].(string)
			at, err := time.Parse(time.RFC3339Nano, stamp)
			if err != nil || (!cutoff.IsZero() && at.Before(cutoff)) {
				continue
			}
		}
		out = append(out, e)
	}
	return out
}
