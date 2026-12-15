package hub

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/relay"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// Delegating an ask to an agent on another machine (#812). The holder's
// daemon opens an ordinary cross-machine ask, as the holder, that carries
// the ask there, and links it to the ask's hop (Delegation.RemoteRow). The
// ask keeps its correlation id and its asker; while it is held there, only
// that cross-machine ask's settlement closes it, through the ordinary close
// path, so the asker gets the answer and a remote asker's machine is settled
// in turn. The other machine sees a normal cross-machine ask: the protocol
// does not change.

// replyDelegate marks a cross-machine ask that carries a delegated ask: its
// result closes that ask, and is never pushed to the delegator that sent it.
const replyDelegate = "delegate"

// heldElsewhereErr refuses acting here on an ask held on another machine:
// only answering it there, or pulling it back from here (its asker's
// withdraw, an orchestrator's cancel or reassign, #1145), closes or moves it.
func heldElsewhereErr(ask *service.Ask) error {
	return routeErr(http.StatusConflict, heldElsewhereBody(ask, ""))
}

// heldElsewhereBody is the held_elsewhere refusal; why, when set, says why
// it could not be pulled back.
func heldElsewhereBody(ask *service.Ask, why string) map[string]any {
	machine, _, _ := proto.ParseRemotePeerID(ask.ToPeerID)
	detail := fmt.Sprintf("Ask %s is held on machine %s (@%s); it closes when answered there. Its asker can withdraw it, and an orchestrator can cancel or reassign it, from here.", ask.CorrelationID, machine, ask.ToPeerName)
	if why != "" {
		detail = fmt.Sprintf("Ask %s is held on machine %s (@%s) and could not be pulled back: %s. It closes when answered there.", ask.CorrelationID, machine, ask.ToPeerName, why)
	}
	return map[string]any{"error": "held_elsewhere", "correlation_id": ask.CorrelationID, "holder": string(ask.ToPeerName), "machine": machine, "detail": detail}
}

// textOnlyAcross reports whether an ask can be carried to another machine:
// only text crosses (no attachments or structured questions).
func textOnlyAcross(ask *service.Ask) bool {
	return len(ask.Attachments) == 0 && ask.Question == nil
}

// delegateRemote hands the claimed ask to name@machine. by is the holder
// (or "" for an unidentified admin caller); asHuman is the human's own
// front door.
func (h *Hub) delegateRemote(ctx context.Context, ask *service.Ask, by proto.PeerID, name, machine string, req DelegateRequest) (DelegateResponse, error) {
	cid := ask.CorrelationID
	if !textOnlyAcross(ask) {
		return DelegateResponse{}, routeErr(http.StatusUnprocessableEntity, "only a text ask can be delegated to another machine (no attachments or questions)")
	}
	// The cross-machine ask goes as the holder, under the target's circle
	// rules: the holder must be able to ask there itself.
	_, from, err := h.remoteCaller(string(ask.ToPeerID), false, req.asHuman)
	if err != nil {
		return DelegateResponse{}, err
	}
	target, epoch, err := h.resolveRemote(ctx, from, name, machine)
	if err != nil {
		return DelegateResponse{}, err
	}
	toName := remoteName(machine, target)
	if !from.IsHuman() && target.Status == string(proto.StatusOffline) {
		return DelegateResponse{}, routeErr(http.StatusServiceUnavailable, fmt.Sprintf("Peer %s has no live connection.", toName))
	}
	row := state.RemoteOutbound{
		ID: newRemoteID("ask"), Machine: machine, StoreEpoch: epoch, ToPeerID: target.PeerID, ToName: toName,
		From: from, CreatedAt: time.Now().Unix(), ReplyDelivery: replyDelegate,
	}
	moved, hop, err := h.ask.asks.Delegate(ctx, cid, service.DelegateParams{
		By: by, To: proto.RemotePeerID(machine, target.PeerID), ToName: proto.DisplayName(toName),
		Note: strings.TrimSpace(req.Note), RemoteRow: row.ID,
	})
	if err != nil {
		return DelegateResponse{}, delegateErr(cid, ask, err)
	}
	row.Text = delegatedText(hop, moved)
	if err := h.store.InsertOutbound(ctx, row); err != nil {
		h.ask.asks.UndoDelegation(ctx, cid, hop)
		return DelegateResponse{}, routeErr(http.StatusInternalServerError, err.Error())
	}
	h.traceAsk(ctx, cid, "delegated", "", moved, map[string]any{
		"from_peer_id": string(hop.FromPeerID), "from": string(hop.FromName),
		"to_peer_id": string(hop.ToPeerID), "to": string(hop.ToName), "machine": machine, "remote_id": row.ID,
		"note": clipTraceText(hop.Note), "hops": len(moved.Delegations),
	})

	resp := DelegateResponse{CorrelationID: cid, DelegatedTo: toName, Transport: "remote", Delegations: delegationViews(moved.Delegations)}
	sendCtx, cancel := context.WithTimeout(ctx, remoteSendTimeout)
	defer cancel()
	var receipt remoteReceipt
	status, err := h.remote.machineCall(sendCtx, machine, "/remote/ask", remoteCreateRequest{ID: row.ID, From: from, ToPeer: target.PeerID, Text: row.Text, ExpectedEpoch: epoch, InReplyTo: moved.InReplyTo, ReadsUncertain: true}, &receipt)
	switch {
	case err == nil:
		// A settled receipt closes the ask once this Claim is released
		// (settleDelegated runs under the next one).
		h.applyReceipt(ctx, row, receipt, true)
		if receipt.DeliveryUncertain {
			// Delegated there, but its agent may not have seen it, and it is
			// not sent again (#1369).
			resp.Warning = fmt.Sprintf("delivery to %s is uncertain (its connection ended before it confirmed); do not delegate again", toName)
		}
	case errors.Is(err, relay.ErrRelayDown) || (status >= 400 && status < 500):
		// Definite: nothing was created there. The ask goes back to its
		// holder, and the row is settled with nothing owed to anyone.
		h.ask.asks.UndoDelegation(ctx, cid, hop)
		_, _ = h.store.SettleOutbound(ctx, row.ID, "refused", nil, nil)
		_ = h.store.MarkOutboundDelivered(ctx, row.ID)
		h.traceAsk(ctx, cid, "delegate_failed", "fail", ask, map[string]any{"to_peer_id": string(hop.ToPeerID), "error": err.Error()})
		if status == 0 {
			status = http.StatusServiceUnavailable
		}
		return DelegateResponse{}, routeErr(status, fmt.Sprintf("Delegation to %s failed (%s); ask %s is still yours.", toName, err, cid))
	default:
		// It may have landed: the ask stays delegated, and the next check
		// settles it (or result_lost returns it to the asker as lost).
		_, _ = h.store.MarkOutboundUncertain(ctx, row.ID)
		resp.Warning = fmt.Sprintf("delivery to %s is uncertain (%v); do not delegate again, the next check settles it", toName, err)
	}
	h.ask.reg.AddEvent(ctx, "ask_delegated", map[string]any{
		"correlation_id": cid,
		"from":           string(hop.FromName), "from_peer_id": string(hop.FromPeerID),
		"to": string(hop.ToName), "to_peer_id": string(hop.ToPeerID),
		"asker": string(moved.FromPeerName), "asker_peer_id": string(moved.FromPeerID),
		"note": hop.Note, "hops": len(moved.Delegations),
	})
	return resp, nil
}

// settleDelegated closes the ask a settled cross-machine ask carried, as
// its holder there answered it, under the ask's Claim (now, or once the
// claim holding it is released): the ordinary close path delivers the
// answer to the asker. The row is delivered once nothing more is owed.
func (h *Hub) settleDelegated(ctx context.Context, row state.RemoteOutbound) {
	ctx = context.WithoutCancel(ctx)
	ask := h.ask.asks.ByRemoteRow(row.ID)
	if ask == nil {
		// Closed, or moved on: this row no longer carries an open ask.
		_ = h.store.MarkOutboundDelivered(ctx, row.ID)
		return
	}
	h.ask.asks.RunClaimed(ask.CorrelationID, func(ask *service.Ask) {
		if ask.RemoteRow() != row.ID || h.closeDelegated(ctx, row, ask) {
			_ = h.store.MarkOutboundDelivered(ctx, row.ID)
		}
	})
}

// closeDelegated closes the claimed ask with row's result; false leaves the
// row owed, for the next check.
func (h *Hub) closeDelegated(ctx context.Context, row state.RemoteOutbound, ask *service.Ask) bool {
	cid := ask.CorrelationID
	files, missing := h.replyFiles(row.ReplyAttachments)
	body := derefOr(row.Reply, "") + missingFilesNote(missing)
	sender := row.ToName
	var err error
	switch row.CloseReason {
	case "ack", "ack_with_msg":
		if body == "" && len(files) == 0 {
			if _, closed := h.ask.asks.Close(ctx, cid, "ack"); closed {
				h.recordAskClosed(ctx, ask, "ack", "", false, false)
			}
			return true
		}
		err = h.deliverResolution(ctx, ask, sender, ask.ReplyFrame("ack")+" "+body, body, "ack_with_msg", body, files)
	case "declined":
		err = h.deliverResolution(ctx, ask, sender, ask.ReplyFrame("declined")+" "+body, "Declined: "+body, "declined", body, files)
	default:
		// Expired, lost or refused there: the asker learns it closed, and
		// why, as from the machine that held it.
		framed := fmt.Sprintf("[closed #%s @%s: %s] %s", cid, ask.ToPeerName, row.CloseReason, body)
		err = h.deliverResolution(ctx, ask, sender, framed, threadText(row.CloseReason, body), row.CloseReason, body, nil)
	}
	if err != nil {
		log.Printf("remote %s: close delegated ask %s: %v", row.ID, cid, err)
		return false
	}
	return true
}

// reconcileDelegated checks the cross-machine asks that carry the asker's
// delegated asks: their holder's machine is checked on the asker's
// requests too, not only the delegator's.
func (h *Hub) reconcileDelegated(ctx context.Context, asker proto.PeerID) {
	seen := map[string]bool{}
	for _, ask := range h.ask.asks.OpenAsks() {
		row := ask.RemoteRow()
		if ask.FromPeerID != asker || row == "" {
			continue
		}
		if r, err := h.store.GetOutbound(ctx, row); err == nil && !seen[r.From.PeerID] {
			seen[r.From.PeerID] = true
			h.reconcileRows(ctx, proto.PeerID(r.From.PeerID))
		}
	}
}
