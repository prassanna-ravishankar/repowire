package hub

// Closing what you sent (#732): ack, called by the sender rather than the
// holder, closes something that no longer needs an answer. In the mail model
// the sender's reply on what it sent does the same (#1036, replyOwn). The asker acking
// its own open ask withdraws it (cancelled on the asker's authority); the
// sender acking its own notice to the human resolves it. Either way the
// human's item leaves needs-reply and unread on every surface and stays in
// history as withdrawn or resolved by its sender. Prass: "Why not just ack its
// own message instead of yet another tool surface."

import (
	"context"
	"net/http"
	"strings"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// defaultWithdrawReason is the cancel reason when the sender gives none.
const defaultWithdrawReason = "no longer needed"

// humanPeer is the human's peer id and name, or "" without an inbox.
func (h *Hub) humanPeer() (proto.PeerID, proto.DisplayName) {
	if h.inbox == nil {
		return "", ""
	}
	return h.inbox.Human()
}

// senderPeer resolves an ack's from_peer to a registered peer, by peer_id
// first, then by name. nil for the operator, the dashboard or an unknown name.
func (h *Hub) senderPeer(from *string) *proto.Peer {
	if from == nil || *from == "" {
		return nil
	}
	if p, ok := h.ask.reg.GetPeer(proto.PeerID(*from)); ok {
		return p
	}
	if p, err := h.ask.reg.GetPeerByName(*from, nil); err == nil {
		return p
	}
	return nil
}

// replyOwn is reply with withdraw=true from the sender of id (#1036): on its
// own open thread, or its own message to the human, it withdraws it with the
// reply as the reason, as the sender's ack did. id is a thread id or the msg-... id
// send returned. handled is false when id is not the caller's to close, so
// the ordinary reply runs.
func (h *Hub) replyOwn(ctx context.Context, from, id string, message *string, attachments []map[string]any) (closed string, handled bool, err error) {
	caller := h.senderPeer(&from)
	if caller == nil {
		return "", false, nil
	}
	id = strings.TrimPrefix(strings.TrimSpace(id), "#")
	if strings.HasPrefix(id, "msg-") {
		if h.messages == nil {
			return "", false, nil
		}
		msg, err := h.messages.Get(ctx, id)
		if err != nil || msg == nil || msg.FromPeerID != string(caller.PeerID) || msg.PeerID == string(caller.PeerID) {
			return "", false, nil
		}
		// The thread it opened, else its delivery: what closeOwn knows.
		id = firstNonempty(msg.CorrelationID, msg.TraceID)
		closed, handled, err := h.closeOwn(ctx, caller, id, message, attachments)
		if handled || err != nil {
			return closed, true, err
		}
		return "", true, routeErr(http.StatusConflict, "you sent "+msg.ID+" to @"+msg.PeerName+" as mail, and nothing on it waits for them to withdraw; reply without withdraw to add to it")
	}
	return h.closeOwn(ctx, caller, id, message, attachments)
}

// followUpOwn is the sender's reply on what it sent, without withdraw: a
// follow-up to its recipient on the same thread (the holder of an ask, the
// human's item), as send with in_reply_to. Nothing closes. handled is false
// when id is not something the caller sent.
//
// A caller that is not a registered peer (an HTTP asker such as the relay's
// MCP app connections, relay-mcp-<grant>) sent nothing but asks, under the
// from_peer it gave, so only an ask of its own is found for it.
func (h *Hub) followUpOwn(ctx context.Context, delivery *service.PeerDelivery, req ReplyRequest) (ReplyResult, bool, error) {
	caller := h.senderPeer(&req.FromPeer)
	self := proto.PeerID(strings.TrimSpace(req.FromPeer))
	if caller != nil {
		self = caller.PeerID
	}
	if self == "" {
		return ReplyResult{}, false, nil
	}
	id := strings.TrimPrefix(strings.TrimSpace(req.MessageID), "#")
	var to, thread string
	if caller != nil && strings.HasPrefix(id, "msg-") {
		if h.messages == nil {
			return ReplyResult{}, false, nil
		}
		msg, err := h.messages.Get(ctx, id)
		if err != nil || msg == nil || msg.FromPeerID != string(caller.PeerID) || msg.PeerID == string(caller.PeerID) {
			return ReplyResult{}, false, nil
		}
		to, thread = h.senderAddress(msg.PeerID, msg.PeerName), firstNonempty(msg.CorrelationID, msg.ID)
	} else if ask, ok := h.ask.asks.Get(id); ok && ask.FromPeerID == self && ask.ToPeerID != self {
		// The ask's holder now, after any hand-off.
		to, thread = h.senderAddress(string(ask.ToPeerID), string(ask.ToPeerName)), id
	} else if caller == nil {
		return ReplyResult{}, false, nil
	} else if item := h.ownHumanItem(ctx, caller, id); item != nil {
		// What send named a send to the human by.
		to, thread = "human", firstNonempty(item.CorrelationID, item.ID)
	} else {
		return ReplyResult{}, false, nil
	}
	if req.OptionID != nil {
		return ReplyResult{}, true, routeErr(http.StatusUnprocessableEntity, "option_id answers a question you hold; "+id+" is one you sent")
	}
	text := ""
	if req.Message != nil {
		text = *req.Message
	}
	if text == "" && len(req.Attachments) == 0 {
		return ReplyResult{}, true, routeErr(http.StatusUnprocessableEntity, "message is required to add to "+id+"; withdraw=true withdraws it")
	}
	sent, err := h.sendMail(ctx, delivery, SendRequest{FromPeer: req.FromPeer, To: to, Message: text, InReplyTo: thread, Attachments: req.Attachments})
	if err != nil {
		return ReplyResult{}, true, err
	}
	if len(sent.Recipients) == 0 {
		return ReplyResult{}, true, routeErr(http.StatusConflict, "the follow-up to "+id+" reached no one")
	}
	return ReplyResult{Outcome: "added", ThreadID: thread, Sent: &sent.Recipients[0]}, true, nil
}

// ownHumanItem is the human's inbox item id names when caller sent it; nil
// otherwise.
func (h *Hub) ownHumanItem(ctx context.Context, caller *proto.Peer, id string) *state.InboxItem {
	if h.inbox == nil || !strings.HasPrefix(id, "inb-") {
		return nil
	}
	item, err := h.inbox.Get(ctx, id)
	if err != nil || item == nil || item.Direction != state.InboxIn || item.FromPeerID != string(caller.PeerID) {
		return nil
	}
	return item
}

// closeOwn handles an ack by the sender of id: its own open ask (not one it
// also holds) or its own notice to the human, by delivery id or inbox item
// id. handled is false when id is neither, so the ordinary ack runs.
func (h *Hub) closeOwn(ctx context.Context, caller *proto.Peer, id string, message *string, attachments []map[string]any) (closed string, handled bool, err error) {
	id = strings.TrimSpace(id)
	// The ack's message is the reason, checked only once the ack is known to
	// be a sender's close: a holder's reply keeps its own limits.
	reason := ""
	withReason := func() error {
		if len(attachments) > 0 {
			return routeErr(http.StatusUnprocessableEntity, "closing what you sent takes a reason, not attachments")
		}
		if message != nil {
			var err error
			reason, err = actionText("reason", *message, false)
			return err
		}
		return nil
	}
	human, _ := h.humanPeer()
	if ask, ok := h.ask.asks.Get(id); ok {
		if ask.FromPeerID != caller.PeerID || ask.ToPeerID == caller.PeerID || proto.IsRemotePeerID(ask.ToPeerID) {
			// The holder's ack, someone else's ask, or a cross-machine ask
			// (settled on the other machine): the ordinary ack decides.
			return "", false, nil
		}
		if err := withReason(); err != nil {
			return "", true, err
		}
		if ask.Closed {
			// Already closed (answered, expired, cancelled): only an unanswered
			// item of the human's is left to settle. With none, nothing is
			// withdrawn, and the ordinary ack answers as it always has.
			if h.inbox == nil || human == "" {
				return "", false, nil
			}
			n, err := h.inbox.WithdrawAsk(ctx, id, string(caller.PeerID), "@"+string(caller.DisplayName), reason)
			if err != nil || n == 0 {
				return "", err != nil, err
			}
			return service.ResolutionWithdrawn, true, nil
		}
		cancelReason := reason
		if cancelReason == "" {
			cancelReason = defaultWithdrawReason
		}
		if _, err := h.cancelAsk(ctx, wireActor{peer: caller}, id, cancelReason); err != nil {
			return "", true, err
		}
		return service.ResolutionWithdrawn, true, nil
	}
	if h.inbox == nil {
		return "", false, nil
	}
	item, err := h.inbox.Get(ctx, id)
	if err == nil && item == nil {
		item, err = h.inbox.ItemByDelivery(ctx, id)
	}
	if err != nil {
		return "", true, err
	}
	if item == nil || item.Direction != "in" {
		return "", false, nil
	}
	if item.FromPeerID != string(caller.PeerID) {
		return "", true, routeErr(http.StatusForbidden, "only its sender can close "+id)
	}
	if err := withReason(); err != nil {
		return "", true, err
	}
	resolution := service.ResolutionResolved
	if item.Kind == service.InboxAsk {
		if item.CorrelationID != "" && item.CorrelationID != id {
			if _, tracked := h.ask.asks.Get(item.CorrelationID); tracked {
				return h.closeOwn(ctx, caller, item.CorrelationID, message, attachments)
			}
		}
		resolution = service.ResolutionWithdrawn // an ask the tracker no longer holds
	}
	changed, err := h.inbox.Resolve(ctx, item, resolution, string(caller.PeerID), "@"+string(caller.DisplayName), reason)
	if err != nil {
		return "", true, err
	}
	if !changed {
		return "", true, routeErr(http.StatusConflict, map[string]any{"error": "already_closed", "item_id": item.ID,
			"hint": "The human already answered it, or it was already closed."})
	}
	return resolution, true, nil
}
