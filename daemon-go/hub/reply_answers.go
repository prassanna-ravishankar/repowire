package hub

// A reply that answers an open ask (#734). When the human replies to
// something (in_reply_to) and that something is an open ask they hold, or a
// message from that ask's asker that points at it, the reply answers the ask
// instead of opening a new one. One rule, in the daemon, for every surface:
// the app's and the dashboard's Reply, Telegram's swipe-reply and its plain
// text right under a message.

import (
	"context"
	"github.com/repowire/repowire/daemon-go/proto"
	"strings"

	"github.com/repowire/repowire/daemon-go/state"
)

// fromHuman reports whether a sender name is the human: the human peer by id
// or name, or a surface that speaks for them (the dashboard).
func (h *Hub) fromHuman(from string) bool {
	human, _ := h.humanPeer()
	if human == "" || from == "" {
		return false
	}
	owner := h.inbox.OwnerOf(from)
	if p := h.senderPeer(&owner); p != nil {
		return p.PeerID == human
	}
	return false
}

// askAnsweredBy is the human's item for the open ask a reply to ref answers:
// ref names the ask (its correlation id, or the human's item for it), or a
// message to the human from the ask's asker whose in_reply_to or
// correlation_id names that ask. nil when the reply answers nothing open.
func (h *Hub) askAnsweredBy(ctx context.Context, ref string) *state.InboxItem {
	ref = strings.TrimSpace(ref)
	if h.inbox == nil || ref == "" {
		return nil
	}
	if item := h.openAskItem(ctx, ref, ""); item != nil {
		return item
	}
	item, err := h.inbox.Get(ctx, ref)
	if err == nil && item == nil {
		item, err = h.inbox.ItemByDelivery(ctx, ref)
	}
	if err != nil || item == nil || item.Direction != state.InboxIn {
		return nil
	}
	if item.Kind == "ask" {
		if h.inbox.TextAnswerable(item) {
			return item
		}
		return nil
	}
	// A message from an asker that points at its own open ask.
	for _, named := range []string{item.InReplyTo, item.CorrelationID} {
		if named == "" || named == item.ID {
			continue
		}
		if strings.HasPrefix(named, "inb-") {
			if pointed, _ := h.inbox.Get(ctx, named); pointed != nil {
				named = pointed.CorrelationID
			}
		}
		if ask := h.openAskItem(ctx, named, item.FromPeerID); ask != nil {
			return ask
		}
	}
	return nil
}

// openAskItem is the human's text-answerable item for open ask cid, asked by
// asker when asker is set. nil when there is none.
func (h *Hub) openAskItem(ctx context.Context, cid, asker string) *state.InboxItem {
	if cid == "" {
		return nil
	}
	items, err := h.inbox.AskItems(ctx, cid)
	if err != nil {
		return nil
	}
	for i := range items {
		if (asker == "" || items[i].FromPeerID == asker) && h.inbox.TextAnswerable(&items[i]) {
			return &items[i]
		}
	}
	return nil
}

// addressesAsker reports whether a reply's recipient fits the ask it would
// answer: none named (the reply goes where the ask came from) or the ask's
// asker. A reply addressed to someone else is a message to them.
func (h *Hub) addressesAsker(req AskRequest, item *state.InboxItem) bool {
	if req.ToPeer == "" {
		return true
	}
	if req.ToPeer == item.FromPeerID {
		return true // the asker by id, even when it has left the registry
	}
	// An asker on another machine, by the address its remote ref gives
	// (peer_id@machine) or by name@machine as it was recorded.
	if ref := proto.Remote(item.FromPeerID); ref != nil {
		return req.ToPeer == ref.Address || req.ToPeer == item.FromName
	}
	to := req.ToPeer
	if p := h.senderPeer(&to); p != nil {
		return string(p.PeerID) == item.FromPeerID
	}
	return false
}
