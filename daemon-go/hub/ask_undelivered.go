package hub

import (
	"context"
	"log"
	"time"

	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// askAccepted are the stages by which a holder's copy of an ask reached it.
// hook_received is not one: a hook that received a frame may still have
// failed to inject it.
var askAccepted = map[string]bool{
	"pane_injected": true, "thread_input_accepted": true, "inbox_stored": true,
	"remote_delivered": true, state.QueueDequeued: true,
}

// askAssigned are the stages that hand an ask to a holder.
var askAssigned = map[string]bool{"created": true, "delegated": true, "reassigned": true}

// undeliveredAsks is the tracker's Undelivered socket (#1470): it settles an
// open ask whose holder's queued copy left the queue undelivered.
func (h *Hub) undeliveredAsks() service.Undelivered {
	return service.Undelivered{Lost: h.lostAskCopies, Closed: h.recordUndelivered}
}

// lostAskCopies reads the traces of asks and returns, for each whose holder's
// copy left the queue undelivered since the holder's assignment with nothing
// accepting it, the queue exit that ended it.
func (h *Hub) lostAskCopies(ctx context.Context, asks []*service.Ask) map[string]string {
	if h.store == nil || len(asks) == 0 {
		return nil
	}
	ids := make([]string, len(asks))
	for i, a := range asks {
		ids[i] = a.CorrelationID
	}
	// A copy past its TTL records its exit only when swept: sweep first, on
	// this read, so an expired copy settles its ask without waiting for
	// another queue operation.
	if err := h.store.SweepExpired(ctx, time.Time{}); err != nil {
		log.Printf("ask: sweep expired copies before settling asks: %v", err)
	}
	traces, err := h.store.StagesForMany(ctx, ids)
	if err != nil {
		log.Printf("ask: read traces to settle undelivered asks: %v", err)
		return nil
	}
	out := map[string]string{}
	for _, a := range asks {
		if outcome := lostCopy(traces[a.CorrelationID], string(a.ToPeerID)); outcome != "" && !h.holderRead(ctx, a) {
			out[a.CorrelationID] = outcome
		}
	}
	return out
}

// holderRead reports whether ask's holder read its own message of the ask
// (through its inbox) before its queued copy left: then the ask reached it,
// and it can still answer. A read that cannot be checked counts as read: an
// ask is never closed on a guess.
func (h *Hub) holderRead(ctx context.Context, ask *service.Ask) bool {
	id, err := h.store.AskMessageID(ctx, string(ask.ToPeerID), ask.CorrelationID)
	if err != nil {
		log.Printf("ask %s: read check: %v", ask.CorrelationID, err)
		return true
	}
	if id == "" {
		return false
	}
	msg, err := h.store.PeerMessage(ctx, id)
	if err != nil {
		log.Printf("ask %s: read check: %v", ask.CorrelationID, err)
		return true
	}
	return msg != nil && msg.ReadAt != ""
}

// lostCopy is the queue exit that ended holder's copy of an ask, read from
// the ask's stages (seq order): the last since the holder's assignment, or
// "" when none ended it or a stage since then shows the holder took it.
func lostCopy(rows []state.TraceRow, holder string) string {
	from := 0
	for i, r := range rows {
		if askAssigned[r.Stage] && r.PeerID == holder {
			from = i
		}
	}
	lost := ""
	for _, r := range rows[from:] {
		if r.PeerID != holder {
			continue
		}
		switch {
		case askAccepted[r.Stage], r.Stage == "websocket_sent" && r.Detail["transport"] != "deferred",
			r.Stage == "reminded" && r.Status == "delivered": // its reminder reached it
			return ""
		case r.Stage == state.QueueExpired, r.Stage == state.QueueLost,
			r.Stage == state.QueueDropped && r.Detail["reason"] == "queue_cap":
			lost = r.Stage
		}
	}
	return lost
}

// recordUndelivered records the close settlement made: its outcome and the
// terminal stage, naming how the copy left the queue.
func (h *Hub) recordUndelivered(ctx context.Context, ask *service.Ask, queueOutcome string) {
	// The close is decided; its record finishes even if the read that
	// settled it is cancelled.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	detail := map[string]any{"close_reason": service.CloseUndelivered, "queue_outcome": queueOutcome}
	h.closeOutcome(wctx, ask, detail)
	h.traceAsk(wctx, ask.CorrelationID, "closed", "fail", ask, detail)
}
