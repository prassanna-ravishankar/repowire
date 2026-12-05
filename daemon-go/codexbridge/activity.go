package codexbridge

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/repowire/repowire/daemon-go/proto"
)

// Source contract: openai/codex rust-v0.172.0, peeled commit
// 3d86e43b075adeba2193ec5c22ac92f55afd82e6, generated v2 ThreadItem,
// ItemStartedNotification and ItemCompletedNotification. This is source-derived
// compatibility, not a captured provider fixture or a live execution proof.
// rust-v0.174.0 (2d42293d1d32079068f1e4ed8aa70fdbf146ec01) has the same
// command variant, notification schema and identity/status/output conversion.
// Only these two exact initialized versions use the historical logical profile.
func commandProfileSupported(userAgent string) bool {
	fields := strings.Fields(userAgent)
	if len(fields) == 0 {
		return false
	}
	parts := strings.Split(fields[0], "/")
	return len(parts) == 2 && parts[0] != "" && (parts[1] == "0.172.0" || parts[1] == "0.174.0")
}

// postActivityObservation is called ONLY from live item notification dispatch.
// thread/read and completed-turn backfill MUST NOT call it.
func (b *Bridge) postActivityObservation(params map[string]any, phase string) {
	d := b.activityDiagnostics.Load()
	item, _ := params["item"].(map[string]any)
	d.noteKind(stringValue(item, "type"), phase)
	if !b.commandActivity.Load() {
		d.noteReason(diagProfileDisabled)
		return
	}
	p := b.thread(stringValue(params, "threadId"))
	if p == nil {
		d.noteReason(diagThreadUntracked)
		return
	}
	if kind := stringValue(item, "type"); kind != "commandExecution" {
		if kind == "mcpToolCall" || kind == "dynamicToolCall" {
			b.postToolObservation(params, item, phase, p, d)
		} else {
			d.noteReason(diagNonCommand)
		}
		return
	}
	turn := stringValue(params, "turnId")
	p.mu.Lock()
	conn, active, sender := p.conn, p.activeTurn, p.commandSender
	p.mu.Unlock()
	// Only a start must belong to the currently active turn. A live result
	// may legitimately arrive after final chat/turn completion; the daemon
	// admits it only against an exact retained start on this runtime binding.
	if conn == nil || sender == nil || turn == "" {
		d.noteReason(diagMeshUnavailable)
		return
	}
	if phase == "started" && turn != active {
		d.noteReason(diagStartTurnMismatch)
		return
	}
	o, ok := mapCommandObservation(p.id, turn, item, phase)
	if !ok {
		d.noteReason(diagInvalidCommand)
		return
	}
	if sender.offer(o, d) {
		d.noteReason(diagQueueAccepted)
	} else {
		d.noteReason(diagQueueBusy)
	}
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

// commandSender has one worker and at most one pending frame per connection.
// The provider read/RPC loop never waits for writeMu or network I/O.
type queuedCommand struct {
	observation proto.ActivityObservation
	diagnostics *activityConnectionDiagnostics
}

type commandSender struct {
	queue chan queuedCommand
	done  chan struct{}
}

func newCommandSender(ctx context.Context, write func(queuedCommand)) *commandSender {
	s := &commandSender{queue: make(chan queuedCommand, 1), done: make(chan struct{})}
	go func() {
		defer close(s.done)
		for {
			select {
			case <-ctx.Done():
				return
			case o := <-s.queue:
				if ctx.Err() != nil {
					return
				}
				write(o)
			}
		}
	}()
	return s
}
func (s *commandSender) offer(o proto.ActivityObservation, d *activityConnectionDiagnostics) bool {
	select {
	case <-s.done:
		return false
	default:
	}
	select {
	case s.queue <- queuedCommand{o, d}:
		return true
	default:
		return false
	}
}

// startCommandSender uses the normal connection lifetime, never a telemetry
// deadline (coder/websocket closes a connection on write-context cancellation).
// One bounded frame still shares normal writer backpressure; it is not a
// zero-latency guarantee for other traffic. Busy control writers get priority.
func (p *threadPeer) startCommandSender(ctx context.Context, conn *websocket.Conn) *commandSender {
	return newCommandSender(ctx, func(q queuedCommand) {
		o, d := q.observation, q.diagnostics
		if p.controlWrites.Load() > 0 || !p.writeMu.TryLock() {
			d.noteReason(diagWriterBusy)
			return
		}
		defer p.writeMu.Unlock()
		p.mu.Lock()
		current := p.conn == conn
		p.mu.Unlock()
		if !current {
			d.noteReason(diagSocketReplaced)
			return
		}
		if err := wsjson.Write(ctx, conn, o); err != nil {
			d.noteReason(diagWriteFailed)
		} else {
			d.noteReason(diagWriteSent)
		}
	})
}
