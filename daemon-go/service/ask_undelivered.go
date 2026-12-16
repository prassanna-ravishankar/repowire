package service

import (
	"context"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

// askReached are the stages after which a holder had the ask: anything that
// handed it over, even without a receipt. A websocket_sent whose transport
// is deferred is not one: it says the ask waits in a queue (a busy holder,
// an unreachable one, an ACP peer's inbox).
var askReached = map[string]bool{
	state.QueueDequeued: true, "websocket_sent": true, "hook_received": true, "delivered": true,
	"thread_input_accepted": true, "pane_injected": true, "inbox_stored": true, "remote_delivered": true,
}

// UndeliveredOutcome reads an ask's trace for its holder since it was
// assigned there, and names how its queued copy left the queue undelivered:
// expired, lost, or dropped by the per-peer cap. A drop because the ask
// moved or closed is not one, and nor is any copy the holder was handed.
func UndeliveredOutcome(rows []state.TraceRow, holder proto.PeerID, since time.Time) (string, bool) {
	since = since.Truncate(time.Millisecond)
	outcome := ""
	for _, r := range rows {
		if proto.PeerID(r.PeerID) != holder {
			continue
		}
		if at, err := time.Parse(time.RFC3339Nano, r.TS); err != nil || at.Before(since) {
			continue
		}
		switch {
		case askReached[r.Stage] && !(r.Stage == "websocket_sent" && r.Detail["transport"] == "deferred"):
			return "", false
		case r.Stage == state.QueueExpired || r.Stage == state.QueueLost:
			outcome = r.Stage
		case r.Stage == state.QueueDropped && r.Detail["reason"] == "queue_cap":
			outcome = r.Stage
		}
	}
	return outcome, outcome != ""
}

// CloseUndeliveredIf closes cid as undelivered only while it is still the
// assignment the settle socket read (generation), open, and not claimed for
// a reply or a hand-off. It reports the closed ask.
func (t *AskTracker) CloseUndeliveredIf(ctx context.Context, cid string, generation int) (*Ask, bool) {
	t.mu.Lock()
	t.markChanged()
	defer t.unlock()
	ask, ok := t.asks[cid]
	if !ok || ask.Closed || ask.Generation != generation || t.claimedLocked(cid) || !t.guardLocked(ask, CloseUndelivered) {
		return nil, false
	}
	t.closeLocked(ask, CloseUndelivered)
	return ask.clone(), true
}

// SetSettleUndelivered installs the socket the tracker runs before it reads
// open asks for a caller (the Stop reminder, a wait, the TTL sweep): fn
// closes any of them whose queued copy never reached its holder. It runs
// without the tracker's lock and may call back into it.
func (t *AskTracker) SetSettleUndelivered(fn func(ctx context.Context, open []*Ask)) {
	t.mu.Lock()
	defer t.unlock()
	t.settleUndelivered = fn
}

// settleOpen hands the open asks match selects to the settle socket.
func (t *AskTracker) settleOpen(ctx context.Context, match func(*Ask) bool) {
	t.mu.Lock()
	fn := t.settleUndelivered
	var open []*Ask
	if fn != nil {
		for _, ask := range t.asks {
			if !ask.Closed && match(ask) {
				open = append(open, ask.clone())
			}
		}
	}
	t.unlock()
	if len(open) > 0 {
		fn(ctx, open)
	}
}
