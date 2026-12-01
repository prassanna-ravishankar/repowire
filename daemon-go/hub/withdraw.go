package hub

// Sender withdraw (#732): an agent closes what it sent once it no longer needs
// an answer. Its own open ask is cancelled on the asker's authority (the
// shared cancel path); its own notice to the human is resolved on the inbox
// item. Either way the human's item leaves needs-reply and unread on every
// surface and stays in history as withdrawn or resolved by its sender.

import (
	"context"
	"net/http"
	"strings"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// WithdrawRequest is POST /withdraw.
type WithdrawRequest struct {
	FromPeer string `json:"from_peer"`
	ID       string `json:"id"`
	Reason   string `json:"reason,omitempty"`
}

// defaultWithdrawReason is the cancel reason when the sender gives none.
const defaultWithdrawReason = "no longer needed"

// humanPeer is the human's peer id and name, or "" without an inbox.
func (h *Hub) humanPeer() (proto.PeerID, proto.DisplayName) {
	if h.inbox == nil {
		return "", ""
	}
	return h.inbox.Human()
}

func (h *Hub) registerWithdrawRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /withdraw", h.requireAuth(h.handleWithdraw))
}

func (h *Hub) handleWithdraw(w http.ResponseWriter, r *http.Request) {
	var req WithdrawRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	caller, ok := h.reg.GetPeer(proto.PeerID(req.FromPeer))
	if !ok {
		if byName, err := h.reg.GetPeerByName(req.FromPeer, nil); err == nil && byName != nil {
			caller, ok = byName, true
		}
	}
	if !ok || caller == nil {
		writeJSONError(w, http.StatusUnprocessableEntity, "from_peer must name the sender: "+req.FromPeer)
		return
	}
	result, err := h.withdraw(r.Context(), caller, req.ID, req.Reason)
	if err != nil {
		writeRouteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// withdraw closes id for its sender, caller: an ask's correlation id, or a
// notice to the human by its delivery id or inbox item id. Only the sender may
// withdraw (403 otherwise); an id that names nothing the caller sent is a 404.
func (h *Hub) withdraw(ctx context.Context, caller *proto.Peer, id, reason string) (map[string]any, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, routeErr(http.StatusUnprocessableEntity, "id is required: an ask's correlation_id, or a notice's delivery_id or inbox item id")
	}
	reason, err := actionText("reason", reason, false)
	if err != nil {
		return nil, err
	}
	if h.ask != nil {
		if ask, ok := h.ask.asks.Get(id); ok {
			if ask.FromPeerID != caller.PeerID {
				return nil, routeErr(http.StatusForbidden, "only its sender can withdraw ask "+id)
			}
			cancelReason := reason
			if cancelReason == "" {
				cancelReason = defaultWithdrawReason
			}
			result, err := h.cancelAsk(ctx, wireActor{peer: caller}, id, cancelReason)
			if err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "withdrawn": "ask", "correlation_id": id, "notified": result.Notified}, nil
		}
	}
	if h.inbox == nil {
		return nil, routeErr(http.StatusNotFound, "nothing you sent is named "+id)
	}
	item, err := h.inbox.Get(ctx, id)
	if err == nil && item == nil {
		item, err = h.inbox.ItemByDelivery(ctx, id)
	}
	if err != nil {
		return nil, err
	}
	if item == nil || item.Direction != "in" {
		return nil, routeErr(http.StatusNotFound, "nothing you sent is named "+id)
	}
	if item.FromPeerID != string(caller.PeerID) {
		return nil, routeErr(http.StatusForbidden, "only its sender can withdraw "+id)
	}
	if item.Kind == service.InboxAsk && item.CorrelationID != "" && item.CorrelationID != id {
		return h.withdraw(ctx, caller, item.CorrelationID, reason)
	}
	changed, err := h.inbox.Resolve(ctx, item, service.ResolutionResolved, string(caller.PeerID), "@"+string(caller.DisplayName), reason)
	if err != nil {
		return nil, err
	}
	if !changed {
		return nil, routeErr(http.StatusConflict, map[string]any{"error": "already_closed", "item_id": item.ID,
			"hint": "The human already answered it, or it was already withdrawn."})
	}
	return map[string]any{"ok": true, "withdrawn": "notice", "item_id": item.ID, "resolution": service.ResolutionResolved}, nil
}
