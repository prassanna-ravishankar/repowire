package codexbridge

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

// Source contract: openai/codex rust-v0.172.0, peeled commit
// 3d86e43b075adeba2193ec5c22ac92f55afd82e6, generated v2 ThreadItem,
// ItemStartedNotification and ItemCompletedNotification. This is source-derived
// compatibility, not a captured provider fixture or a live execution proof.
func commandProfileSupported(userAgent string) bool {
	fields := strings.Fields(userAgent)
	if len(fields) == 0 {
		return false
	}
	parts := strings.Split(fields[0], "/")
	return len(parts) == 2 && parts[0] != "" && parts[1] == "0.172.0"
}

// postCommandObservation is called ONLY from live item notification dispatch.
// thread/read and completed-turn backfill MUST NOT call it.
func (b *Bridge) postCommandObservation(params map[string]any, phase string) {
	if !b.commandActivity.Load() {
		return
	}
	p := b.thread(stringValue(params, "threadId"))
	if p == nil {
		return
	}
	item, _ := params["item"].(map[string]any)
	if stringValue(item, "type") != "commandExecution" {
		return
	}
	turn := stringValue(params, "turnId")
	p.mu.Lock()
	conn, active := p.conn, p.activeTurn
	p.mu.Unlock()
	if conn == nil || turn == "" || turn != active {
		return
	}
	o, ok := mapCommandObservation(p.id, turn, item, phase)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(b.ctx, 200*time.Millisecond)
	defer cancel()
	p.writeMesh(ctx, conn, o)
}

// mapCommandObservation is a pure decoder tested against source-contract-derived
// examples. It does not assert that an installed runtime emitted an example.
func mapCommandObservation(runtime, turn string, item map[string]any, phase string) (proto.CommandObservation, bool) {
	if stringValue(item, "type") != "commandExecution" {
		return proto.CommandObservation{}, false
	}
	if _, ok := item["command"].(string); !ok {
		return proto.CommandObservation{}, false
	}
	o := proto.CommandObservation{Type: proto.FrameActivity, Profile: proto.CommandProfile, RuntimeSessionID: runtime, TurnID: turn, ItemID: stringValue(item, "id"), Phase: phase, Status: stringValue(item, "status")}
	o.Command, o.CommandTruncated = proto.BoundActivityText(stringValue(item, "command"), proto.CommandLimit)
	if phase == "completed" {
		if output, ok := item["aggregatedOutput"].(string); ok {
			value, cut := proto.BoundActivityText(output, proto.OutputLimit)
			o.Output = &value
			o.OutputTruncated = cut
		}
		// Notifications decode numbers as float64. Require an exact integer, never
		// coerce absent/null to zero or promote arbitrary fields to a process result.
		switch n := item["exitCode"].(type) {
		case float64:
			if n >= -2147483648 && n <= 2147483647 && n == float64(int(n)) {
				v := int(n)
				o.ExitCode = &v
			}
		case json.Number:
			if v, err := n.Int64(); err == nil && v >= -2147483648 && v <= 2147483647 {
				v := int(v)
				o.ExitCode = &v
			}
		}
	}
	o = proto.BoundCommandEnvelope(o)
	if o.Validate() != nil {
		return o, false
	}
	return o, true
}
