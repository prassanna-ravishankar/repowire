package hub

import (
	"context"
	"log"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// HumanSendsToMail is the mail model's one-time step at upgrade: the
// human's own asks to agents on this machine that are still open become
// mail. Each is closed (CloseMail) so no agent is reminded of it, its item
// in the human's conversation reads as sent mail, and a copy still queued
// for an agent that is away is kept as a plain message. An agent that acks
// one with a message still reaches the human on its thread (ackDirect).
// Asks the human holds (the agents' questions) and asks to agents on other
// machines are left as they are. Later starts find none: the human's sends
// no longer open asks. Run at startup, after asks are restored.
func (h *Hub) HumanSendsToMail(ctx context.Context) (int, error) {
	if h.inbox == nil || h.ask == nil || h.ask.asks == nil || h.store == nil {
		return 0, nil
	}
	human, _ := h.inbox.Human()
	if human == "" {
		return 0, nil
	}
	n := 0
	for _, ask := range h.ask.asks.OpenAsks() {
		if ask.FromPeerID != human || ask.ToPeerID == human || proto.IsRemotePeerID(ask.ToPeerID) {
			continue
		}
		cid := ask.CorrelationID
		if _, err := h.store.QueuedAskToNotify(ctx, cid); err != nil {
			return n, err
		}
		if _, err := h.store.OutboundAskToMail(ctx, cid); err != nil {
			return n, err
		}
		if _, ok := h.ask.asks.Close(ctx, cid, service.CloseMail); ok {
			n++
		} else {
			log.Printf("inbox: %s became mail but its ask did not close", cid)
		}
	}
	return n, nil
}
