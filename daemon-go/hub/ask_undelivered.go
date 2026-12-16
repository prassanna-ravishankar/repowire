package hub

import (
	"context"
	"log"
	"time"

	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// settleUndelivered is the tracker's settle socket (#1438): of the open asks
// it is about to read, it closes as undelivered each whose queued copy left
// the queue without reaching its holder (service.UndeliveredOutcome), and
// records the close on its trace. Copies past their TTL are swept first, so
// one no queue read has met yet still counts. A copy is judged by the ask's
// trace and its own (a replay's receipt is traced under the copy's delivery
// id), and one still awaiting a replay's receipt is left until that
// resolves: the holder taking it wins over its expiry.
func (h *Hub) settleUndelivered(ctx context.Context, open []*service.Ask) {
	if h.store == nil || h.asks == nil {
		return
	}
	if err := h.store.ExpireDeliveries(ctx, time.Now()); err != nil {
		log.Printf("asks: expire queued deliveries: %v", err)
		return
	}
	ids := make([]string, len(open))
	for i, ask := range open {
		ids[i] = ask.CorrelationID
	}
	stages, err := h.store.StagesForMany(ctx, ids)
	if err != nil {
		log.Printf("asks: read traces to settle undelivered asks: %v", err)
		return
	}
	var copies []string
	for _, ask := range open {
		for _, r := range stages[ask.CorrelationID] {
			if r.DeliveryID != "" && r.DeliveryID != ask.CorrelationID {
				copies = append(copies, r.DeliveryID)
			}
		}
	}
	copyStages, err := h.store.StagesForMany(ctx, copies)
	if err != nil {
		log.Printf("asks: read queued copies' traces: %v", err)
		return
	}
	for _, ask := range open {
		rows, held := h.askAndCopyStages(ask, stages[ask.CorrelationID], copyStages)
		if held {
			continue
		}
		outcome, ok := service.UndeliveredOutcome(rows, ask.ToPeerID, service.AssignedAt(ask))
		if !ok {
			continue
		}
		closed, ok := h.asks.CloseUndeliveredIf(ctx, ask.CorrelationID, ask.Generation)
		if !ok {
			continue
		}
		detail := map[string]any{"close_reason": service.CloseUndelivered, "queue_outcome": outcome}
		h.closeOutcome(ctx, closed, detail)
		h.traceAsk(ctx, closed.CorrelationID, "closed", "fail", closed, detail)
	}
}

// askAndCopyStages is an ask's trace with its queued copies' own traces
// added, and whether one of its holder's copies still awaits a receipt.
func (h *Hub) askAndCopyStages(ask *service.Ask, rows []state.TraceRow, copyStages map[string][]state.TraceRow) ([]state.TraceRow, bool) {
	out := append([]state.TraceRow(nil), rows...)
	seen := map[string]bool{ask.CorrelationID: true}
	for _, r := range rows {
		if seen[r.DeliveryID] || r.DeliveryID == "" {
			continue
		}
		seen[r.DeliveryID] = true
		if h.held(ask.ToPeerID, r.DeliveryID) {
			return nil, true
		}
		out = append(out, copyStages[r.DeliveryID]...)
	}
	return out, false
}
