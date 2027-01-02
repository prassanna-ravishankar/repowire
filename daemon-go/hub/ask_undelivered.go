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
	"remote_delivered": true,
}

// askAssigned are the stages that hand an ask to a holder.
var askAssigned = map[string]bool{"created": true, "delegated": true, "reassigned": true}

// undeliveredAsks is the tracker's Undelivered socket (#1470): it warns an
// open ask whose holder's queued copy left the queue undelivered.
func (h *Hub) undeliveredAsks() service.Undelivered {
	return service.Undelivered{Lost: h.lostAskCopies, Warned: h.recordUndelivered}
}

// lostAskCopies reads the traces of asks and returns, for each, the queue exit
// that ended its holder's copy since the holder's assignment with nothing
// accepting it, or service.AskTaken when the holder is shown to have it. A
// trace read that fails is an error: nothing is known.
func (h *Hub) lostAskCopies(ctx context.Context, asks []*service.Ask) (map[string]string, error) {
	if h.store == nil || len(asks) == 0 {
		return nil, nil
	}
	ids := make([]string, len(asks))
	for i, a := range asks {
		ids[i] = a.CorrelationID
	}
	// A copy past its TTL records its exit only when swept: sweep first, on
	// this read, so an expired copy warns its asker without waiting for
	// another queue operation.
	if err := h.store.SweepExpired(ctx, time.Time{}); err != nil {
		log.Printf("ask: sweep expired copies before reading asks: %v", err)
	}
	traces, err := h.store.StagesForMany(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	reminders := map[string][]string{} // ask -> its queued reminders' deliveries
	var reminderIDs []string
	for _, a := range asks {
		outcome := lostCopy(traces[a.CorrelationID], string(a.ToPeerID))
		if outcome != "" && outcome != service.AskTaken {
			if ids := queuedReminders(traces[a.CorrelationID], string(a.ToPeerID)); len(ids) > 0 {
				reminders[a.CorrelationID] = ids
				reminderIDs = append(reminderIDs, ids...)
			}
		}
		if outcome != "" {
			out[a.CorrelationID] = outcome
		}
	}
	if len(reminderIDs) == 0 {
		return out, nil
	}
	// A reminder queued for the holder and taken later reached it as surely
	// as one delivered live (#1516).
	reminderTraces, err := h.store.StagesForMany(ctx, reminderIDs)
	if err != nil {
		return nil, err
	}
	for _, a := range asks {
		for _, id := range reminders[a.CorrelationID] {
			if lostCopy(reminderTraces[id], string(a.ToPeerID)) == service.AskTaken {
				out[a.CorrelationID] = service.AskTaken
			}
		}
	}
	return out, nil
}

// queuedReminders are the deliveries of the reminders queued for holder
// since its assignment, read from the ask's "reminded" stages.
func queuedReminders(rows []state.TraceRow, holder string) []string {
	from := 0
	for i, r := range rows {
		if askAssigned[r.Stage] && r.PeerID == holder {
			from = i
		}
	}
	var ids []string
	for _, r := range rows[from:] {
		if id, _ := r.Detail["reminder_delivery_id"].(string); r.Stage == "reminded" && r.Status == "queued" && r.PeerID == holder && id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// lostCopy is the queue exit that ended holder's copy of an ask, read from
// the ask's stages (seq order): the last since the holder's assignment;
// service.AskTaken when a stage since then shows the holder took it (an
// accept, or a reminder that reached it); "" when neither is recorded.
// A dequeue is a take unless a failed drop or a refusal of the same delivery
// follows it: a drain that found its peer unable to take input drops what it
// dequeued, and a client without receipts has its row dequeued as the frame is
// written, before its failed ack can come (#1618).
func lostCopy(rows []state.TraceRow, holder string) string {
	from := 0
	for i, r := range rows {
		if askAssigned[r.Stage] && r.PeerID == holder {
			from = i
		}
	}
	lost, dequeued := "", map[string]bool{}
	for _, r := range rows[from:] {
		if r.PeerID != holder {
			continue
		}
		switch {
		case r.Stage == state.QueueDequeued:
			dequeued[r.DeliveryID] = true
		case askAccepted[r.Stage], r.Stage == "websocket_sent" && r.Detail["transport"] != "deferred",
			r.Stage == "reminded" && r.Status == "delivered": // its reminder reached it
			return service.AskTaken
		case r.Stage == state.QueueExpired, r.Stage == state.QueueLost,
			r.Stage == state.QueueDropped && failedDrop(r):
			if r.Stage == state.QueueDropped {
				delete(dequeued, r.DeliveryID)
			}
			lost = r.Stage
		case r.Stage == stageInjectionFailed: // its client refused the frame it was dequeued for
			delete(dequeued, r.DeliveryID)
		}
	}
	if len(dequeued) > 0 {
		return service.AskTaken
	}
	return lost
}

// failedDrop says a dropped copy failed to reach its holder (a full queue,
// or a holder that cannot take input: state.FailedDrop), as opposed to one
// dropped because its ask closed or moved (#1523).
func failedDrop(r state.TraceRow) bool {
	reason, _ := r.Detail["reason"].(string)
	return state.FailedDrop[reason]
}

// recordUndelivered records a new warning on the ask's trace: an
// undelivered stage naming how its holder's copy left the queue. The ask
// stays open.
func (h *Hub) recordUndelivered(ctx context.Context, ask *service.Ask, queueOutcome string) {
	// The warning is decided; its record finishes even if the read that
	// noted it is cancelled.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	h.traceAsk(wctx, ask.CorrelationID, "undelivered", "fail", ask, map[string]any{"queue_outcome": queueOutcome})
}
