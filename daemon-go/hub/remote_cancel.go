package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/relay"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// Pulling back an ask held on another machine (#1145). An ask this machine
// sent to name@machine, or delegated there, is held by the other machine:
// only it closes the ask there. Its asker can withdraw it, and an operator or
// an orchestrator can cancel or reassign it, by asking that machine to close
// it (POST /remote/cancel). Only the target's own answer changes anything
// here, as for every cross-machine read (readOutbound): what the relay
// refuses leaves the ask held where it is.

// RemoteCancelCapability is the machine descriptor's flag for a daemon that
// takes POST /remote/cancel. The source asks for it before it sends one, so
// a daemon from before it is refused here and never sent a guess.
const RemoteCancelCapability = "remote_cancel"

// The close reasons of a pull-back, as the target records them and the
// source settles them. Each is this machine's own action, not a result the
// target's holder produced.
const (
	pullWithdrawn  = "withdrawn"
	pullCancelled  = "cancelled"
	pullReassigned = "reassigned"
)

func pullReason(reason string) bool {
	return reason == pullWithdrawn || reason == pullCancelled || reason == pullReassigned
}

type remoteCancelRequest struct {
	ID         string                `json:"id"`
	From       state.RemotePrincipal `json:"from"`
	StoreEpoch string                `json:"store_epoch"`
	Reason     string                `json:"reason"`
	By         string                `json:"by"`
	Note       string                `json:"note,omitempty"`
}

// remoteCancel is the source closing an ask it sent here. Only the source,
// for its own principal, at this store's epoch: anything else is answered as
// remoteRead answers it. An ask already settled answers with its result, so
// an answer that got here first wins and a repeated cancel closes nothing.
func (h *Hub) remoteCancel(w http.ResponseWriter, r *http.Request) {
	var req remoteCancelRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx, fromMachine := r.Context(), relay.RemoteMachine(r.Context())
	if !pullReason(req.Reason) {
		writeJSONError(w, http.StatusUnprocessableEntity, "reason is withdrawn, cancelled or reassigned")
		return
	}
	if err := service.CheckMessage(req.Note); err != nil {
		writeRouteError(w, err)
		return
	}
	created, ok := remoteIDTime(idPrefix(remoteIDKind(req.ID)), req.ID)
	if !ok || remoteIDKind(req.ID) != "ask" {
		writeJSONError(w, http.StatusBadRequest, "malformed id")
		return
	}
	if req.StoreEpoch != h.remote.epoch {
		writeJSONError(w, http.StatusGone, map[string]any{"error": "expired", "store_epoch": h.remote.epoch})
		return
	}
	read := func() (state.RemoteInbound, error) {
		return h.store.ReadInbound(ctx, req.ID, fromMachine, req.From.PeerID, created, time.Now().Add(-remoteCreateHorizon).Unix())
	}
	record, err := read()
	if err == nil && record.State != state.RemoteSettled {
		if err := h.closeForSource(ctx, req); err != nil {
			writeRouteError(w, err)
			return
		}
		record, err = read()
	}
	switch {
	case errors.Is(err, state.ErrRemoteNotFound):
		writeJSONError(w, http.StatusForbidden, "not this origin's request")
	case errors.Is(err, state.ErrRemoteExpired):
		writeJSONError(w, http.StatusGone, map[string]any{"error": "expired", "store_epoch": h.remote.epoch})
	case err != nil:
		writeJSONError(w, http.StatusInternalServerError, err.Error())
	default:
		writeJSON(w, http.StatusOK, h.remote.receipt(record, ""))
	}
}

// closeForSource closes the open ask req names, under its claim, as a local
// cancel does: its holder is told to stop. The close guard settles the
// record and pushes the result back. An ask closed meanwhile is left as it
// closed: the caller answers with that result.
func (h *Hub) closeForSource(ctx context.Context, req remoteCancelRequest) error {
	claimed, err := h.ask.asks.Claim(req.ID)
	switch {
	case errors.Is(err, service.ErrAlreadyAnswered):
		return nil
	case errors.Is(err, service.ErrAskNotFound):
		return routeErr(http.StatusConflict, fmt.Sprintf("Ask %s is not open here yet; try again.", req.ID))
	case err != nil:
		return resolveClaimErr(req.ID, err)
	}
	defer h.ask.asks.Release(req.ID)
	if proto.IsRemotePeerID(claimed.ToPeerID) {
		// Handed on to a third machine: that one holds it now.
		return heldElsewhereErr(claimed)
	}
	var reply *string
	if req.Note != "" {
		reply = &req.Note
	}
	holder, holderName := claimed.ToPeerID, claimed.ToPeerName
	if _, closed := h.ask.asks.Resolve(ctx, req.ID, req.Reason, reply, nil); !closed {
		return h.heldOpen(req.ID)
	}
	h.recordAskClosed(ctx, claimed, req.Reason, req.Note, true, false)
	h.dropQueuedCopies(ctx, req.ID, holder, req.Reason)
	if human, _ := h.humanPeer(); human != "" {
		if _, err := h.inbox.WithdrawAsk(ctx, req.ID, req.By, req.By, req.Note); err != nil || holder == human {
			return nil
		}
	}
	what := map[string]string{pullWithdrawn: "withdrawn by its asker", pullCancelled: "cancelled by " + req.By, pullReassigned: "moved to another agent by " + req.By}[req.Reason]
	h.actionNotice(ctx, operator, holder, fmt.Sprintf("[ask #%s from @%s %s: %s] Stop work on it; a reply will be refused.", req.ID, claimed.FromPeerName, what, req.Note))
	h.ask.reg.AddEvent(ctx, "ask_cancelled", map[string]any{
		"correlation_id": req.ID, "actor": req.By, "holder": string(holderName), "holder_peer_id": string(holder),
		"asker": string(claimed.FromPeerName), "asker_peer_id": string(claimed.FromPeerID), "reason": req.Note, "close_reason": req.Reason,
	})
	return nil
}

// heldRow is the cross-machine ask that holds ask on another machine: the
// one it was sent as, or the one a delegation carries it in.
func (h *Hub) heldRow(ctx context.Context, ask *service.Ask) (state.RemoteOutbound, error) {
	id := ask.RemoteRow()
	if id == "" {
		id = ask.CorrelationID
	}
	row, err := h.store.GetOutbound(ctx, id)
	if err != nil {
		return state.RemoteOutbound{}, routeErr(http.StatusConflict, heldElsewhereBody(ask, "its cross-machine record is not here ("+err.Error()+")"))
	}
	return row, nil
}

// remoteCanCancel reports whether machine takes POST /remote/cancel, from
// the descriptor it gave the relay.
func (h *Hub) remoteCanCancel(ctx context.Context, machine string) error {
	ok, err := h.remoteHas(ctx, machine, RemoteCancelCapability)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s runs a version that cannot withdraw it", machine)
	}
	return nil
}

// remoteHas reports whether machine's descriptor, as the relay lists it,
// carries capability; an error when the relay cannot say or the machine is
// not online.
func (h *Hub) remoteHas(ctx context.Context, machine, capability string) (bool, error) {
	link, ok := h.remote.link.(machinesRelay)
	if !ok {
		return false, errors.New("this relay link cannot describe machines")
	}
	ctx, cancel := context.WithTimeout(ctx, remoteListBudget)
	defer cancel()
	rows, _, _, err := link.MachineDescriptors(ctx)
	if err != nil {
		return false, fmt.Errorf("the relay did not describe %s (%v)", machine, err)
	}
	for _, row := range rows {
		if id, _ := row["id"].(string); id != machine {
			continue
		}
		flags, _ := row["capabilities"].(map[string]any)
		on, _ := flags[capability].(bool)
		return on, nil
	}
	return false, fmt.Errorf("%s is not online", machine)
}

// pullBack asks the machine holding the claimed ask to close it with reason
// (one of the pull reasons). It returns the row once the target confirms
// that close: the caller then closes or moves the ask here, under the same
// claim, and settles the row (settlePulled). Any other outcome leaves the
// ask here as it was, with a refusal that says why; a result the target had
// already reached goes to the asker on the ordinary path.
func (h *Hub) pullBack(ctx context.Context, claimed *service.Ask, reason, by, note string) (state.RemoteOutbound, error) {
	cid := claimed.CorrelationID
	row, err := h.heldRow(ctx, claimed)
	if err != nil {
		return row, err
	}
	if row.State == state.RemoteSettled {
		return row, routeErr(http.StatusConflict, map[string]any{"error": "already_settled", "correlation_id": cid, "close_reason": row.CloseReason,
			"detail": fmt.Sprintf("Ask %s already closed on %s (%s); its result is on its way to the asker.", cid, row.Machine, row.CloseReason)})
	}
	if err := h.remoteCanCancel(ctx, row.Machine); err != nil {
		return row, routeErr(http.StatusConflict, heldElsewhereBody(claimed, err.Error()))
	}
	callCtx, cancel := context.WithTimeout(ctx, remoteSendTimeout)
	defer cancel()
	var receipt remoteReceipt
	status, err := h.remote.machineCall(callCtx, row.Machine, "/remote/cancel",
		remoteCancelRequest{ID: row.ID, From: row.From, StoreEpoch: row.StoreEpoch, Reason: reason, By: by, Note: note}, &receipt)
	switch {
	case err == nil && receipt.State == state.RemoteSettled && receipt.CloseReason == reason && receipt.StoreEpoch == row.StoreEpoch:
		return row, nil
	case err == nil && receipt.State == state.RemoteSettled:
		// The target reached its own result first (or lost the ask): that
		// result goes to the asker as any result does.
		h.applyReceipt(ctx, row, receipt, true)
		return row, routeErr(http.StatusConflict, map[string]any{"error": "already_answered", "correlation_id": cid, "close_reason": receipt.CloseReason,
			"detail": fmt.Sprintf("Ask %s closed on %s (%s) before it could be pulled back; that result goes to its asker.", cid, row.Machine, receipt.CloseReason)})
	case err == nil:
		return row, routeErr(http.StatusBadGateway, notPulled(cid, row.Machine, fmt.Sprintf("it answered %s, not closed", receipt.State)))
	case status == http.StatusGone:
		h.settleOutbound(ctx, row, "result_lost", nil)
		return row, routeErr(http.StatusGone, map[string]any{"error": "result_lost", "correlation_id": cid,
			"detail": fmt.Sprintf("Ask %s is no longer held on %s (its record there is gone); it closes as lost.", cid, row.Machine)})
	case status == http.StatusGatewayTimeout || (status == 0 && !errors.Is(err, relay.ErrRelayDown)):
		// It may have been closed there after all: the next read-back or the
		// settlement push says which.
		return row, routeErr(http.StatusGatewayTimeout, map[string]any{"error": "pull_back_uncertain", "correlation_id": cid,
			"detail": fmt.Sprintf("Ask %s may have been closed on %s (%v); check it again before acting on it.", cid, row.Machine, err)})
	default:
		code := http.StatusBadGateway
		if status == 0 {
			code = http.StatusServiceUnavailable
		}
		return row, routeErr(code, notPulled(cid, row.Machine, err.Error()))
	}
}

func notPulled(cid, machine, why string) map[string]any {
	return map[string]any{"error": "not_pulled_back", "correlation_id": cid, "machine": machine,
		"detail": fmt.Sprintf("Ask %s was not pulled back: %s did not take it (%s). It stays held there and closes when answered there.", cid, machine, why)}
}

// settlePulled settles a pulled-back ask's row once the ask here is closed
// or moved. Nothing is owed on it: the action told the asker itself. The
// target's settlement push may have settled it already; either way it is
// delivered now.
func (h *Hub) settlePulled(ctx context.Context, row state.RemoteOutbound, reason, note string) {
	var reply *string
	if note != "" {
		reply = &note
	}
	_, _ = h.store.SettleOutbound(ctx, row.ID, reason, reply, nil)
	_ = h.store.MarkOutboundDelivered(ctx, row.ID)
}

// pulledHere settles a row the target closed for this machine's own
// pull-back, under the ask's claim. The action that sent it closes or moves
// the ask and tells the asker itself; this runs after it, or alone when that
// action never finished (a restart between the target's close and this
// machine's): then a withdrawal closes the ask quietly, since its asker made
// it, and a cancel or a move tells the asker it closed there.
func (h *Hub) pulledHere(ctx context.Context, row state.RemoteOutbound) {
	cid := row.ID
	if row.ReplyDelivery == replyDelegate {
		if ask := h.ask.asks.ByRemoteRow(row.ID); ask != nil {
			cid = ask.CorrelationID
		}
	}
	h.ask.asks.RunClaimed(cid, func(ask *service.Ask) {
		heldThere := proto.IsRemotePeerID(ask.ToPeerID) && (ask.RemoteRow() == row.ID || ask.CorrelationID == row.ID && ask.RemoteRow() == "")
		if heldThere {
			files, missing := h.replyFiles(row.ReplyAttachments)
			if row.CloseReason == pullWithdrawn {
				if _, closed := h.ask.asks.Resolve(ctx, cid, pullCancelled, row.Reply, files); closed {
					h.recordAskClosed(ctx, ask, pullCancelled, derefOr(row.Reply, ""), true, false)
				}
			} else {
				body := derefOr(row.Reply, "") + missingFilesNote(missing)
				framed := fmt.Sprintf("[closed #%s @%s: %s] %s", cid, ask.ToPeerName, row.CloseReason, body)
				if err := h.deliverResolution(ctx, ask, row.ToName, framed, threadText(row.CloseReason, body), row.CloseReason, body, files); err != nil {
					return // stays owed: the next check retries
				}
			}
		}
		_ = h.store.MarkOutboundDelivered(ctx, row.ID)
	})
	if ask, ok := h.ask.asks.Get(cid); !ok || ask.Closed {
		// Closed already, or gone: nothing is owed.
		_ = h.store.MarkOutboundDelivered(ctx, row.ID)
	}
}
