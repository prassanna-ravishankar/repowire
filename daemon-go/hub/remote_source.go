package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/relay"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// The asking side of cross-machine circles (rfcs/cross-machine-circles.md).
// remote_outbound is authoritative; the tracker entry is a projection so
// /asks/pending, reminders and wait_on_ack keep working by correlation id.

const (
	remoteCheckEvery   = 30 * time.Second
	remoteCheckBatch   = 8
	remoteCheckBudget  = 2 * time.Second
	remoteDeliverBatch = 8
	remoteFanout       = 16
	remoteListBudget   = 2 * time.Second
	remoteSendTimeout  = 30 * time.Second
)

// errNotRemote means an address names no other machine: route it locally.
var errNotRemote = errors.New("not a remote address")

// remoteAddress splits name@machine when machine is another online machine of
// this owner. A local peer with the same literal name makes it ambiguous.
// Callers pass an address localAddress has read.
func (h *Hub) remoteAddress(ctx context.Context, address string) (name, machine string, err error) {
	at := strings.LastIndex(address, "@")
	if h.remote == nil || at <= 0 || at == len(address)-1 {
		return "", "", errNotRemote
	}
	name, machine = address[:at], address[at+1:]
	if machine == h.remote.self {
		return "", "", errNotRemote
	}
	listCtx, cancel := context.WithTimeout(ctx, remoteListBudget)
	defer cancel()
	machines, err := h.remote.link.Machines(listCtx)
	if err != nil || !contains(machines, machine) {
		return "", "", errNotRemote
	}
	if local, _ := h.reg.GetPeerByName(address, nil); local != nil {
		return "", "", routeErr(http.StatusConflict, fmt.Sprintf("%q names both a local peer and %s on %s", address, name, machine))
	}
	return name, machine, nil
}

// remoteCaller is the vouched principal for a local caller: its registry
// entry, never tool arguments. The human is the owner's human, held to no
// circle on the target (rfcs/machines.md). toHuman is a message to the
// owner's human on another machine (its home): any agent may send one,
// whatever its circle, as it may reach the human here.
func (h *Hub) remoteCaller(caller string, toHuman, asHuman bool) (*proto.Peer, state.RemotePrincipal, error) {
	from, _ := h.reg.GetPeerByName(caller, nil)
	if from == nil {
		return nil, state.RemotePrincipal{}, routeErr(http.StatusForbidden, "cross-machine messages need a registered caller")
	}
	if human, humanName := h.humanPeer(); human != "" && from.PeerID == human {
		// The human principal opens every circle on the owner's other
		// machines, so it is issued only on the human's own front doors
		// (POST /conversation, an inbox reply), never for a from_peer in a
		// request body.
		if !asHuman {
			return nil, state.RemotePrincipal{}, routeErr(http.StatusForbidden, "the human sends to another machine through POST /conversation")
		}
		return from, state.RemotePrincipal{PeerID: string(human), DisplayName: string(humanName), Circle: state.RemoteHumanCircle}, nil
	}
	if from.Circle == state.RemoteHumanCircle {
		return nil, state.RemotePrincipal{}, routeErr(http.StatusForbidden, fmt.Sprintf("circle %q is reserved", from.Circle))
	}
	if toHuman {
		// Any of the owner's peers may reach the human (an orchestrator or
		// service included), as it may here.
		return from, state.RemotePrincipal{PeerID: string(from.PeerID), DisplayName: string(from.DisplayName), Circle: from.Circle}, nil
	}
	if !proto.SharedCircle(from.Circle) || from.Role.BypassesCircles() {
		return nil, state.RemotePrincipal{}, routeErr(http.StatusForbidden, fmt.Sprintf("circle %q is local to this machine; name the circle to share it", from.Circle))
	}
	return from, state.RemotePrincipal{PeerID: string(from.PeerID), DisplayName: string(from.DisplayName), Circle: from.Circle}, nil
}

// machineCall sends one /remote request and decodes a 2xx body into out.
func (m *remoteMesh) machineCall(ctx context.Context, machine, path string, body, out any) (int, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	return m.machineRaw(ctx, machine, path, encoded, out)
}

// machineRaw is machineCall with the body already encoded, such as an
// attachment upload's header line and bytes.
func (m *remoteMesh) machineRaw(ctx context.Context, machine, path string, encoded []byte, out any) (int, error) {
	status, raw, err := m.link.MachineRequest(ctx, machine, http.MethodPost, path, encoded)
	if err != nil {
		return 0, err
	}
	if status >= 200 && status < 300 && out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return status, fmt.Errorf("decode %s: %w", path, err)
		}
	}
	if status >= 300 {
		return status, fmt.Errorf("%s on %s: HTTP %d: %s", path, machine, status, strings.TrimSpace(string(raw)))
	}
	return status, nil
}

type remotePeersResponse struct {
	Peers      []remotePeer `json:"peers"`
	StoreEpoch string       `json:"store_epoch"`
}

// resolveRemote asks the target machine itself for one peer, recording its
// store epoch before anything is sent.
func (h *Hub) resolveRemote(ctx context.Context, from state.RemotePrincipal, name, machine string) (remotePeer, string, error) {
	var out remotePeersResponse
	status, err := h.remote.machineCall(ctx, machine, "/remote/peers", remotePeersRequest{From: from, Name: name}, &out)
	if err != nil {
		if status >= 400 && status < 500 {
			return remotePeer{}, "", routeErr(status, err.Error())
		}
		return remotePeer{}, "", routeErr(http.StatusBadGateway, err.Error())
	}
	switch len(out.Peers) {
	case 0:
		// The local miss sentence with the machine added, for every caller.
		return remotePeer{}, "", routeErr(http.StatusNotFound, fmt.Sprintf("Unknown peer: %s on %s", name, machine))
	case 1:
		return out.Peers[0], out.StoreEpoch, nil
	}
	return remotePeer{}, "", routeErr(http.StatusConflict, fmt.Sprintf("%s is ambiguous on %s; use its peer_id", name, machine))
}

// remoteName is how a peer on another machine is shown here.
func remoteName(machine string, target remotePeer) string {
	return target.DisplayName + "@" + machine
}

// openRemoteAsk sends an ask to a peer on another machine. The envelope is
// committed before the send, and an unknown outcome is never resent.
func (h *Hub) openRemoteAsk(ctx context.Context, req AskRequest, name, machine string) (AskResponse, error) {
	if req.ReplyTo != nil || req.Question != nil {
		return AskResponse{}, routeErr(http.StatusUnprocessableEntity, "cross-machine asks carry text and attachments only (no reply_to or questions)")
	}
	_, from, err := h.remoteCaller(req.FromPeer, name == remoteHumanName, false)
	if err != nil {
		return AskResponse{}, err
	}
	target, epoch, err := h.resolveRemote(ctx, from, name, machine)
	if err != nil {
		return AskResponse{}, err
	}
	toName := remoteName(machine, target)
	// An agent's ask to an agent with no live connection fails as a local
	// one does; the human's waits for it (the other machine defers it).
	if !from.IsHuman() && target.Status == string(proto.StatusOffline) {
		return AskResponse{}, routeErr(http.StatusServiceUnavailable, fmt.Sprintf("Peer %s has no live connection.", toName))
	}
	// Uploaded before the row is committed: a file that does not arrive
	// leaves nothing to settle (#1134).
	refs, err := h.shipAttachments(ctx, from, machine, target, req.Attachments)
	if err != nil {
		return AskResponse{}, err
	}
	row := state.RemoteOutbound{
		ID: newRemoteID("ask"), Machine: machine, StoreEpoch: epoch, ToPeerID: target.PeerID, ToName: toName,
		From: from, Text: req.Text, CreatedAt: time.Now().Unix(), ReplyDelivery: req.ReplyDelivery,
	}
	if err := h.store.InsertOutbound(ctx, row); err != nil {
		return AskResponse{}, routeErr(http.StatusInternalServerError, err.Error())
	}
	h.registerOutboundAsk(ctx, row)
	if from.IsHuman() && h.inbox != nil {
		// The human's send, in their conversation like a local one: its
		// state follows the registered ask (#762 item 5).
		surface, ref := "", ""
		if req.Origin != nil {
			surface, ref = req.Origin.surface(), req.Origin.Ref
		}
		h.inbox.RecordOutbound(ctx, row.ID, &proto.Peer{PeerID: proto.RemotePeerID(machine, target.PeerID), DisplayName: proto.DisplayName(toName)}, req.Text, surface, ref, req.InReplyTo)
	}
	h.traceAsk(ctx, row.ID, "created", "", nil, map[string]any{"to_peer": toName, "from_peer": from.PeerID, "machine": machine})

	sendCtx, cancel := context.WithTimeout(ctx, remoteSendTimeout)
	defer cancel()
	var receipt remoteReceipt
	status, err := h.remote.machineCall(sendCtx, machine, "/remote/ask", remoteCreateRequest{ID: row.ID, From: from, ToPeer: target.PeerID, Text: req.Text, ExpectedEpoch: epoch, InReplyTo: req.InReplyTo, Attachments: refs, ReadsUncertain: true}, &receipt)
	switch {
	case err == nil:
		h.applyReceipt(ctx, row, receipt, true)
		if receipt.DeliveryUncertain {
			// Open there, but its agent may not have seen it, and it is not
			// sent again (#1369): the sender waits, it does not resend.
			detail := fmt.Sprintf("delivery to %s is uncertain (its connection ended before it confirmed); do not resend; wait on the thread", toName)
			return AskResponse{CorrelationID: row.ID, Error: &detail}, nil
		}
		return AskResponse{CorrelationID: row.ID}, nil
	case errors.Is(err, relay.ErrRelayDown) || (status >= 400 && status < 500 && status != http.StatusTooManyRequests):
		// Definite: nothing was created on the target.
		h.settleOutbound(ctx, row, "refused", nil)
		_, _ = h.ask.asks.Close(ctx, row.ID, "send_failed")
		_ = h.store.MarkOutboundDelivered(ctx, row.ID)
		if status == 0 {
			status = http.StatusServiceUnavailable
		}
		return AskResponse{}, routeErr(status, err.Error())
	case status == http.StatusTooManyRequests:
		// The target refused at admission: also definite, but worth a retry.
		h.settleOutbound(ctx, row, "refused", nil)
		_, _ = h.ask.asks.Close(ctx, row.ID, "send_failed")
		_ = h.store.MarkOutboundDelivered(ctx, row.ID)
		return AskResponse{}, routeErr(status, err.Error())
	default:
		_, _ = h.store.MarkOutboundUncertain(ctx, row.ID)
		detail := fmt.Sprintf("delivery to %s is uncertain (%v); do not resend; wait on the thread, or the next check settles it", toName, err)
		return AskResponse{CorrelationID: row.ID, Error: &detail}, nil
	}
}

// registerOutboundAsk (re)builds the tracker projection of an outbound row.
func (h *Hub) registerOutboundAsk(ctx context.Context, row state.RemoteOutbound) {
	if _, err := h.ask.asks.Register(ctx, service.RegisterAskParams{
		CorrelationID: row.ID,
		FromPeerID:    proto.PeerID(row.From.PeerID),
		FromPeerName:  proto.DisplayName(row.From.DisplayName),
		ToPeerID:      proto.RemotePeerID(row.Machine, row.ToPeerID),
		ToPeerName:    proto.DisplayName(row.ToName),
		Text:          row.Text,
		ReplyDelivery: row.ReplyDelivery,
		CreatedAt:     time.Unix(row.CreatedAt, 0),
	}); err != nil {
		log.Printf("remote %s: register projection: %v", row.ID, err)
	}
}

// applyReceipt takes a create response or a read: a settled receipt goes
// through the one terminal transition, anything else leaves the row as is.
// push is false when the caller is the asker taking the reply itself.
func (h *Hub) applyReceipt(ctx context.Context, row state.RemoteOutbound, receipt remoteReceipt, push bool) {
	if receipt.StoreEpoch != "" && receipt.StoreEpoch != row.StoreEpoch {
		h.settleOutboundPush(ctx, row, "result_lost", nil, nil, push)
		return
	}
	if receipt.State == state.RemoteSettled {
		h.settleOutboundPush(ctx, row, receipt.CloseReason, receipt.Reply, refIDs(receipt.ReplyAttachments), push)
		return
	}
	// Open there: its warning state is the target's, on this machine's
	// projection and on an ask delegated to the row while it still is.
	h.ask.asks.MirrorUndelivered(row.ID, receipt.Undelivered)
	for _, ask := range h.ask.asks.OpenAsks() {
		if ask.RemoteRow() == row.ID {
			h.ask.asks.MirrorUndelivered(ask.CorrelationID, receipt.Undelivered)
		}
	}
}

// settleOutbound writes the first result and, when this call wins, tries to
// deliver the reply to the asker.
func (h *Hub) settleOutbound(ctx context.Context, row state.RemoteOutbound, reason string, reply *string) {
	h.settleOutboundPush(ctx, row, reason, reply, nil, true)
}

// settleOutboundPush is settleOutbound with the reply's files (this
// machine's attachment ids, #1205); push is false when the asker takes the
// reply itself.
func (h *Hub) settleOutboundPush(ctx context.Context, row state.RemoteOutbound, reason string, reply *string, files []string, push bool) {
	won, err := h.store.SettleOutbound(ctx, row.ID, reason, reply, files)
	if err != nil {
		log.Printf("remote %s: settle: %v", row.ID, err)
		return
	}
	if won && push {
		// Read the row back: a waiter may have switched it to pull since the
		// caller's snapshot was taken.
		if fresh, err := h.store.GetOutbound(ctx, row.ID); err == nil {
			h.deliverOutbound(ctx, fresh)
		}
	}
}

// threadText is a settled result's reply as the asker's message stores it:
// the body, with a decline said in words as a local decline is.
func threadText(reason, body string) string {
	if reason == "declined" {
		return "Declined: " + body
	}
	return body
}

// deliverOutbound pushes a settled result to the asker and marks it
// delivered. The push and the mark are separate writes, so a crash between
// them repeats the reply (at least once, keyed by correlation id).
func (h *Hub) deliverOutbound(ctx context.Context, row state.RemoteOutbound) {
	if pullReason(row.CloseReason) {
		h.pulledHere(ctx, row)
		return
	}
	if row.ReplyDelivery == replyDelegate {
		h.settleDelegated(ctx, row)
		return
	}
	reason := row.CloseReason
	files, missing := h.replyFiles(row.ReplyAttachments)
	body := derefOr(row.Reply, "") + missingFilesNote(missing)
	reply := row.Reply
	if missing > 0 {
		reply = &body
	}
	var framed string
	switch reason {
	case "ack", "ack_with_msg":
		framed = fmt.Sprintf("[ack #%s from @%s] %s", row.ID, row.ToName, body)
	case "declined":
		framed = fmt.Sprintf("[declined #%s from @%s] %s", row.ID, row.ToName, body)
	default:
		framed = fmt.Sprintf("[closed #%s @%s: %s] %s", row.ID, row.ToName, reason, body)
	}
	// Nothing to push: a bare ack, or a pull asker that reads the reply
	// itself (wait_on_ack answers from the row until retention). A pull
	// reply is also recorded for the asker on this, its own, machine (#690),
	// so an asker that stopped waiting reads it with read_message.
	pull := row.ReplyDelivery == "pull" || h.remote.waited(row.ID)
	if !pull {
		// row may be a snapshot from before a waiter took the reply. A
		// waiter marks the row delivered before it stops counting as
		// waiting, so once it no longer counts, a fresh read shows that.
		if fresh, err := h.store.GetOutbound(ctx, row.ID); err != nil || fresh.Delivered {
			return
		}
	}
	if pull || (reason == "ack" && row.Reply == nil) {
		if pull && (row.Reply != nil || len(files) > 0) && h.messages != nil {
			h.messages.Record(ctx, state.PeerMessage{
				Kind: state.MessageReply, PeerID: row.From.PeerID, PeerName: row.From.DisplayName,
				FromPeerID: string(proto.RemotePeerID(row.Machine, row.ToPeerID)), FromName: row.ToName, CorrelationID: row.ID,
				TraceID: row.ID, Text: threadText(reason, body), Attachments: files,
			})
		}
		_, _ = h.ask.asks.Resolve(ctx, row.ID, reason, reply, files)
		_ = h.store.MarkOutboundDelivered(ctx, row.ID)
		return
	}
	res, err := h.ask.delivery.Notify(ctx, service.NotifyParams{
		FromPeer: row.ToName, ToPeer: row.From.PeerID, Text: framed, BypassCircle: true,
		CorrelationID: row.ID, ThreadText: threadText(reason, body), Attachments: files,
	})
	if err != nil || (!res.Delivered() && !res.Queued()) {
		return // stays undelivered; the asker's next hook request retries
	}
	_, _ = h.ask.asks.Resolve(ctx, row.ID, reason, reply, files)
	_ = h.store.MarkOutboundDelivered(ctx, row.ID)
}

// remoteSettled is the target pushing a result. Only the machine the row
// names may settle it, with the epoch the row recorded.
func (h *Hub) remoteSettled(w http.ResponseWriter, r *http.Request) {
	var req remoteSettledRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	if remoteIDKind(req.ID) == "notify" {
		h.remoteNoteRead(w, r, req)
		return
	}
	row, err := h.store.GetOutbound(ctx, req.ID)
	if err != nil || row.Machine != relay.RemoteMachine(ctx) {
		writeJSONError(w, http.StatusNotFound, "no such request from this machine")
		return
	}
	if req.CloseReason == "" {
		writeJSONError(w, http.StatusUnprocessableEntity, "close_reason is required")
		return
	}
	if req.StoreEpoch != row.StoreEpoch {
		h.settleOutbound(ctx, row, "result_lost", nil)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	h.settleOutboundPush(ctx, row, req.CloseReason, req.Reply, refIDs(req.ReplyAttachments), true)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// remoteNoteRead is a note's read receipt (#1137): the agent the human's
// mail went to read it. Only the machine that mail was sent to may say so.
// An unknown note is answered 404 and changes nothing.
func (h *Hub) remoteNoteRead(w http.ResponseWriter, r *http.Request, req remoteSettledRequest) {
	ctx := r.Context()
	if req.CloseReason != remoteReadReason {
		writeJSONError(w, http.StatusUnprocessableEntity, "a note's only result is read")
		return
	}
	var item *state.InboxItem
	if h.inbox != nil {
		item, _ = h.store.OutboundItemByTrace(ctx, req.ID)
	}
	if item == nil {
		writeJSONError(w, http.StatusNotFound, "no such note from this machine")
		return
	}
	if machine, _, ok := proto.ParseRemotePeerID(proto.PeerID(item.ToPeerID)); !ok || machine != relay.RemoteMachine(ctx) {
		writeJSONError(w, http.StatusNotFound, "no such note from this machine")
		return
	}
	h.inbox.MarkSentRead(ctx, req.ID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// readOutbound reads a row back from its target, waiting up to wait. It
// applies whatever the target answers for and leaves the row alone when the
// target cannot be reached.
func (h *Hub) readOutbound(ctx context.Context, row state.RemoteOutbound, wait time.Duration, push bool) {
	if _, busy := h.remote.checking.LoadOrStore(row.ID, true); busy {
		return
	}
	defer h.remote.checking.Delete(row.ID)
	var receipt remoteReceipt
	status, err := h.remote.machineCall(ctx, row.Machine, "/remote/asks/"+row.ID, remoteReadRequest{From: row.From, Wait: wait.Seconds()}, &receipt)
	switch {
	case err == nil:
		h.applyReceipt(ctx, row, receipt, push)
	case status == http.StatusGone:
		h.settleOutboundPush(ctx, row, "result_lost", nil, nil, push)
	}
}

// reconcileRemote runs on the asker's own hook requests: it reads back a
// fair, bounded batch of the asker's unsettled rows and retries delivering
// settled replies, all inside one short budget.
func (h *Hub) reconcileRemote(ctx context.Context, asker proto.PeerID) {
	if h.remote == nil {
		return
	}
	h.reconcileRows(ctx, asker)
	h.reconcileDelegated(ctx, asker)
}

// reconcileRows checks and delivers the outbound rows sent as asker.
func (h *Hub) reconcileRows(ctx context.Context, asker proto.PeerID) {
	ctx, cancel := context.WithTimeout(ctx, remoteCheckBudget)
	defer cancel()
	now := time.Now()
	retained := now.Add(-state.RemoteWindow).Unix()
	rows, err := h.store.ClaimOutboundChecks(ctx, string(asker), now.Add(-remoteCheckEvery).Unix(), retained, now.Unix(), remoteCheckBatch)
	if err != nil {
		log.Printf("remote: claim checks: %v", err)
	}
	var wg sync.WaitGroup
	for _, row := range rows {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.readOutbound(ctx, row, 0, true)
		}()
	}
	wg.Wait()
	undelivered, _ := h.store.UndeliveredOutbound(ctx, string(asker), retained, remoteDeliverBatch)
	for _, row := range undelivered {
		h.deliverOutbound(ctx, row)
	}
}

// waitRemote is wait_on_ack for an outbound row: answer from the row when it
// is settled, otherwise long-poll the target until the caller's timeout.
func (h *Hub) waitRemote(ctx context.Context, row state.RemoteOutbound, caller string, timeout time.Duration) (AskWaitResponse, error) {
	if time.Unix(row.CreatedAt, 0).Before(time.Now().Add(-state.RemoteWindow)) {
		return AskWaitResponse{}, routeErr(http.StatusNotFound, "No ask with correlation_id: "+row.ID)
	}
	if caller != row.From.PeerID && caller != row.From.DisplayName {
		return AskWaitResponse{}, routeErr(http.StatusForbidden, map[string]any{"error": "not_the_asker", "correlation_id": row.ID, "asker": row.From.DisplayName})
	}
	// While this waits, the ask is in pull, as a local wait is, so a
	// settlement during the wait is returned here and not also pushed. When
	// the wait ends unresolved, the ask is back to its own delivery, so a
	// later settlement is pushed (#719).
	leave := h.remote.wait(row.ID)
	defer leave()
	if timeout <= 0 && row.State != state.RemoteSettled {
		// A look (no wait) still reads the target once, bounded, so it
		// shows what the target knows now: a reply, or its warning (#1516).
		callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		h.readOutbound(callCtx, row, 0, false)
		cancel()
		if next, err := h.store.GetOutbound(ctx, row.ID); err == nil {
			row = next
		}
	}
	deadline := time.Now().Add(timeout)
	// A warning that arrives during this wait ends it early, as a local
	// wait's does (#1470); one already standing does not.
	standing := h.ask.asks.UndeliveredReason(row.ID) != ""
	for row.State != state.RemoteSettled {
		remaining := time.Until(deadline)
		arrived := !standing && h.ask.asks.UndeliveredReason(row.ID) != ""
		if remaining <= 0 || ctx.Err() != nil || arrived {
			// A settlement that landed while this still counted as
			// waiting was left for it: return that, not pending.
			leave()
			if next, err := h.store.GetOutbound(context.WithoutCancel(ctx), row.ID); err == nil && next.State == state.RemoteSettled {
				row = next
				break
			}
			resp := AskWaitResponse{CorrelationID: row.ID, Status: "pending"}
			if reason := h.ask.asks.UndeliveredReason(row.ID); reason != "" {
				resp.Undelivered, resp.Message = reason, strPtr(undeliveredWarning(reason))
			}
			return resp, nil
		}
		callCtx, cancel := context.WithTimeout(ctx, min(remaining, remoteWaitCap)+5*time.Second)
		h.readOutbound(callCtx, row, min(remaining, remoteWaitCap), false)
		cancel()
		next, err := h.store.GetOutbound(ctx, row.ID)
		if err != nil {
			return AskWaitResponse{}, routeErr(http.StatusNotFound, "No ask with correlation_id: "+row.ID)
		}
		if next.State != state.RemoteSettled && time.Until(deadline) > 0 {
			// Unreachable target or still pending: do not spin on an offline machine.
			select {
			case <-ctx.Done():
			case <-time.After(min(time.Second, time.Until(deadline))):
			}
		}
		row = next
	}
	// This wait returns the reply, so no push is owed for it. If this response is lost, the reply is not: wait_on_ack
	// answers from the durable row again until retention.
	_ = h.store.MarkOutboundDelivered(ctx, row.ID)
	files, missing := h.replyFiles(row.ReplyAttachments)
	reply := row.Reply
	if missing > 0 {
		reply = strPtr(derefOr(row.Reply, "") + missingFilesNote(missing))
	}
	_, _ = h.ask.asks.Resolve(ctx, row.ID, row.CloseReason, reply, files)
	return AskWaitResponse{CorrelationID: row.ID, Status: "resolved", Reply: reply, CloseReason: strPtr(row.CloseReason), Responder: strPtr(row.ToName), Attachments: files}, nil
}

// homeReplyRef is what a note to the human at home replies to, in home's
// terms: a message here that came from home (the human's mail, #798) is
// named by the id home gave it, which home knows as its own send. Anything
// else here means nothing at home, so nothing is sent.
func (h *Hub) homeReplyRef(ctx context.Context, home, inReplyTo string) string {
	if inReplyTo == "" || h.store == nil {
		return ""
	}
	m, err := h.store.PeerMessage(ctx, inReplyTo)
	if err != nil || m == nil || m.TraceID == "" {
		return ""
	}
	if in, err := h.store.GetInbound(ctx, m.TraceID); err == nil && in.FromMachine == home {
		return in.ID
	}
	return ""
}

// remoteNotify sends one notify to a peer on another machine.
func (h *Hub) remoteNotify(ctx context.Context, caller, name, machine, text string, attachments []map[string]any) (string, string, error) {
	return h.remoteNotifyThread(ctx, caller, name, machine, text, "", "", attachments)
}

// remoteNotifyThread is remoteNotify carrying a progress thread and an
// in_reply_to across, as a note to the human at home needs them (the home
// inbox owns the thread).
func (h *Hub) remoteNotifyThread(ctx context.Context, caller, name, machine, text, thread, inReplyTo string, attachments []map[string]any) (string, string, error) {
	_, from, err := h.remoteCaller(caller, name == remoteHumanName, false)
	if err != nil {
		return "", "", err
	}
	target, epoch, err := h.resolveRemote(ctx, from, name, machine)
	if err != nil {
		return "", "", err
	}
	refs, err := h.shipAttachments(ctx, from, machine, target, attachments)
	if err != nil {
		return "", "", err
	}
	id, outcome, _, err := h.sendRemoteNote(ctx, from, machine, target, epoch, "", text, thread, inReplyTo, refs)
	return id, outcome, err
}

func (h *Hub) sendRemoteNotify(ctx context.Context, from state.RemotePrincipal, machine string, target remotePeer, epoch, text string) (string, string, error) {
	return h.sendRemoteNotifyThread(ctx, from, machine, target, epoch, text, "", "")
}

func (h *Hub) sendRemoteNotifyThread(ctx context.Context, from state.RemotePrincipal, machine string, target remotePeer, epoch, text, thread, inReplyTo string) (string, string, error) {
	id, outcome, _, err := h.sendRemoteNote(ctx, from, machine, target, epoch, "", text, thread, inReplyTo, nil)
	return id, outcome, err
}

// sendRemoteNote is sendRemoteNotifyThread that also says whether the
// agent read the note while it was delivered (the human's, #1137).
// id is the note's id, minted by a caller that records the note before it
// goes (humanMail), or "" for one minted here.
func (h *Hub) sendRemoteNote(ctx context.Context, from state.RemotePrincipal, machine string, target remotePeer, epoch, id, text, thread, inReplyTo string, attachments []remoteAttachmentRef) (_ string, outcome string, read bool, err error) {
	if id == "" {
		id = newRemoteID("notif")
	}
	var receipt remoteReceipt
	status, err := h.remote.machineCall(ctx, machine, "/remote/notify", remoteCreateRequest{ID: id, From: from, ToPeer: target.PeerID, Text: text, ExpectedEpoch: epoch, Thread: thread, InReplyTo: inReplyTo, Attachments: attachments}, &receipt)
	id, outcome, err = noteOutcome(id, status, receipt, err)
	return id, outcome, receipt.Read, err
}

// noteOutcome is what a /remote/notify call came to.
func noteOutcome(id string, status int, receipt remoteReceipt, err error) (string, string, error) {
	switch {
	case err == nil && receipt.State == state.RemoteDelivered:
		return id, "delivered", nil
	case err == nil && receipt.CloseReason == "queued":
		return id, "queued", nil
	case err == nil:
		return id, receipt.CloseReason, nil
	case errors.Is(err, relay.ErrRelayDown) || (status >= 400 && status < 500):
		return id, "", routeErr(max(status, http.StatusServiceUnavailable), err.Error())
	default:
		return id, "uncertain", nil
	}
}

// remoteListing is discovery's result: peers by machine and the machines it
// could not include.
type remoteListing struct {
	rows    []remoteRow
	partial []string
}

type remoteRow struct {
	machine string
	epoch   string
	peer    remotePeer
}

// discoverRemote lists peers in the caller's shared circle on up to
// remoteFanout other machines, within one budget for enumeration and fan-out.
func (h *Hub) discoverRemote(ctx context.Context, from state.RemotePrincipal) remoteListing {
	ctx, cancel := context.WithTimeout(ctx, remoteListBudget)
	defer cancel()
	machines, err := h.remote.link.Machines(ctx)
	if err != nil {
		return remoteListing{partial: []string{"(machine list unavailable)"}}
	}
	sort.Strings(machines)
	var out remoteListing
	if len(machines) > remoteFanout {
		out.partial = append(out.partial, machines[remoteFanout:]...)
		machines = machines[:remoteFanout]
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, machine := range machines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var resp remotePeersResponse
			_, err := h.remote.machineCall(ctx, machine, "/remote/peers", remotePeersRequest{From: from}, &resp)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				out.partial = append(out.partial, machine)
				return
			}
			for _, p := range resp.Peers {
				out.rows = append(out.rows, remoteRow{machine: machine, epoch: resp.StoreEpoch, peer: p})
			}
		}()
	}
	wg.Wait()
	sort.Strings(out.partial)
	sort.Slice(out.rows, func(i, j int) bool {
		if out.rows[i].machine != out.rows[j].machine {
			return out.rows[i].machine < out.rows[j].machine
		}
		return out.rows[i].peer.DisplayName < out.rows[j].peer.DisplayName
	})
	return out
}

// remoteBroadcast is the per-target outcome of a broadcast to other machines.
type remoteBroadcast struct {
	Sent      []string `json:"remote_sent"`
	Queued    []string `json:"remote_queued"`
	Failed    []string `json:"remote_failed"`
	Uncertain []string `json:"remote_uncertain"`
	Partial   []string `json:"partial,omitempty"`
}

// String is the MCP rendering: counts, then the targets that need attention.
func (b remoteBroadcast) String() string {
	out := fmt.Sprintf(" remote_sent=%d remote_queued=%d remote_failed=%d remote_uncertain=%d", len(b.Sent), len(b.Queued), len(b.Failed), len(b.Uncertain))
	for _, group := range []struct {
		label string
		names []string
	}{{"queued", b.Queued}, {"failed", b.Failed}, {"uncertain", b.Uncertain}} {
		if len(group.names) > 0 {
			out += fmt.Sprintf(" %s_targets=%s", group.label, strings.Join(group.names, ","))
		}
	}
	if len(b.Partial) > 0 {
		out += " partial=" + strings.Join(b.Partial, ",")
	}
	return out
}

// broadcastRemote notifies every discovered peer in the caller's shared
// circle on other machines and reports the outcome per target.
func (h *Hub) broadcastRemote(ctx context.Context, from state.RemotePrincipal, text string) remoteBroadcast {
	listing := h.discoverRemote(ctx, from)
	var mu sync.Mutex
	out := remoteBroadcast{Sent: []string{}, Queued: []string{}, Failed: []string{}, Uncertain: []string{}, Partial: listing.partial}
	var wg sync.WaitGroup
	slots := make(chan struct{}, remoteCheckBatch)
	for _, row := range listing.rows {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			callCtx, cancel := context.WithTimeout(ctx, remoteSendTimeout)
			defer cancel()
			_, outcome, err := h.sendRemoteNotify(callCtx, from, row.machine, row.peer, row.epoch, text)
			name := remoteName(row.machine, row.peer)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err != nil:
				out.Failed = append(out.Failed, name)
			case outcome == "delivered":
				out.Sent = append(out.Sent, name)
			case outcome == "queued":
				out.Queued = append(out.Queued, name)
			case outcome == "uncertain":
				out.Uncertain = append(out.Uncertain, name)
			default:
				out.Failed = append(out.Failed, name)
			}
		}()
	}
	wg.Wait()
	for _, names := range [][]string{out.Sent, out.Queued, out.Failed, out.Uncertain} {
		sort.Strings(names)
	}
	return out
}

// localAddress reads the address a send names, local or remote, before
// anything resolves it (readAddress with this machine's id).
func (h *Hub) localAddress(to string) string {
	self := ""
	if h.remote != nil {
		self = h.remote.self
	}
	return readAddress(to, self)
}

// readAddress drops what only decorates a name: leading "@"s (a message
// header names its sender "@name" or "@name@machine", and agents copy that
// form as the target, #1465) and "@self" after a name here (an address a
// client read from this machine's own rows, address or peer_id@machine). An
// address that is not a clean name after that is malformed and comes back
// whole, so it fails as an unknown peer: nothing or "*" (no recipient and
// everyone are only ever the literal input), and "@self" after a name that
// still names a machine (bob@beta@self never becomes bob@beta, a send to
// another machine). Every result is a clean name or its unchanged input, so
// reading it again changes nothing, and the layers that read one address
// always agree.
func readAddress(to, self string) string {
	name := strings.TrimLeft(to, "@")
	if self != "" {
		if here, ok := strings.CutSuffix(name, "@"+self); ok {
			if strings.Contains(here, "@") {
				return to
			}
			name = here
		}
	}
	if name == "" || name == "*" {
		return to
	}
	return name
}

// notifyAddress sends a notify addressed name@machine to another machine.
// handled is false when the address is not remote, so the caller routes it
// locally; warning is then what the sender must hear about that local
// delivery.
func (h *Hub) notifyAddress(ctx context.Context, caller, address, text string, attachments []map[string]any, thread, inReplyTo string) (handled bool, id, outcome, warning string, err error) {
	// A note to the human from a machine that is not home goes home, with
	// its thread and its attachments (uploaded there first, #1134). One
	// with attachments for a home that cannot take them stays in this
	// machine's inbox, as every such note did before (a note the human
	// never sees is worse than one in the wrong inbox), and the sender is
	// told so.
	if home := h.homeElsewhere(caller, address); home != "" {
		if why := h.attachmentsStay(ctx, home, attachments); why != "" {
			return false, "", "", fmt.Sprintf("note and attachments kept on %s, not sent home: %s, so the human may not see them", h.remote.self, why), nil
		}
		if err := h.homeOnline(ctx, home); err != nil {
			return true, "", "", "", err
		}
		id, outcome, err = h.remoteNotifyThread(ctx, caller, remoteHumanName, home, text, thread, h.homeReplyRef(ctx, home, inReplyTo), attachments)
		if err != nil {
			return true, id, outcome, "", fmt.Errorf("notify failed: %w", err)
		}
		return true, id, outcome, "", nil
	}
	name, machine, err := h.remoteAddress(ctx, address)
	if errors.Is(err, errNotRemote) {
		return false, "", "", "", nil
	}
	if err != nil {
		return true, "", "", "", err
	}
	if thread != "" {
		return true, "", "", "", routeErr(http.StatusUnprocessableEntity, "a cross-machine notify cannot carry a correlation_id: only the local human's inbox threads a notify")
	}
	id, outcome, err = h.remoteNotify(ctx, caller, name, machine, text, attachments)
	if err != nil {
		return true, id, outcome, "", fmt.Errorf("notify failed: %w", err)
	}
	return true, id, outcome, "", nil
}

// broadcastAcross extends a local broadcast to the caller's shared circle on
// other machines; nil when cross-machine circles are off or the caller has no
// shared circle.
func (h *Hub) broadcastAcross(ctx context.Context, caller, text string) *remoteBroadcast {
	if h.remote == nil {
		return nil
	}
	_, from, err := h.remoteCaller(caller, false, false)
	// A broadcast reaches the caller's shared circle; the human's is not
	// carried across machines (unchanged by rfcs/machines.md).
	if err != nil || from.IsHuman() {
		return nil
	}
	out := h.broadcastRemote(ctx, from, text)
	return &out
}

func contains(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

// remoteHumanName is how a daemon names the owner's human to another
// machine: the target resolves it to its own human peer, whatever that peer
// is called there.
const remoteHumanName = "human"

// homeOnline fails with machine_offline when home is not connected, so a
// message to the human says so plainly instead of a transport error.
func (h *Hub) homeOnline(ctx context.Context, home string) error {
	listCtx, cancel := context.WithTimeout(ctx, remoteListBudget)
	defer cancel()
	var machines []string
	var seen string
	var err error
	if status, ok := h.remote.link.(interface {
		HomeStatus(context.Context) ([]string, string, string, error)
	}); ok {
		machines, _, seen, err = status.HomeStatus(listCtx)
	} else {
		machines, err = h.remote.link.Machines(listCtx)
	}
	if err == nil && !contains(machines, home) {
		body := map[string]any{"error": "home_offline", "home_id": home,
			"detail": proto.HomeOfflineDetail(home, seen) + " Your message was not sent; send it again when home is back."}
		if seen != "" {
			body["home_seen_at"] = seen
		}
		return routeErr(http.StatusServiceUnavailable, body)
	}
	return nil
}

// homeElsewhere is the home machine when a registered peer (not the human)
// sends to the owner's human and the relay says home is another machine
// (rfcs/machines.md): the message goes there. "" means it stays here: the
// relay is off, not yet answered, this machine is home, or the caller is
// unregistered or the human.
func (h *Hub) homeElsewhere(caller, to string) string {
	if h.remote == nil || to == "" {
		return ""
	}
	if p := h.senderPeer(&caller); p == nil || h.fromHuman(caller) {
		return ""
	}
	link, ok := h.remote.link.(interface{ Home() (bool, bool, string) })
	if !ok {
		return ""
	}
	known, isHome, homeID := link.Home()
	if !known || isHome || homeID == "" || homeID == h.remote.self {
		return ""
	}
	human, _ := h.humanPeer()
	if p := h.senderPeer(&to); human == "" || p == nil || p.PeerID != human {
		return ""
	}
	return homeID
}

// humanRepairEvery bounds repairHumanRemote: the human's surfaces read the
// inbox and conversations often, and one read-back per interval is enough.
const humanRepairEvery = 30 * time.Second

// repairHumanRemote is reconcileRemote for the owner's human, who has no
// hooks to run it: piggy-backed on the human's own reads (GET /inbox and
// /conversation), at most once per humanRepairEvery, in the background so
// the read is not slowed. A settlement push the human's machine missed
// (asleep, the relay dropped) is read back from the target.
func (h *Hub) repairHumanRemote(ctx context.Context) {
	if h.remote == nil {
		return
	}
	human, _ := h.humanPeer()
	if human == "" {
		return
	}
	now := time.Now().UnixNano()
	last := h.remote.humanRepair.Load()
	if now-last < int64(humanRepairEvery) || !h.remote.humanRepair.CompareAndSwap(last, now) {
		return
	}
	go h.reconcileRemote(context.WithoutCancel(ctx), human)
}
