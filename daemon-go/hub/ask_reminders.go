package hub

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// Open-question reminders (within, not on top of). A peer that finishes a
// turn while still holding a structured question it had before that turn
// began gets one reminder, as mail from the daemon, and is never blocked from
// ending the turn. The mail reaches it the way all mail does: an idle Claude
// Code or Codex App Server session starts a turn on it; a hooks-only Codex
// session gets it at its next Stop, with its other queued mail.
//
// The turn boundaries come from the peers' own status reports (busy or
// working starts a turn, an idle report ends it); nothing polls. Each ask is
// reminded at most once: claimed in memory first, so two turn ends in quick
// succession cannot both send it, and recorded as its "reminded" trace stage
// once the mail is delivered or queued, so a restart does not repeat it. A
// send that fails is not recorded and its claim is released: the next turn
// end tries again.

// reminderSender is who the reminder comes from; ':' keeps it off any peer's
// address, as spawnSender.
const reminderSender = "repowire:reminder"

type askReminders struct {
	mu        sync.Mutex
	turnStart map[proto.PeerID]time.Time
	// claimed is each ask reminded since the daemon started. Bounded by
	// claimedCap: past it, it is cleared and the trace stage still holds.
	claimed map[string]bool
}

const claimedCap = 4096

// claim reports whether this call is the one to remind of cid.
func (rm *askReminders) claim(cid string) bool {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if rm.claimed[cid] {
		return false
	}
	if len(rm.claimed) >= claimedCap {
		rm.claimed = map[string]bool{}
	}
	rm.claimed[cid] = true
	return true
}

// release gives cid back after a failed send, for the next turn end.
func (rm *askReminders) release(cid string) {
	rm.mu.Lock()
	delete(rm.claimed, cid)
	rm.mu.Unlock()
}

// wireAskReminders watches peer status for turn ends, once.
func (h *Hub) wireAskReminders() {
	if h.reg == nil || h.ask == nil || h.reminders != nil {
		return
	}
	rm := &askReminders{turnStart: map[proto.PeerID]time.Time{}, claimed: map[string]bool{}}
	h.reminders = rm
	h.reg.ObserveEvents(func(e peer.Event) {
		if e.Type != "peer_status" || e.PeerID == "" {
			return
		}
		status, _ := e.Payload["status"].(string)
		turn, _ := e.Payload["turn_state"].(string)
		switch {
		case status == string(proto.StatusBusy) || turn == string(proto.TurnWorking):
			rm.mu.Lock()
			if _, open := rm.turnStart[e.PeerID]; !open {
				rm.turnStart[e.PeerID] = e.Timestamp
			}
			rm.mu.Unlock()
		case turn == string(proto.TurnIdle) || (turn == "" && status == string(proto.StatusOnline)):
			rm.mu.Lock()
			start, open := rm.turnStart[e.PeerID]
			delete(rm.turnStart, e.PeerID)
			rm.mu.Unlock()
			if open {
				// Off the registry's lock, as ObserveEvents asks.
				go h.remindHeld(context.Background(), e.PeerID, start)
			}
		}
	})
}

// remindHeld sends holder one reminder for each structured question it held
// from before its turn began at start and has not been reminded of.
func (h *Hub) remindHeld(ctx context.Context, holder proto.PeerID, start time.Time) {
	held, err := h.ask.asks.PendingForPeer(ctx, holder, -1, "inbound")
	if err != nil {
		return
	}
	for _, ask := range held {
		if ask.ToPeerID != holder || !h.remindsHolder(ask) || !ask.CreatedAt.Before(start) || h.reminded(ctx, ask.CorrelationID) || !h.reminders.claim(ask.CorrelationID) {
			continue
		}
		id := ask.CorrelationID
		if h.messages != nil {
			if mid, _ := h.messages.AskMessageID(ctx, string(holder), ask.CorrelationID); mid != "" {
				id = mid
			}
		}
		// The reminder is traced as its own notify, as the notify route
		// traces one: a queued copy's later exit is recorded only for a
		// traced delivery, and the ask's "reminded" stage names it (#1516).
		delivery := service.NewNotifyDeliveryID()
		if h.deliveryTraces != nil {
			_ = h.deliveryTraces.RecordTrace(ctx, delivery, "notify", "created", "", delivery, string(holder), reminderSender,
				map[string]any{"to_peer": string(holder), "reminds": ask.CorrelationID})
		}
		res, err := h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: reminderSender, ToPeer: string(holder), Text: reminderText(ask, id), BypassCircle: true, DeliveryID: delivery})
		outcome := ""
		switch {
		case err != nil:
		case res.Delivered() && !res.Refused():
			outcome = "delivered"
		case res.Queued():
			outcome = "queued"
		}
		if outcome == "" {
			h.reminders.release(ask.CorrelationID)
			log.Printf("ask %s: reminder to %s not delivered, retried at its next turn end: %v", ask.CorrelationID, holder, err)
			continue
		}
		// A queued reminder's later acceptance is traced under its own
		// delivery: the ask's stage names it, so the undelivered warning
		// can clear on it (#1516).
		var detail map[string]any
		if outcome == "queued" {
			detail = map[string]any{"reminder_delivery_id": delivery}
		}
		h.traceAsk(ctx, ask.CorrelationID, "reminded", outcome, ask, detail)
	}
}

// stageReader is the read side of the trace ledger traceAsk writes to.
type stageReader interface {
	StagesFor(ctx context.Context, traceID string) ([]state.TraceRow, error)
}

// reminded reports whether ask cid already had its reminder, read from the
// same ledger the "reminded" stage is written to.
func (h *Hub) reminded(ctx context.Context, cid string) bool {
	traces, ok := h.deliveryTraces.(stageReader)
	if !ok {
		return false
	}
	rows, err := traces.StagesFor(ctx, cid)
	if err != nil {
		return true // unknown: never risk a second reminder
	}
	for _, row := range rows {
		if row.Stage == "reminded" {
			return true
		}
	}
	return false
}

func reminderText(ask *service.Ask, id string) string {
	return fmt.Sprintf("Still open, from @%s: %s\n%s", ask.FromPeerName, service.AskPreview(ask.Text), proto.AskHint(id, true))
}
