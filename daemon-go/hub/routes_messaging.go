package hub

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// ============================================================================
// Messaging HTTP route group — POST /notify, POST /broadcast.
//
// Port of repowire/daemon/routes/messages.py (the notify/broadcast slice). The
// wire shapes (request + response JSON) match the Python daemon byte-for-byte
// because CLI/bot/relay clients depend on them. The handlers compose:
//
//   * LazyRepair (maintenance piggy-backs on a real request, never a timer)
//   * a created/resolved/terminal delivery-trace breadcrumb (notify only)
//   * service.PeerDelivery (registry access-check + transport choice + queue fallback)
//
// Error mapping mirrors the Python route, as JSON bodies (never a bare 500):
//   ambiguous peer       -> 409   unknown peer            -> 404
//   forbidden (circle)   -> 403   no-live-transport (503) -> records no_connection
//
// The seed gate lives in service.PeerDelivery; this
// layer is HTTP plumbing + truthful tracing.
// ============================================================================

// lazyRepairer is the narrow seam the messaging routes need from the registry:
// demand-driven maintenance kicked off in a TRACKED goroutine on every request
// (LazyRepairAsync, not a bare `go LazyRepair(...)`, so Registry.Close can join
// it before shutdown closes the Store). The concrete *peer.Registry satisfies
// it.
type lazyRepairer interface {
	LazyRepairAsync(ctx context.Context)
}

// deliveryTracer records delivery-trace stages. *state.Store satisfies it via
// RecordTrace. nil disables tracing (the route still works — tracing is a
// breadcrumb, not a delivery dependency).
//
// ponytail: the Go state.Store has RecordTrace but no record_outcome analogue
// yet, so the truthful-terminal-stage truth table (Python
// DeliveryTraceStore.record_outcome) is reproduced inline in recordOutcome
// below. Promote it onto *state.Store when another caller needs it.
type deliveryTracer interface {
	RecordTrace(ctx context.Context, traceID, kind, stage, status, deliveryID, peerID, fromPeerID string, detail map[string]any) error
}

// MessagingRoutes owns POST /notify and POST /broadcast. It depends on the
// delivery service (not the concrete registry) so the transport-choice and
// access-check policy stays in one place; reg is the LazyRepair seam and traces
// is the optional breadcrumb sink. Auth is supplied by the hub's requireAuth
// wrapper at registration so there is one bearer-token implementation.
type MessagingRoutes struct {
	delivery *service.PeerDelivery
	reg      lazyRepairer
	traces   deliveryTracer
	remote   remoteMessenger
	wire     *service.Wire // records each notify's parties; nil records none
}

// remoteMessenger carries name@machine notifies and the cross-machine part of
// a broadcast (cross-machine circles). The hub supplies it at registration;
// nil keeps both routes local.
type remoteMessenger interface {
	notifyAddress(ctx context.Context, caller, address, text string, attachments []map[string]any, thread, inReplyTo string) (handled bool, id, outcome, warning string, err error)
	localAddress(to string) string
	broadcastAcross(ctx context.Context, caller, text string) *remoteBroadcast
}

// NewMessagingRoutes wires the messaging route group. traces may be nil (tracing
// disabled).
func NewMessagingRoutes(delivery *service.PeerDelivery, reg lazyRepairer, traces deliveryTracer) *MessagingRoutes {
	return &MessagingRoutes{delivery: delivery, reg: reg, traces: traces}
}

// Register attaches the messaging endpoints to the mux, each wrapped by the
// hub's auth middleware (the shared require_auth analogue).
func (mr *MessagingRoutes) Register(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("POST /notify", auth(mr.handleNotify))
	mux.HandleFunc("POST /broadcast", auth(mr.handleBroadcast))
}

// ----------------------------------------------------------------------------
// Wire types — match daemon/routes/messages.py field-for-field.
// ----------------------------------------------------------------------------

type notifyRequest struct {
	FromPeer     string           `json:"from_peer"`
	ToPeer       string           `json:"to_peer"`
	Text         string           `json:"text"`
	Attachments  []map[string]any `json:"attachments"`
	BypassCircle bool             `json:"bypass_circle"`
	Circle       *string          `json:"circle"`
	// CorrelationID is an ask of the human's this notify reports progress
	// on: the inbox threads it there (service.NotifyParams.ThreadID).
	CorrelationID string `json:"correlation_id"`
	// InReplyTo is what this message replies to (see AskRequest.InReplyTo).
	InReplyTo string `json:"in_reply_to"`
}

type notifyResponse struct {
	OK            bool   `json:"ok"`
	Status        string `json:"status"`
	DeliveryState string `json:"delivery_state"`
	Delivered     bool   `json:"delivered"`
	Queued        bool   `json:"queued"`
	Reason        string `json:"reason"`
	// Warning is what the sender should know about where the notify went:
	// a note to the human kept on this machine with its attachments (#1134).
	Warning               string         `json:"warning,omitempty"`
	FromPeerID            *string        `json:"from_peer_id"`
	FromPeerName          *string        `json:"from_peer_name"`
	ToPeerID              *string        `json:"to_peer_id"`
	ToPeerName            *string        `json:"to_peer_name"`
	RepowireSessionID     *string        `json:"repowire_session_id"`
	FromRepowireSessionID *string        `json:"from_repowire_session_id"`
	ToRepowireSessionID   *string        `json:"to_repowire_session_id"`
	HookDelivery          map[string]any `json:"hook_delivery"`
	DeliveryID            *string        `json:"delivery_id"`
	// MessageID names the agent recipient's message record.
	MessageID *string `json:"message_id,omitempty"`
	// InboxItemID and Surfaces are set when the recipient is the human peer.
	InboxItemID *string  `json:"inbox_item_id,omitempty"`
	Surfaces    []string `json:"surfaces,omitempty"`
	// ThreadID is the ask the human's item was filed under, null when a
	// requested correlation_id did not qualify; omitted without one.
	ThreadID *string `json:"thread_id,omitempty"`
}

type broadcastRequest struct {
	FromPeer     string   `json:"from_peer"`
	Text         string   `json:"text"`
	Exclude      []string `json:"exclude"`
	BypassCircle bool     `json:"bypass_circle"`
}

type broadcastResponse struct {
	OK     bool                `json:"ok"`
	SentTo []string            `json:"sent_to"`
	Failed []map[string]string `json:"failed"`
	*remoteBroadcast
}

// ----------------------------------------------------------------------------
// POST /notify
// ----------------------------------------------------------------------------

func (mr *MessagingRoutes) handleNotify(w http.ResponseWriter, r *http.Request) {
	var req notifyRequest
	if !readJSONBody(w, r, &req) {
		return
	}
	if writeTextTooLong(w, service.CheckMessage(req.Text)) {
		return
	}
	if err := service.CheckInReplyTo(req.InReplyTo); err != nil {
		writeJSONError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}

	ctx := r.Context()
	// Maintenance piggy-backs on the request; never a timer.
	mr.reg.LazyRepairAsync(context.Background())

	warning := ""
	if mr.remote != nil {
		req.ToPeer = mr.remote.localAddress(req.ToPeer)
		handled, id, outcome, kept, err := mr.remote.notifyAddress(ctx, req.FromPeer, req.ToPeer, req.Text, req.Attachments, req.CorrelationID, req.InReplyTo)
		warning = kept
		if handled {
			// The source traces under the cross-machine notify id.
			if id != "" {
				mr.trace(ctx, id, "notify", "created", "", id, "", req.FromPeer, map[string]any{"to_peer": req.ToPeer})
				status := "ok"
				if err != nil || outcome == "not_delivered" {
					status = "fail"
				}
				mr.trace(ctx, id, "notify", "remote_"+outcome, status, id, "", req.FromPeer, nil)
			}
			if err != nil {
				writeRouteError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, notifyResponse{OK: true, Status: outcome, DeliveryState: outcome,
				Delivered: outcome == "delivered", Queued: outcome == "queued", ToPeerName: strPtr(req.ToPeer), DeliveryID: strPtr(id)})
			return
		}
	}

	result, deliveryID, err := mr.notifyTraced(ctx, service.NotifyParams{
		FromPeer:     req.FromPeer,
		ToPeer:       req.ToPeer,
		Text:         req.Text,
		BypassCircle: req.BypassCircle,
		Circle:       req.Circle,
		Attachments:  req.Attachments,
		ThreadID:     req.CorrelationID,
		InReplyTo:    req.InReplyTo,
	})
	if err != nil {
		mr.writeNotifyError(w, ctx, req, deliveryID, err)
		return
	}

	var inboxItemID, threadID *string
	var surfaces []string
	if result.Inbox != nil {
		inboxItemID, surfaces, threadID = strPtr(result.Inbox.ItemID), result.Inbox.Surfaces, strPtr(result.Inbox.Thread)
	}
	writeJSON(w, http.StatusOK, notifyResponse{
		OK:                    true,
		Status:                result.Status,
		DeliveryState:         result.DeliveryState,
		Delivered:             result.Delivered(),
		Queued:                result.Queued(),
		Reason:                result.Reason,
		FromPeerID:            peerIDPtr(result.FromPeerID),
		FromPeerName:          nameStrPtr(result.FromPeerName),
		ToPeerID:              strPtr(string(result.ToPeerID)),
		ToPeerName:            nameStrPtr(result.ToPeerName),
		RepowireSessionID:     result.RepowireSessionID,
		FromRepowireSessionID: result.FromRepowireSessionID,
		ToRepowireSessionID:   result.ToRepowireSessionID,
		HookDelivery:          result.HookDelivery,
		DeliveryID:            strPtr(deliveryIfEmpty(result.DeliveryID, deliveryID)),
		MessageID:             strPtr(result.MessageID),
		InboxItemID:           inboxItemID,
		Surfaces:              surfaces,
		ThreadID:              threadID,
		Warning:               warning,
	})
}

// notifyTraced is the one notify path HTTP /notify and MCP notify_peer share:
// mint the delivery id (also the trace id), record created before the send so
// a trace exists even if delivery throws, then resolved_peer, an optional
// pending breadcrumb when the queue fallback held the message, and the
// terminal outcome from the receipt (never assumed). An error ends the trace
// too: no_connection when there is no live transport, send_failed for any
// other (a full inbox, a store failure, an access rejection the caller maps),
// with its reason (notifyErrorReason). A message whose receipt was lost may
// have landed: it ends as any unverified send does, never as a failure. The
// outcome is recorded even if the caller has hung up; only a failing store
// loses it. params.DeliveryID is overwritten.
func (mr *MessagingRoutes) notifyTraced(ctx context.Context, params service.NotifyParams) (service.NotifyResult, string, error) {
	deliveryID := service.NewNotifyDeliveryID()
	params.DeliveryID = deliveryID
	created := map[string]any{"to_peer": params.ToPeer}
	if params.InReplyTo != "" {
		created["in_reply_to"] = params.InReplyTo
	}
	mr.trace(ctx, deliveryID, "notify", "created", "", deliveryID, "", "", created)

	result, err := mr.delivery.Notify(ctx, params)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditWriteTimeout)
	defer cancel()
	if err != nil {
		stage, status, detail := "send_failed", "fail", map[string]any{"error": notifyErrorReason(err)}
		switch {
		case errors.Is(err, service.ErrReceiptLost):
			stage, status, detail = "websocket_sent", "", receiptLostDetail()
		case isTransportUnavailable(err):
			stage = "no_connection"
		}
		mr.trace(ctx, deliveryID, "notify", stage, status, deliveryID, "", "", detail)
		return result, deliveryID, err
	}

	toPeerID := string(result.ToPeerID)
	fromPeerID := ""
	if result.FromPeerID != nil {
		fromPeerID = string(*result.FromPeerID)
	}
	mr.trace(ctx, deliveryID, "notify", "resolved_peer", "", deliveryID, toPeerID, fromPeerID,
		mr.wire.WithProvenance(ctx, nil, proto.PeerID(fromPeerID), result.ToPeerID))
	if result.Queued() {
		mr.trace(ctx, deliveryID, "notify", "pending", "", deliveryID, toPeerID, fromPeerID, map[string]any{"reason": result.Reason})
	}
	if result.HookDelivery != nil || !result.Queued() {
		mr.recordOutcome(ctx, deliveryID, "notify", toPeerID, fromPeerID, result.Transport, result.HookDelivery)
	}
	return result, deliveryID, nil
}

// notifyErrorReason names what kind of error ended a notify, in a fixed word:
// the trace ledger keeps it past content retention, so it carries no peer
// names, circles or runtime text. The reasons POST /notify answers with are
// the same words (writeNotifyError).
func notifyErrorReason(err error) string {
	msg := err.Error()
	switch {
	case service.IsInboxFull(err):
		return "inbox_full"
	case isTransportUnavailable(err):
		return "no_live_transport"
	case errors.Is(err, service.ErrQueueUnavailable):
		return "queue_unavailable"
	case errors.Is(err, service.ErrReceiptLost): // with an error no case above names
		return "no_live_transport"
	case errors.Is(err, service.ErrThreadNotHuman):
		return "thread_not_human"
	case errors.As(err, new(*proto.NotAddressableError)):
		return "peer_not_addressable"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "cancelled"
	case strings.HasPrefix(msg, "Ambiguous peer name"):
		return "ambiguous_peer"
	case strings.HasPrefix(msg, "Unknown peer"):
		return "unknown_peer"
	case strings.HasPrefix(msg, "Circle boundary"):
		return "circle_boundary"
	}
	return "other"
}

// receiptLostHint answers a send whose receipt was lost (ErrReceiptLost),
// whatever other error came with it: sent again, it could run twice.
func receiptLostHint(peer string) string {
	return "Peer " + peer + " did not confirm the message, which may have been delivered. Do not resend it."
}

// receiptLostDetail is its trace detail, on websocket_sent: sent, unverified.
func receiptLostDetail() map[string]any {
	return map[string]any{"transport": "ws", "verified": false, "error": "receipt_lost"}
}

// writeNotifyError maps a delivery error to the JSON body + status code the
// Python route returns. CheckAccess rejections are distinguished by message
// prefix ("Unknown peer" / "Ambiguous peer name"), matching the Python
// ValueError-string discrimination; a no-live-transport TransportError
// (service.ErrNotConnected) becomes a 503 with a no_connection trace breadcrumb.
func (mr *MessagingRoutes) writeNotifyError(w http.ResponseWriter, ctx context.Context, req notifyRequest, deliveryID string, err error) {
	msg, reason := err.Error(), notifyErrorReason(err)
	if errors.Is(err, service.ErrReceiptLost) {
		msg = receiptLostHint(req.ToPeer)
	}
	switch reason {
	case "inbox_full":
		// Backpressure, not a refusal of the sender: retry later.
		writeJSON(w, http.StatusTooManyRequests, accessErrorBody(reason, "failed", reason, msg, req))
	case "no_live_transport":
		if !errors.Is(err, service.ErrReceiptLost) {
			msg = "Peer " + req.ToPeer + " has no live connection."
		}
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"ok":             false,
			"status":         "unavailable",
			"delivery_state": reason,
			"delivered":      false,
			"queued":         false,
			"reason":         reason,
			"detail":         msg,
			"from_peer_name": req.FromPeer,
			"to_peer_name":   req.ToPeer,
		})
	case "queue_unavailable":
		// The store failed, not the sender's access: retry later.
		writeJSON(w, http.StatusServiceUnavailable, accessErrorBody(reason, "failed", reason, msg, req))
	case "thread_not_human":
		writeJSON(w, http.StatusUnprocessableEntity, accessErrorBody("invalid_request", "failed", reason, msg, req))
	case "peer_not_addressable":
		// Nothing was registered or queued: the target cannot take input.
		body := accessErrorBody(reason, "failed", reason, msg, req)
		var na *proto.NotAddressableError
		_ = errors.As(err, &na)
		body["peer_id"], body["parent_peer_id"] = na.PeerID, nil
		if resolver, ok := mr.reg.(interface{ ParentPeer(*proto.Peer) *proto.Peer }); ok && na.ParentRuntimeID != "" {
			if parent := resolver.ParentPeer(&proto.Peer{PeerID: na.PeerID, Provenance: proto.Provenance{ParentRuntimeID: na.ParentRuntimeID}}); parent != nil {
				body["parent_peer_id"] = parent.PeerID
			}
		}
		writeJSON(w, http.StatusConflict, body)
	case "ambiguous_peer":
		writeJSON(w, http.StatusConflict, accessErrorBody(reason, "failed", reason, msg, req))
	case "unknown_peer":
		writeJSON(w, http.StatusNotFound, accessErrorBody("not_found", reason, reason, msg, req))
	default:
		// Any other CheckAccess error is a circle/authorization rejection.
		writeJSON(w, http.StatusForbidden, accessErrorBody("forbidden", "failed", "forbidden", msg, req))
	}
}

func accessErrorBody(errStatus, deliveryState, reason, detail string, req notifyRequest) map[string]any {
	return map[string]any{
		"ok":             false,
		"status":         errStatus,
		"delivery_state": deliveryState,
		"delivered":      false,
		"queued":         false,
		"reason":         reason,
		"detail":         detail,
		"from_peer_name": req.FromPeer,
		"to_peer_name":   req.ToPeer,
	}
}

// ----------------------------------------------------------------------------
// POST /broadcast
// ----------------------------------------------------------------------------

func (mr *MessagingRoutes) handleBroadcast(w http.ResponseWriter, r *http.Request) {
	var req broadcastRequest
	if !readJSONBody(w, r, &req) {
		return
	}
	if writeTextTooLong(w, service.CheckMessage(req.Text)) {
		return
	}

	ctx := r.Context()
	mr.reg.LazyRepairAsync(context.Background())

	// Best-effort per-recipient: service.PeerDelivery.Broadcast never aborts the fanout
	// on a single failure, and defers pending_first_turn WS peers behind the seed gate.
	sent, failed := mr.delivery.Broadcast(ctx, req.FromPeer, req.Text, req.Exclude, req.BypassCircle)

	sentTo := make([]string, 0, len(sent))
	for _, n := range sent {
		sentTo = append(sentTo, string(n))
	}
	failedOut := make([]map[string]string, 0, len(failed))
	for _, f := range failed {
		failedOut = append(failedOut, map[string]string{"peer": string(f.PeerID), "error": f.Error})
	}

	resp := broadcastResponse{OK: true, SentTo: sentTo, Failed: failedOut}
	if mr.remote != nil {
		resp.remoteBroadcast = mr.remote.broadcastAcross(ctx, req.FromPeer, req.Text)
	}
	writeJSON(w, http.StatusOK, resp)
}

// ----------------------------------------------------------------------------
// Helpers
// ----------------------------------------------------------------------------

// trace records one delivery-trace stage best-effort (nil tracer = no-op). A
// trace write failure is logged-and-swallowed: tracing is a breadcrumb, not a
// delivery dependency.
func (mr *MessagingRoutes) trace(ctx context.Context, traceID, kind, stage, status, deliveryID, peerID, fromPeerID string, detail map[string]any) {
	if mr.traces == nil {
		return
	}
	_ = mr.traces.RecordTrace(ctx, traceID, kind, stage, status, deliveryID, peerID, fromPeerID, detail)
}

// recordOutcome reproduces DeliveryTraceStore.record_outcome's truth table: a
// transport receipt is the only proof of injection — callers never hand-assert
// it. Hook injection and native thread acceptance remain distinct so a native
// delivery is never mislabeled as tmux pane injection.
func (mr *MessagingRoutes) recordOutcome(ctx context.Context, traceID, kind, peerID, fromPeerID, transport string, hookDelivery map[string]any) {
	recordDeliveryOutcome(ctx, mr.traces, traceID, kind, peerID, fromPeerID, transport, hookDelivery)
}

// recordDeliveryOutcome is shared by notify and ask route groups. Keeping the
// receipt truth table in one place prevents native asks from drifting into a
// different (or missing) trace vocabulary.
func recordDeliveryOutcome(ctx context.Context, traces deliveryTracer, traceID, kind, peerID, fromPeerID, transport string, hookDelivery map[string]any) {
	if traces == nil {
		return
	}
	rec := func(stage, status string, detail map[string]any) {
		_ = traces.RecordTrace(ctx, traceID, kind, stage, status, traceID, peerID, fromPeerID, detail)
	}
	var hookStatus string
	if hookDelivery != nil {
		if s, ok := hookDelivery["status"].(string); ok {
			hookStatus = s
		}
	}
	switch hookStatus {
	case "inbox_stored":
		// The inbox records inbox_stored and the surface stages itself, on
		// every entry point (HTTP, MCP, ask replies, broadcast).
	case "injected":
		rec("hook_received", "", nil)
		rec("pane_injected", "", nil)
	case "accepted":
		rec("thread_input_accepted", "", map[string]any{"transport": transport})
	case "queued":
		// In an ACP peer's inbox (#1433): it traces acp_queued itself, and
		// thread_input_accepted when its turn starts.
	case "failed", "rejected":
		rec("hook_received", "", nil)
		rec("injection_failed", "fail", map[string]any{"hook_status": hookStatus})
	default:
		rec("websocket_sent", "", map[string]any{"transport": transport, "verified": false})
	}
}

// isTransportUnavailable reports whether err is the no-live-transport rejection
// (service.ErrNotConnected from the WS transport, or a Notify that re-raised it because
// the queue was disabled). A *service.DeliveryInjectionError is NOT transport-
// unavailable — the socket is alive, the pane rejected the injection — but
// notify never raises that (only ask does), so it correctly falls through.
func isTransportUnavailable(err error) bool {
	if _, ok := service.AsDeliveryInjection(err); ok {
		return false
	}
	return errors.Is(err, service.ErrNotConnected) || errors.Is(err, service.ErrTransportUnavailable)
}

// strPtr is duplicated from service/session_control.go (which owns the
// canonical definition, shared with job_runner.go) because this route file is
// on the hub side of the hub/service split — not worth an exported seam for
// three lines.
func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func nameStrPtr(n proto.DisplayName) *string {
	if n == "" {
		return nil
	}
	s := string(n)
	return &s
}

func peerIDPtr(id *proto.PeerID) *string {
	if id == nil {
		return nil
	}
	s := string(*id)
	return &s
}

func deliveryIfEmpty(primary, fallback string) string {
	if primary != "" {
		return primary
	}
	return fallback
}
