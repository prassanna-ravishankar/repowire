package hub

import (
	"context"
	"log"
	"time"

	"github.com/repowire/repowire/daemon-go/service"
)

// settleUndelivered is the tracker's settle socket (#1438): of the open asks
// it is about to read, it closes as undelivered each whose queued copy left
// the queue without reaching its holder (service.UndeliveredOutcome), and
// records the close on its trace. Copies past their TTL are swept first, so
// one no queue read has met yet still counts.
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
	for _, ask := range open {
		outcome, ok := service.UndeliveredOutcome(stages[ask.CorrelationID], ask.ToPeerID, service.AssignedAt(ask))
		if !ok {
			continue
		}
		closed, ok := h.asks.Close(ctx, ask.CorrelationID, service.CloseUndelivered)
		if !ok {
			continue
		}
		detail := map[string]any{"close_reason": service.CloseUndelivered, "queue_outcome": outcome}
		h.closeOutcome(ctx, closed, detail)
		h.traceAsk(ctx, closed.CorrelationID, "closed", "fail", closed, detail)
	}
}
