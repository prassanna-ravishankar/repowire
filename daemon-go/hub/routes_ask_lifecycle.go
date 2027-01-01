package hub

// Ask-lifecycle HTTP route group: the non-blocking ask/ack model plus the
// blocking /query compat shim. Port of repowire/daemon/routes/asks.py +
// messages.py (the /query handler) and ask_service.py (the ack/answer reply
// flow). Endpoints:
//
//	POST /ask                          register + deliver an ask
//	POST /ack                          close an ask (bare or with reply body)
//	POST /decline                      return an unhandled ask to its asker
//	POST /answer                       answer a structured-question ask
//	POST /query                        legacy blocking RPC (ask-based shim)
//	GET  /asks/pending                 the Stop-hook reminder source
//	POST /asks/{cid}/wait              bounded wait for resolution (wait_on_ack)
//	POST /asks/{cid}/delegate          hand an open ask to another peer
//
// Identity discipline: routing-sensitive lookups resolve to proto.PeerID via the
// registry / service.AskTracker; reply routing in /ack and /answer uses the STORED ask
// recipient (ask.ToPeerID), never the request's compat from_peer. Fail loud over
// silent-degrade: a service.DeliveryInjectionError is a 503 with the ask left for the
// route to close as send_failed (the peer is NOT marked unreachable — the socket
// is alive); an undeliverable ack reply is a 503 with the ask left OPEN for retry.

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/routing"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// askRoutesRegistry is the narrow registry seam the ask-lifecycle routes need.
// It mirrors the PeerRegistry methods the Python asks.py / messages.py handlers
// call (get_peer_by_pane, get_peer, get_peer-by-name, add_event).
//
// The concrete registry satisfies this seam. Keeping it narrow makes route
// tests hermetic (no SQLite and no live transport).
type askRoutesRegistry interface {
	// CheckAccess resolves the canonical sender/target pair and enforces circle
	// boundaries before an ask is registered.
	CheckAccess(ctx context.Context, fromPeer, toPeer string, bypassCircle bool, circle *string) (*proto.Peer, *proto.Peer, error)
	// GetPeerByPane resolves a tmux-pane-keyed transport (Claude Code / Codex
	// hooks) to its peer. (nil,false) when no peer owns the pane.
	GetPeerByPane(pane proto.Pane) (*proto.Peer, bool)
	// GetPeer resolves by peer_id (the canonical key). (nil,false) when unknown.
	GetPeer(id proto.PeerID) (*proto.Peer, bool)
	// GetPeerByName resolves a display_name within an optional circle scope. Used
	// by /query's pre-check and /ask's sender/target resolution. err is the
	// ambiguous-name (ValueError) rejection.
	GetPeerByName(name string, circle *string) (*proto.Peer, error)
	// ResolvePeer resolves a peer_id or display_name strictly: never a
	// surface alias for the human. For a peer's own settings.
	ResolvePeer(identifier string, circle *string) (*proto.Peer, error)
	// AddEvent records a journal event (query/response audit). Best-effort.
	AddEvent(ctx context.Context, typ string, payload map[string]any) (eventID string)
	// GetAllPeers snapshots every registered peer: the routing candidate set.
	GetAllPeers() []*proto.Peer
}

// descriptionClock is the optional registry capability that dates a peer's
// self-description (the concrete registry persists it).
type descriptionClock interface {
	DescriptionSetAt(id proto.PeerID) *time.Time
}

// askLifecycleDeps bundles the services the ask-lifecycle routes compose. Wired
// onto the Hub via WithAskLifecycle; nil-safe (handlers 503 when unwired).
type askLifecycleDeps struct {
	asks      *service.AskTracker
	askMany   *service.AskManyTracker
	questions *service.BlockingQuestions
	delivery  *service.PeerDelivery
	reg       askRoutesRegistry
}

// WithAskLifecycle wires the ask-lifecycle route dependencies onto the hub. The
// concrete *peer.Registry satisfies askRoutesRegistry once the registry port
// lands; until then a test/fake registry is passed. Returns the receiver.
func (h *Hub) WithAskLifecycle(asks *service.AskTracker, delivery *service.PeerDelivery, reg askRoutesRegistry) *Hub {
	h.ask = &askLifecycleDeps{asks: asks, askMany: service.NewAskManyTracker(asks), questions: service.NewBlockingQuestions(asks, reg, &h.grants), delivery: delivery, reg: reg}
	if asks != nil {
		asks.SetUndelivered(h.undeliveredAsks())
	}
	if delivery != nil {
		delivery.OnAskClosed(func(ctx context.Context, ask *service.Ask, reason, reply string, delivered bool) {
			h.recordAskClosed(ctx, ask, reason, reply, delivered, false)
		})
	}
	return h
}

func (h *Hub) traceAsk(ctx context.Context, cid, stage, status string, ask *service.Ask, detail map[string]any) {
	if h.deliveryTraces == nil {
		return
	}
	peerID, fromPeerID := "", ""
	if ask != nil {
		peerID = string(ask.ToPeerID)
		fromPeerID = string(ask.FromPeerID)
	}
	if err := h.deliveryTraces.RecordTrace(ctx, cid, "ask", stage, status, cid, peerID, fromPeerID, detail); err != nil {
		log.Printf("ask %s: trace %s: %v", cid, stage, err)
	}
}

// traceAskClosed records the terminal stages. The closing reply text is kept
// on the closed stage (bounded) so `repowire advanced why` can replay a thread from the
// ledger after the in-memory ask has been evicted.
func (h *Hub) traceAskClosed(ctx context.Context, ask *service.Ask, reason, reply string) {
	if ask == nil {
		return
	}
	h.traceAsk(ctx, ask.CorrelationID, "acked", "", ask, map[string]any{"close_reason": reason})
	detail := map[string]any{"close_reason": reason}
	if reply != "" {
		detail["reply"] = clipTraceText(reply)
	}
	h.closeOutcome(ctx, ask, detail)
	h.traceAsk(ctx, ask.CorrelationID, "closed", "", ask, detail)
}

// recordAskClosed is what every close of an ask with a result records: the ack
// event and the terminal trace stages. The hub's ack, decline and answer paths
// and the service's runtime completions all come through here.
func (h *Hub) recordAskClosed(ctx context.Context, ask *service.Ask, reason, reply string, delivered, hasAttachments bool) {
	// A copy still queued for its holder (a deferred send) is settled now:
	// it must not reach the holder as an open ask later.
	h.dropQueuedCopies(ctx, ask.CorrelationID, ask.ToPeerID, "closed")
	h.emitAckEvent(ctx, ask, reason, delivered, reply != "", hasAttachments)
	if reason == "send_failed" {
		h.traceSendFailed(ctx, ask, reply)
		return
	}
	h.traceAskClosed(ctx, ask, reason, reply)
	h.recordHumanReply(ctx, ask, reason, reply)
}

// humanReplyReasons are the closes by which the ask's holder answered it.
var humanReplyReasons = map[string]bool{"ack": true, "ack_with_msg": true, "answered": true, "declined": true}

// recordHumanReply stores the human's answer on their inbox items for ask, so
// every client can show it beside the question, whichever surface or API the
// human answered from. The surface comes from the inbox reply that carried
// it, else "api".
func (h *Hub) recordHumanReply(ctx context.Context, ask *service.Ask, reason, reply string) {
	if h.inbox == nil || ask == nil || !humanReplyReasons[reason] {
		return
	}
	if human, _ := h.inbox.Human(); human == "" || ask.ToPeerID != human {
		return
	}
	r := state.InboxReply{Surface: inboxSurfaceFrom(ctx), Text: reply}
	if reason == "declined" {
		// Said as the thread says it, so a decline never reads as an answer.
		r.Text = "Declined"
		if reply != "" {
			r.Text += ": " + reply
		}
	}
	if reason == "answered" && ask.Answer != nil && ask.Answer.OptionID != nil {
		r.OptionID = *ask.Answer.OptionID
	}
	if reason == "answered" && ask.Answer != nil && ask.Answer.Outcome == "denied" && r.Text == "" {
		// Said as the thread says it, so a denial never reads as an
		// acknowledgement.
		r.Text = "Denied"
	}
	if err := h.inbox.MarkAskReplied(ctx, ask.CorrelationID, r); err != nil {
		log.Printf("inbox: record reply to %s: %v", ask.CorrelationID, err)
	}
}

type inboxSurfaceKey struct{}

// withInboxSurface tags ctx with the surface an inbox reply came from.
func withInboxSurface(ctx context.Context, surface string) context.Context {
	return context.WithValue(ctx, inboxSurfaceKey{}, surface)
}

func inboxSurfaceFrom(ctx context.Context) string {
	if s, _ := ctx.Value(inboxSurfaceKey{}).(string); s != "" {
		return s
	}
	return "api"
}

// traceSendFailed records the terminal stage of an ask whose delivery failed,
// with the same outcome fields as any other close, and the error when known.
func (h *Hub) traceSendFailed(ctx context.Context, ask *service.Ask, errText string) {
	if ask == nil {
		return
	}
	detail := map[string]any{"close_reason": "send_failed"}
	if errText != "" {
		detail["reply"] = clipTraceText(errText)
	}
	h.closeOutcome(ctx, ask, detail)
	h.traceAsk(ctx, ask.CorrelationID, "closed", "fail", ask, detail)
}

// clipTraceText bounds free text stored in trace detail rows.
func clipTraceText(text string) string {
	const max = 500
	if len(text) <= max {
		return text
	}
	return text[:max] + "…"
}

// askWaitMax mirrors ASK_WAIT_MAX_SECONDS: the hard cap on how long /asks/{cid}/wait
// holds a connection open. The client timeout must sit above this + margin.
const (
	askWaitMaxSeconds     = 50 * time.Second
	askWaitDefaultSeconds = 45 * time.Second
	defaultQueryTimeout   = 60 * time.Second
)

// registerAskLifecycleRoutes attaches the ask-lifecycle handlers to the mux. The
// Method-qualified patterns let ServeMux reject wrong methods before dispatch.
func (h *Hub) registerAskLifecycleRoutes(mux *http.ServeMux) {
	h.wireAskReminders()
	mux.HandleFunc("POST /ask", h.requireAuth(h.handleAsk))
	mux.HandleFunc("POST /ack", h.requireAuth(h.handleAck))
	mux.HandleFunc("POST /decline", h.requireAuth(h.handleDecline))
	mux.HandleFunc("POST /answer", h.requireAuth(h.handleAnswer))
	mux.HandleFunc("POST /questions/ask-blocking", h.requireAuth(h.handleAskBlockingQuestion))
	h.registerApprovalGrantRoutes(mux)
	mux.HandleFunc("POST /query", h.requireAuth(h.handleQuery))
	mux.HandleFunc("POST /ask-many", h.requireAuth(h.handleAskMany))
	mux.HandleFunc("GET /ask-many/{parent_id}", h.requireAuth(h.handleAskManyResult))
	mux.HandleFunc("GET /asks/pending", h.requireAuth(h.handlePendingAsks))
	mux.HandleFunc("GET /asks/history", h.requireAuth(h.handleAskHistory))
	mux.HandleFunc("POST /asks/{correlation_id}/wait", h.requireAuth(h.handleAskWait))
	mux.HandleFunc("POST /asks/{correlation_id}/delegate", h.requireAuth(h.handleDelegate))
}

type askBlockingOption struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}
type askBlockingRequest struct {
	Prompt         string              `json:"prompt"`
	Options        []askBlockingOption `json:"options"`
	Scope          string              `json:"scope"`
	TimeoutSeconds float64             `json:"timeout_seconds"`
	CorrelationID  string              `json:"correlation_id"`
	Origin         string              `json:"origin"`
	FromPeer       string              `json:"from_peer"`
	Metadata       map[string]any      `json:"metadata"`
}

// BlockingQuestions is the hub's blocking-question service, shared with
// transport plugs that relay their runtime's permission requests.
func (h *Hub) BlockingQuestions() *service.BlockingQuestions {
	if h.ask == nil {
		return nil
	}
	return h.ask.questions
}

func (h *Hub) handleAskBlockingQuestion(w http.ResponseWriter, r *http.Request) {
	if !h.askReady(w) {
		return
	}
	var req askBlockingRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	q := service.BlockingQuestion{
		Prompt: req.Prompt, Scope: req.Scope, Wait: time.Duration(req.TimeoutSeconds * float64(time.Second)),
		CorrelationID: req.CorrelationID, Origin: req.Origin, From: req.FromPeer, Metadata: req.Metadata,
	}
	for _, o := range req.Options {
		q.Options = append(q.Options, service.BlockingOption{ID: o.ID, Title: o.Title})
	}
	if req.Scope == "tool_permission" {
		if key, ok := h.grantKeyFor(r.Context(), req.Metadata); ok {
			q.Grant = &key
		}
	}
	answer, err := h.ask.questions.Ask(r.Context(), q)
	switch {
	case writeTextTooLong(w, err):
		return
	case errors.Is(err, service.ErrPromptRequired), errors.Is(err, service.ErrNoAllowOption):
		writeJSONError(w, http.StatusUnprocessableEntity, err.Error())
		return
	case errors.Is(err, service.ErrQuiesced):
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	resp := map[string]any{"correlation_id": answer.CorrelationID, "outcome": answer.Outcome, "option_id": answer.OptionID, "message": answer.Message}
	if answer.Grant != "" {
		resp["grant"] = answer.Grant
	}
	writeJSON(w, http.StatusOK, resp)
}

// ----------------------------------------------------------------------------
// HTTP plumbing (package-shared). This route group is the canonical home of the
// hub's HTTP helpers — the requireAuth bearer-token wrapper, writeJSON,
// writeError, writeJSONError, and decodeJSON. Other route groups call
// h.requireAuth(handler) and reuse these writers without redeclaring them.
// ----------------------------------------------------------------------------

// requireAuth gates an HTTP handler behind the daemon bearer token. An empty
// configured token (h.authToken == "") disables auth (dev/local); same-origin
// requests from the daemon-served localhost dashboard are also allowed.
// Otherwise an "Authorization: Bearer <token>" header must match in constant
// time. Mirrors daemon/auth.py require_auth (401 on missing/invalid).
func (h *Hub) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.authToken == "" || isLocalDashboardRequest(r) {
			next(w, r)
			return
		}
		const prefix = "Bearer "
		got := r.Header.Get("Authorization")
		if !strings.HasPrefix(got, prefix) {
			writeError(w, http.StatusUnauthorized, "Missing authorization header")
			return
		}
		token := strings.TrimPrefix(got, prefix)
		if subtle.ConstantTimeCompare([]byte(token), []byte(h.authToken)) != 1 {
			writeError(w, http.StatusUnauthorized, "Invalid auth token")
			return
		}
		next(w, r)
	}
}

func isLocalDashboardRequest(r *http.Request) bool {
	if !isLocalhost(r) {
		return false
	}
	host := r.Host
	if parsed, _, err := net.SplitHostPort(host); err == nil {
		host = parsed
	}
	if host != "localhost" {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return false
		}
	}
	if r.Header.Get("Sec-Fetch-Site") == "same-origin" {
		return true
	}
	referer, err := url.Parse(r.Referer())
	return err == nil && referer.Host != "" && strings.EqualFold(referer.Host, r.Host)
}

// writeJSON encodes v as the response body with the given status.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError writes a FastAPI-shaped error body ({"detail": <string>}) with the
// given status, matching the Python daemon's HTTPException wire shape.
func writeError(w http.ResponseWriter, status int, detail string) {
	writeJSON(w, status, map[string]any{"detail": detail})
}

// writeJSONError writes an error body; a plain string detail goes through
// writeError. A structured one is flat (#871): its fields at the top (error,
// hint, correlation_id, ...), with detail the sentence a person reads (its
// own detail, else its hint, message or error code), so every error reads the
// same way: {"detail": "...", "error": ...}.
func writeJSONError(w http.ResponseWriter, status int, detail any) {
	switch d := detail.(type) {
	case string:
		writeError(w, status, d)
		return
	case map[string]any:
		body := maps.Clone(d)
		if s, _ := body["detail"].(string); s == "" {
			body["detail"] = errorSentence(body)
		}
		writeJSON(w, status, body)
		return
	}
	writeJSON(w, status, map[string]any{"detail": detail})
}

// errorSentence is a structured error's words for a person: its hint, else
// its message, else its error code.
func errorSentence(body map[string]any) string {
	for _, key := range []string{"hint", "message", "error"} {
		if s, _ := body[key].(string); s != "" {
			return s
		}
	}
	return "Request failed."
}

// decodeJSON reads the request body into dst, 400 on malformed JSON.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	return readJSONBody(w, r, dst)
}

// askReady reports whether the ask-lifecycle deps are wired; 503 otherwise.
func (h *Hub) askReady(w http.ResponseWriter) bool {
	if h.ask == nil || h.ask.asks == nil || h.ask.askMany == nil || h.ask.delivery == nil || h.ask.reg == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "ask lifecycle not configured")
		return false
	}
	return true
}

// ----------------------------------------------------------------------------
// POST /ask
// ----------------------------------------------------------------------------

// AskRequest is the /ask body. Wire shape matches asks.py AskRequest.
type AskRequest struct {
	ReplyDelivery string `json:"reply_delivery,omitempty"` // pull callers retrieve replies over HTTP

	FromPeer string `json:"from_peer"`
	// ToPeer names the target. Leaving the key out (ToPeerOmitted) hands
	// the ask to the configured routing strategy; an empty or null to_peer
	// is a named ask to nobody and fails as an unknown peer.
	ToPeer        string           `json:"to_peer"`
	ToPeerOmitted bool             `json:"-"`
	Text          string           `json:"text"`
	Attachments   []map[string]any `json:"attachments,omitempty"`
	ReplyTo       *string          `json:"reply_to,omitempty"`
	BypassCircle  bool             `json:"bypass_circle,omitempty"`
	Circle        *string          `json:"circle,omitempty"`
	Question      map[string]any   `json:"question,omitempty"`
	// FallbackTo is where a targetless ask goes when the strategy cannot
	// choose or its pick is refused.
	FallbackTo string `json:"fallback_to,omitempty"`
	// Origin names the surface (and its message id) an ask from the human
	// was typed on, so the reply can thread there.
	Origin *AskOrigin `json:"origin,omitempty"`
	// InReplyTo is what this ask replies to: a message, inbox item, ask or
	// turn id. Stored and returned with the message, never resolved. Unlike
	// ReplyTo it closes nothing.
	InReplyTo string `json:"in_reply_to,omitempty"`
}

// AskOrigin is where the human typed an ask.
type AskOrigin struct {
	Surface string `json:"surface"`
	Ref     string `json:"ref,omitempty"`
}

// surface is the origin's surface; "" without an origin.
func (o *AskOrigin) surface() string {
	if o == nil {
		return ""
	}
	return o.Surface
}

// MarshalJSON leaves to_peer out of a targetless ask, so the request
// round-trips.
func (a AskRequest) MarshalJSON() ([]byte, error) {
	type plain AskRequest
	raw, err := json.Marshal(plain(a))
	if err != nil || !a.ToPeerOmitted {
		return raw, err
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		return nil, err
	}
	delete(keys, "to_peer")
	return json.Marshal(keys)
}

// UnmarshalJSON records whether to_peer was present at all: only an absent
// key makes an ask targetless. Presence follows the decoder's own key
// matching, so a request that decodes a target can never be targetless.
func (a *AskRequest) UnmarshalJSON(raw []byte) error {
	type plain AskRequest
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		return err
	}
	if err := json.Unmarshal(raw, (*plain)(a)); err != nil {
		return err
	}
	named, _, err := targetKey(keys, "to_peer")
	if err != nil {
		return err
	}
	a.ToPeerOmitted = !named && a.ToPeer == ""
	return nil
}

// targetKey reports whether a JSON object names its target field. present is
// true for any key encoding/json matches to field (it matches case-
// insensitively, so TO_PEER counts); null reports a JSON null there. A key
// that only looks like the field (toPeer, to-peer) is never decoded, so it
// is an error rather than a silent omission that would route the ask.
func targetKey(keys map[string]json.RawMessage, field string) (present, null bool, err error) {
	squash := strings.NewReplacer("_", "", "-", "")
	for key, value := range keys {
		switch {
		case strings.EqualFold(key, field):
			present = true
			null = null || string(bytes.TrimSpace(value)) == "null"
		case strings.EqualFold(squash.Replace(key), squash.Replace(field)):
			return false, false, fmt.Errorf("unrecognized key %q: the target field is %q", key, field)
		}
	}
	return present, null, nil
}

// AskResponse mirrors asks.py AskResponse. Routing is set only for targetless asks.
type AskResponse struct {
	CorrelationID string `json:"correlation_id"`
	// Answered is set when the human's ask was a reply that answered their
	// open ask instead (#734): "acked" or "answered", and CorrelationID is
	// that ask's.
	Answered string      `json:"answered,omitempty"`
	Error    *string     `json:"error,omitempty"`
	Routing  *AskRouting `json:"routing,omitempty"`
	// Inbox is set when the recipient is the human peer.
	Inbox *InboxReceipt `json:"inbox,omitempty"`
	// MessageID names the agent recipient's message record.
	MessageID string `json:"message_id,omitempty"`
	// Deferred is true when the ask was not delivered yet and waits: for the
	// target's next turn (a busy agent) or its reconnect (a human's send to
	// an agent with no live connection, #762 item 2). The ask is open.
	Deferred bool `json:"deferred,omitempty"`
}

// InboxReceipt is the human inbox's synchronous receipt: the stored item and
// the surfaces a push was started on. Per-surface outcomes are trace stages.
type InboxReceipt struct {
	ItemID   string   `json:"item_id"`
	Surfaces []string `json:"surfaces"`
}

func inboxReceipt(r *service.InboxReceipt) *InboxReceipt {
	if r == nil {
		return nil
	}
	surfaces := r.Surfaces
	if surfaces == nil {
		surfaces = []string{}
	}
	return &InboxReceipt{ItemID: r.ItemID, Surfaces: surfaces}
}

func (h *Hub) askOperationReady() error {
	if h.ask == nil || h.ask.asks == nil || h.ask.delivery == nil || h.ask.reg == nil {
		return routeErr(http.StatusServiceUnavailable, "ask lifecycle not configured")
	}
	return nil
}

// handleAsk opens a non-blocking ask: resolve+authorize via CheckAccess, register
// in the service.AskTracker (minting ask-<hex8> or reusing the
// caller-supplied cid), then deliver. On service.ErrQuiesced → 409; on a
// service.DeliveryInjectionError → close send_failed + 503 {injection_failed}; on a
// genuine TransportError → close send_failed + 503 (the peer is marked offline
// inside DeliverAsk). reply_to closes the referenced prior ask on success.
func (h *Hub) handleAsk(w http.ResponseWriter, r *http.Request) {
	if !h.askReady(w) {
		return
	}
	var req AskRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.ToPeer = h.localAddress(req.ToPeer) // read once, at the edge (#1468)
	result, err := h.openAsk(r.Context(), req)
	if err != nil {
		writeRouteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// openAsk is the typed ask operation shared by HTTP and MCP callers. Its
// ToPeer is an address its caller already read (localAddress, #1468).
func (h *Hub) openAsk(ctx context.Context, req AskRequest) (AskResponse, error) {
	if err := service.CheckMessage(req.Text, req.Question); err != nil {
		return AskResponse{}, err
	}
	if err := service.CheckInReplyTo(req.InReplyTo); err != nil {
		return AskResponse{}, routeErr(http.StatusUnprocessableEntity, err.Error())
	}
	if err := h.askOperationReady(); err != nil {
		return AskResponse{}, err
	}

	if req.ReplyDelivery != "" && req.ReplyDelivery != "push" && req.ReplyDelivery != "pull" {
		return AskResponse{}, routeErr(http.StatusUnprocessableEntity, "reply_delivery must be push or pull")
	}
	// Before any routing, so a reply to an agent on another machine answers
	// its ask as a reply to an agent here does.
	if answered, ok, err := h.replyAnswersAsk(ctx, req); ok || err != nil {
		return answered, err
	}
	if !req.ToPeerOmitted {
		// The owner's human lives on the home machine; from any other
		// machine an ask to the human goes there (rfcs/machines.md).
		// Only text goes across machines; an ask with a question,
		// attachments or a reply_to stays in this machine's inbox.
		if home := h.homeElsewhere(req.FromPeer, req.ToPeer); home != "" && req.Question == nil && len(req.Attachments) == 0 && req.ReplyTo == nil {
			if err := h.homeOnline(ctx, home); err != nil {
				return AskResponse{}, err
			}
			return h.openRemoteAsk(ctx, req, remoteHumanName, home)
		}
		// A peer on another machine by its id (an inbox item's sender).
		if m, peerID, ok := proto.ParseRemotePeerID(proto.PeerID(req.ToPeer)); ok && h.remote != nil {
			return h.openRemoteAsk(ctx, req, peerID, m)
		}
		name, machine, err := h.remoteAddress(ctx, req.ToPeer)
		if err == nil {
			return h.openRemoteAsk(ctx, req, name, machine)
		}
		if !errors.Is(err, errNotRemote) {
			return AskResponse{}, err
		}
	}
	closePrior := false
	if req.ReplyTo != nil {
		if prior, ok := h.ask.asks.Get(*req.ReplyTo); ok && (proto.IsRemotePeerID(prior.FromPeerID) || proto.IsRemotePeerID(prior.ToPeerID)) {
			return AskResponse{}, routeErr(http.StatusUnprocessableEntity, "a cross-machine ask cannot be closed by reply_to; ack it instead")
		}
		// A follow-up closes the thread it answers as a holder would: under
		// that ask's claim, held until the close, with ack's former-holder
		// check. An unknown or closed prior is left as it is.
		_, err := h.claimAsk(*req.ReplyTo, &req.FromPeer)
		switch {
		case err == nil:
			closePrior = true
			defer h.ask.asks.Release(*req.ReplyTo)
		case errors.Is(err, service.ErrAskNotFound), errors.Is(err, service.ErrAlreadyAnswered):
		default:
			return AskResponse{}, resolveClaimErr(*req.ReplyTo, err)
		}
	}
	res, err := h.resolveAsk(ctx, req)
	if err != nil {
		return AskResponse{}, err
	}
	cid, target, fromID, fromName := res.cid, res.target, res.fromID, res.fromName
	// addressed is how hints name the recipient: as the sender named it, or
	// as the strategy chose it.
	addressed := req.ToPeer
	if res.selection != nil {
		addressed = string(target.DisplayName)
	}
	// Planned shadow arms run whatever happens to delivery, so a quiesced,
	// dead or rejecting recipient is still scored, not mistaken for a
	// deliberate non-sample.
	defer h.runShadow(cid, res.decision, res.slot, target.PeerID, fromID)

	registered, err := h.ask.asks.Register(ctx, service.RegisterAskParams{
		CorrelationID:         cid,
		FromPeerID:            fromID,
		FromPeerName:          fromName,
		ToPeerID:              target.PeerID,
		ToPeerName:            target.DisplayName,
		Text:                  req.Text,
		ReplyTo:               req.ReplyTo,
		FromRepowireSessionID: h.sessionIDForPeer(ctx, string(fromID)),
		ToRepowireSessionID:   h.sessionIDForPeer(ctx, string(target.PeerID)),
		Question:              req.Question,
		Attachments:           req.Attachments,
		InReplyTo:             req.InReplyTo,
		ReplyDelivery:         req.ReplyDelivery,
	})
	if err != nil {
		if errors.Is(err, service.ErrQuiesced) {
			h.recordQuiesced(ctx, res)
			return AskResponse{}, routeErr(http.StatusConflict, map[string]any{
				"error": "peer_switching",
				"hint":  fmt.Sprintf("Peer %s is mid-switch; retry shortly.", addressed),
			})
		}
		// Unreachable today (Register only refuses with ErrQuiesced); kept so a
		// future Register error fails loud instead of being swallowed.
		return AskResponse{}, routeErr(http.StatusInternalServerError, err.Error())
	}
	cid = registered
	// Where the human wrote it: the ask's origin, else the surface alias it
	// was sent as ("dashboard"). Stored on both the inbox item and the
	// message copy; answers push back there (#740).
	surface := req.Origin.surface()
	if surface == "" {
		surface = service.HumanSurfaceAlias(req.FromPeer)
	}
	human, _ := h.inbox.Human()
	fromHuman := human != "" && fromID == human
	// The human's own ask is recorded before delivery, so an immediate answer
	// finds its thread anchor.
	if fromHuman {
		ref := ""
		if req.Origin != nil {
			ref = req.Origin.Ref
		}
		h.inbox.RecordOutbound(ctx, cid, target, req.Text, surface, ref, req.InReplyTo)
	}
	tracked, _ := h.ask.asks.Get(cid)
	created := map[string]any{"to_peer": req.ToPeer, "from_peer": req.FromPeer, "text": clipTraceText(req.Text)}
	if req.InReplyTo != "" {
		created["in_reply_to"] = req.InReplyTo
	}
	if fromHuman {
		// The human, whichever surface it wrote from (#740).
		created["from_peer"] = "human"
		if surface != "" {
			created["surface"] = surface
		}
	}
	if tracked != nil {
		created = h.wire.WithProvenance(ctx, created, tracked.FromPeerID, tracked.ToPeerID)
	}
	h.traceAsk(ctx, cid, "created", "", tracked, created)
	h.traceAsk(ctx, cid, "resolved_peer", "", tracked, nil)
	h.traceAsk(ctx, cid, "routed", "", tracked, nil)

	text := req.Text
	if res.selection != nil {
		text = routing.DeliveryNote(*res.selection, eligibleCount(res.decision)) + text
	}
	deliveryResult, err := h.ask.delivery.DeliverAsk(ctx, service.DeliverAskParams{
		FromPeer:      string(fromID),
		ToPeer:        string(target.PeerID),
		Text:          text,
		CorrelationID: cid,
		ReplyTo:       req.ReplyTo,
		BypassCircle:  true, // sender already authorized; deliver_ask bypasses re-gating (asks.py: bypass_circle=True)
		Circle:        req.Circle,
		Attachments:   req.Attachments,
		Question:      req.Question,
		InReplyTo:     req.InReplyTo,
		Surface:       surface,
		// Whatever surface the human sent from, the send waits for an agent
		// with no live connection rather than failing (#762 item 2).
		DeferUnreachable: fromHuman,
	})
	if err != nil {
		if errors.Is(err, service.ErrReceiptLost) {
			// First, whatever else went wrong with it: it may have been
			// delivered, so neither the answer nor the ledger calls it refused.
			// Recorded even if it was the caller hanging up that lost it.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditWriteTimeout)
			defer cancel()
			if _, closed := h.ask.asks.Close(ctx, cid, "send_failed"); closed { // not already answered
				h.traceAsk(ctx, cid, "websocket_sent", "", tracked, receiptLostDetail())
				h.traceSendFailed(ctx, tracked, "")
			}
			return AskResponse{}, routeErr(http.StatusServiceUnavailable, receiptLostHint(addressed))
		}
		if service.IsInboxFull(err) {
			// Backpressure, as writeNotifyError answers it: no session refused
			// the ask, and nothing was queued. The sender can retry.
			h.traceAsk(ctx, cid, "queue_failed", "fail", tracked, map[string]any{"error": err.Error()})
			_, _ = h.ask.asks.Close(ctx, cid, "send_failed")
			h.traceSendFailed(ctx, tracked, "")
			return AskResponse{}, routeErr(http.StatusTooManyRequests, map[string]any{
				"error":          "inbox_full",
				"hint":           fmt.Sprintf("The inbox of %s is full; nothing was queued. Retry later.", addressed),
				"correlation_id": cid,
			})
		}
		if di, ok := service.AsDeliveryInjection(err); ok {
			// Fail loud: hook reached, pane rejected. Record injection_failed and
			// 503; the socket is alive so the peer is NOT marked unreachable.
			h.ask.reg.AddEvent(ctx, "delivery_trace", map[string]any{
				"trace_id": cid, "kind": "ask", "stage": "injection_failed",
				"status": "fail", "detail": di.Detail, "hook_delivery": di.HookDelivery,
			})
			_, _ = h.ask.asks.Close(ctx, cid, "send_failed")
			recordDeliveryOutcome(ctx, h.deliveryTraces, cid, "ask", string(target.PeerID), string(fromID), "ws", di.HookDelivery)
			h.traceSendFailed(ctx, tracked, "")
			return AskResponse{}, routeErr(http.StatusServiceUnavailable, map[string]any{
				"error":          "injection_failed",
				"hint":           fmt.Sprintf("Ask injection failed for %s: %s", addressed, di.Error()),
				"correlation_id": cid,
			})
		}
		// Unknown target / circle violation surfaced by CheckAccess, or a genuine
		// no-connection TransportError. Either way the ask cannot stand: close it.
		_, _ = h.ask.asks.Close(ctx, cid, "send_failed")
		if errors.Is(err, service.ErrNotConnected) {
			h.traceAsk(ctx, cid, "no_connection", "fail", tracked, map[string]any{"error": err.Error()})
			h.traceSendFailed(ctx, tracked, "")
			return AskResponse{}, routeErr(http.StatusServiceUnavailable,
				fmt.Sprintf("Peer %s has no live connection.", addressed))
		}
		if errors.Is(err, service.ErrQueueUnavailable) {
			h.traceAsk(ctx, cid, "queue_failed", "fail", tracked, map[string]any{"error": err.Error()})
			h.traceSendFailed(ctx, tracked, "")
			return AskResponse{}, routeErr(http.StatusServiceUnavailable,
				fmt.Sprintf("Peer %s is busy and the ask could not be queued for it: %v", addressed, err))
		}
		h.traceAsk(ctx, cid, "route_failed", "fail", tracked, map[string]any{"error": err.Error()})
		h.traceSendFailed(ctx, tracked, "")
		return AskResponse{}, routeErr(http.StatusNotFound, err.Error())
	}
	recordDeliveryOutcome(ctx, h.deliveryTraces, cid, "ask", string(target.PeerID), string(fromID), deliveryResult.Transport, deliveryResult.HookDelivery)

	// reply_to: close the referenced prior ask now that the new one landed,
	// and record it, so the ledger tells it from an unanswered ask and a
	// copy of it still queued reads settled, not undelivered (#1438).
	if closePrior {
		if prior, ok := h.ask.asks.Close(ctx, *req.ReplyTo, "reply_to"); ok {
			h.traceAskClosed(ctx, prior, "reply_to", "")
		}
	}
	return AskResponse{CorrelationID: cid, Routing: routedSummary(res.selection, target), Inbox: inboxReceipt(deliveryResult.Inbox), MessageID: deliveryResult.MessageID, Deferred: deliveryResult.Transport == "deferred"}, nil
}

// resolveAskTarget resolves and authorizes an ask's target exactly as the
// explicit path always has, and records the declared target's resolution on
// decision. reason names the failure for the trace.
func (h *Hub) resolveAskTarget(ctx context.Context, req AskRequest, toPeer, declared string, decision *routing.Decision) (from, target *proto.Peer, reason string, err error) {
	// Resolve the target FIRST so the service.AskTracker entry is keyed on the canonical
	// peer_id (display names collide; PendingForPeer / reply routing are
	// peer_id-keyed). Mirrors AskService.open_ask resolving the peer before
	// register. An ambiguous name is a 409; an unknown one a 404.
	target, terr := h.ask.reg.GetPeerByName(toPeer, req.Circle)
	if terr != nil {
		declare(decision, declared, nil, routing.ResolutionAmbiguous)
		return nil, nil, routing.ResolutionAmbiguous, routeErr(http.StatusConflict, terr.Error())
	}
	if target == nil {
		declare(decision, declared, nil, routing.ResolutionUnknown)
		return nil, nil, routing.ResolutionUnknown, routeErr(http.StatusNotFound, "Unknown peer: "+toPeer)
	}
	if declared == toPeer {
		declare(decision, declared, target, routing.ResolutionResolved)
	} else if declared != "" {
		fallback, _ := h.ask.reg.GetPeerByName(declared, req.Circle)
		declare(decision, declared, fallback, routing.ResolutionResolved)
	}
	// Authorize the canonical target before registration. Delivery bypasses its
	// duplicate check below only because this shared seam has already enforced it.
	from, authorizedTarget, accessErr := h.ask.reg.CheckAccess(ctx, req.FromPeer, string(target.PeerID), req.BypassCircle, nil)
	if accessErr != nil {
		if err := h.notAddressableRouteErr(accessErr); err != nil {
			return from, nil, routing.AccessNotAddressable, err
		}
		return from, nil, "access_denied", routeErr(http.StatusForbidden, accessErr.Error())
	}
	target = authorizedTarget
	// Explicit gate before AskTracker.Register: a non-addressable target must
	// never leave a tracker entry or a queued delivery behind (409, not 403).
	if err := h.notAddressableRouteErr(proto.RequireAddressable(from, target)); err != nil {
		return from, nil, routing.AccessNotAddressable, err
	}
	// An unresolved sender is allowed for compatibility; preserve its supplied
	// identity in that case.
	fromID := proto.PeerID(req.FromPeer)
	if from != nil {
		fromID = from.PeerID
	}
	if fromID == target.PeerID {
		return from, nil, "self", routeErr(http.StatusUnprocessableEntity, "cannot ask the calling peer")
	}
	return from, target, "", nil
}

// ----------------------------------------------------------------------------
// POST /ack
// ----------------------------------------------------------------------------

// AckRequest mirrors asks.py AckRequest. from_peer is compat-only; reply routing
// uses the stored ask recipient.
type AckRequest struct {
	CorrelationID string           `json:"correlation_id"`
	Message       *string          `json:"message,omitempty"`
	Attachments   []map[string]any `json:"attachments,omitempty"`
	FromPeer      *string          `json:"from_peer,omitempty"`
}

type AckResponse struct {
	OK bool `json:"ok"`
	// Closed is set when the ack was the sender closing what it sent (#732):
	// "withdrawn" (its own ask) or "resolved" (its own notice to the human).
	Closed string `json:"closed,omitempty"`
}

type DeclineRequest struct {
	CorrelationID string  `json:"correlation_id"`
	Reason        string  `json:"reason"`
	FromPeer      *string `json:"from_peer,omitempty"`
}

// handleAck closes an ask. Bare ack → Close(ack), idempotent re-ack of a closed
// ask → 200. A structured-question ask delegates to /answer. ack-with-message
// delivers the reply to the ORIGINAL asker first (framed "[ack #cid from
// @<recipient>] <msg>") and only closes ack_with_msg on success: 410 if the ask
// is already closed (reply undeliverable), 503 if the reply can't be delivered
// (ask stays open for retry). Mirrors AskService.ack.
func (h *Hub) handleAck(w http.ResponseWriter, r *http.Request) {
	if !h.askReady(w) {
		return
	}
	var req AckRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	result, err := h.ackDirect(r.Context(), req)
	if err != nil {
		writeRouteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// ackDirect is the typed ack operation shared by HTTP and MCP callers.
func (h *Hub) ackDirect(ctx context.Context, req AckRequest) (AckResponse, error) {
	if err := service.CheckMessage(req.Message); err != nil {
		return AckResponse{}, err
	}
	if err := h.askOperationReady(); err != nil {
		return AckResponse{}, err
	}
	// The sender closing what it sent (#732, withdraw.go): its own ask, or its
	// own notice to the human. The holder's ack is unchanged.
	if caller := h.senderPeer(req.FromPeer); caller != nil {
		closed, handled, err := h.closeOwn(ctx, caller, req.CorrelationID, req.Message, req.Attachments)
		if err != nil {
			return AckResponse{}, err
		}
		if handled {
			return AckResponse{OK: true, Closed: closed}, nil
		}
	}

	existing, ok := h.ask.asks.Get(req.CorrelationID)
	if !ok {
		return AckResponse{}, routeErr(http.StatusNotFound, "No open ask with correlation_id: "+req.CorrelationID)
	}
	if err := h.mayResolve(existing, req.FromPeer); err != nil {
		return AckResponse{}, err
	}

	hasBody := (req.Message != nil && *req.Message != "") || len(req.Attachments) > 0

	// Structured question, still open → /answer is the canonical verb.
	if existing.Question != nil && !existing.Closed {
		outcome := "acknowledged"
		if hasBody {
			outcome = "answered"
		}
		if _, err := h.answerDirect(ctx, AnswerRequest{
			CorrelationID: req.CorrelationID,
			FromPeer:      req.FromPeer,
			Text:          req.Message,
			Outcome:       outcome,
			Attachments:   req.Attachments,
		}); err != nil {
			return AckResponse{}, err
		}
		return AckResponse{OK: true}, nil
	}

	// The human's message that became mail (the mail model's one-time
	// step): a reply still reaches them, on its thread.
	if existing.Closed && existing.CloseReason == service.CloseMail && hasBody {
		holder := string(existing.ToPeerID)
		body := ""
		if req.Message != nil {
			body = *req.Message
		}
		if !h.ask.delivery.PushClosedReply(ctx, existing, holder, existing.ReplyFrame("ack")+" "+body, body, req.Attachments) {
			return AckResponse{}, routeErr(http.StatusServiceUnavailable, "the reply to "+req.CorrelationID+" could not be delivered; it was kept")
		}
		return AckResponse{OK: true}, nil
	}

	// Already closed: a reply can no longer be delivered.
	if existing.Closed {
		if hasBody {
			return AckResponse{}, routeErr(http.StatusGone, fmt.Sprintf(
				"Ask %s is already closed; reply message was not delivered. "+
					"Send a new notify/ask instead.", req.CorrelationID))
		}
		// Idempotent bare re-ack.
		return AckResponse{OK: true}, nil
	}

	ask, err := h.claimAsk(req.CorrelationID, req.FromPeer)
	if errors.Is(err, service.ErrAlreadyAnswered) && !hasBody {
		return AckResponse{OK: true}, nil // closed meanwhile: idempotent bare re-ack
	}
	if err != nil {
		return AckResponse{}, resolveClaimErr(req.CorrelationID, err)
	}
	defer h.ask.asks.Release(req.CorrelationID)

	if hasBody {
		if err := h.deliverAskResolution(ctx, ask, "ack", "ack_with_msg", derefOr(req.Message, ""), req.Attachments); err != nil {
			return AckResponse{}, err
		}
		return AckResponse{OK: true}, nil
	}

	// Bare ack.
	if _, closed := h.ask.asks.Close(ctx, req.CorrelationID, "ack"); !closed {
		if err := h.heldOpen(req.CorrelationID); err != nil {
			return AckResponse{}, err
		}
	}
	h.recordAskClosed(ctx, ask, "ack", "", false, false)
	return AckResponse{OK: true}, nil
}

func (h *Hub) handleDecline(w http.ResponseWriter, r *http.Request) {
	if !h.askReady(w) {
		return
	}
	var req DeclineRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := h.declineDirect(r.Context(), req); err != nil {
		writeRouteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, AckResponse{OK: true})
}

func (h *Hub) declineDirect(ctx context.Context, req DeclineRequest) error {
	if err := service.CheckMessage(req.Reason); err != nil {
		return err
	}
	if err := h.askOperationReady(); err != nil {
		return err
	}
	if strings.TrimSpace(req.Reason) == "" {
		return routeErr(http.StatusUnprocessableEntity, "reason is required")
	}
	existing, ok := h.ask.asks.Get(req.CorrelationID)
	if !ok {
		return routeErr(http.StatusNotFound, "No open ask with correlation_id: "+req.CorrelationID)
	}
	if err := h.mayResolve(existing, req.FromPeer); err != nil {
		return err
	}
	if existing.Closed {
		return routeErr(http.StatusGone, fmt.Sprintf("Ask %s is already closed", req.CorrelationID))
	}
	ask, err := h.claimAsk(req.CorrelationID, req.FromPeer)
	if err != nil {
		return resolveClaimErr(req.CorrelationID, err)
	}
	defer h.ask.asks.Release(req.CorrelationID)
	return h.deliverAskResolution(ctx, ask, "declined", "declined", req.Reason, nil)
}

// claimAsk takes cid's Claim and checks, on the claimed snapshot, that the
// caller may resolve it. Nothing can move or close the ask through a holder
// path until the caller's deferred Release.
func (h *Hub) claimAsk(cid string, fromPeer *string) (*service.Ask, error) {
	ask, err := h.ask.asks.Claim(cid)
	if err != nil {
		return nil, err
	}
	if err := h.mayResolve(ask, fromPeer); err != nil {
		h.ask.asks.Release(cid)
		return nil, err
	}
	return ask, nil
}

// mayResolve lets only the ask's own recipient close a cross-machine ask:
// the source machine trusts that result as the target's. The local
// projection of an ask sent to another machine is settled only by that
// machine. A peer that delegated an ask on may no longer resolve it.
func (h *Hub) mayResolve(ask *service.Ask, fromPeer *string) error {
	if proto.IsRemotePeerID(ask.ToPeerID) {
		return heldElsewhereErr(ask)
	}
	if len(ask.Delegations) > 0 && fromPeer != nil {
		// A former holder the registry no longer knows is matched by the id
		// it names, so it cannot slip past as an unknown caller.
		id := proto.PeerID(*fromPeer)
		if p, _ := h.ask.reg.GetPeerByName(*fromPeer, nil); p != nil {
			id = p.PeerID
		}
		if id != ask.ToPeerID && ask.HeldBefore(id) {
			return routeErr(http.StatusConflict, map[string]any{
				"error":          "ask_delegated",
				"correlation_id": ask.CorrelationID,
				"holder":         string(ask.ToPeerName),
				"hint":           fmt.Sprintf("You delegated ask %s to @%s; it answers now.", ask.CorrelationID, ask.ToPeerName),
			})
		}
	}
	if !proto.IsRemotePeerID(ask.FromPeerID) {
		return nil
	}
	if fromPeer != nil {
		if p, _ := h.ask.reg.GetPeerByName(*fromPeer, nil); p != nil && p.PeerID == ask.ToPeerID {
			return nil
		}
	}
	return routeErr(http.StatusForbidden, "only the recipient may resolve a cross-machine ask")
}

// heldOpen explains a close the tracker refused: an ask still open was kept
// open by its durable result failing to commit.
func (h *Hub) heldOpen(cid string) error {
	if ask, ok := h.ask.asks.Get(cid); ok && !ask.Closed {
		return routeErr(http.StatusServiceUnavailable, "could not record the result; the ask stays open, retry")
	}
	return nil
}

// resolveClaimErr maps a refused Claim onto the route error; any other error
// (a mayResolve refusal) passes through.
func resolveClaimErr(cid string, err error) error {
	switch {
	case errors.Is(err, service.ErrAskResolving):
		return routeErr(http.StatusConflict, fmt.Sprintf("Ask %s is being resolved or handed on by another request; this one changed nothing.", cid))
	case errors.Is(err, service.ErrAlreadyAnswered):
		return routeErr(http.StatusGone, fmt.Sprintf("Ask %s is already closed; reply message was not delivered. Send a new notify/ask instead.", cid))
	case errors.Is(err, service.ErrAskNotFound):
		return routeErr(http.StatusNotFound, "No open ask with correlation_id: "+cid)
	default:
		return err
	}
}

// deliverAskResolution sends a reply (ack with a body, or a decline) to the
// asker and closes the ask. The caller holds the ask's Claim (claimAsk), so of
// two racing resolutions, or a resolution racing a delegation, exactly one
// gets here.
func (h *Hub) deliverAskResolution(ctx context.Context, ask *service.Ask, frameKind, closeReason, message string, attachments []map[string]any) error {
	threadText := message
	if frameKind == "declined" {
		threadText = "Declined: " + message
	}
	return h.deliverResolution(ctx, ask, string(ask.ToPeerID), ask.ReplyFrame(frameKind)+" "+message, threadText, closeReason, message, attachments)
}

// deliverResolution is deliverAskResolution with the sender and the framed
// text chosen by the caller: the holder for a reply, the operator for a
// cancel.
func (h *Hub) deliverResolution(ctx context.Context, ask *service.Ask, sender, framed, threadText, closeReason, message string, attachments []map[string]any, cancellation ...service.CancelAttribution) error {
	// A reply's files go to an asker on another machine before the close,
	// all or nothing (#1205).
	shipped, err := h.shipReplyAttachments(ctx, ask, attachments)
	if err != nil {
		return err
	}
	defer shipped()
	if ask.ReplyDelivery == "pull" {
		resolved, closed := h.ask.asks.Resolve(ctx, ask.CorrelationID, closeReason, &message, attachments, cancellation...)
		if !closed {
			if err := h.heldOpen(ask.CorrelationID); err != nil {
				return err
			}
		}
		// The asker's waiter left between the claim and the close, so the
		// ask went back to push: nobody will collect the reply, push it.
		if closed && resolved.ReplyDelivery != "pull" {
			delivered := h.ask.delivery.PushClosedReply(ctx, ask, sender, framed, threadText, attachments)
			h.recordAskClosed(ctx, ask, closeReason, message, delivered, len(attachments) > 0)
			return nil
		}
		h.recordPulledReply(ctx, ask, sender, threadText, attachments)
		h.recordAskClosed(ctx, ask, closeReason, message, true, len(attachments) > 0)
		return nil
	}

	res, err := h.ask.delivery.Notify(ctx, service.NotifyParams{
		FromPeer: sender, ToPeer: string(ask.FromPeerID), Text: framed,
		BypassCircle: true, Attachments: attachments,
		CorrelationID: ask.CorrelationID, ThreadText: threadText,
	})
	if err != nil {
		if errors.Is(err, service.ErrNotConnected) {
			return routeErr(http.StatusServiceUnavailable, fmt.Sprintf(
				"Reply delivery failed for %s: %s. Ask remains open; retry when the asker reconnects.", ask.FromPeerName, err))
		}
		_, _ = h.ask.asks.Close(ctx, ask.CorrelationID, closeReason, cancellation...)
		h.recordAskClosed(ctx, ask, closeReason, message, false, len(attachments) > 0)
		return nil
	}
	if !res.Delivered() && !res.Queued() {
		return routeErr(http.StatusServiceUnavailable, fmt.Sprintf(
			"Reply delivery failed for %s: %s. Ask remains open; retry when the asker reconnects.", ask.FromPeerName, res.Reason))
	}
	h.ask.asks.CaptureReply(ctx, ask.CorrelationID, message, attachments)
	_, _ = h.ask.asks.Close(ctx, ask.CorrelationID, closeReason, cancellation...)
	h.recordAskClosed(ctx, ask, closeReason, message, res.Delivered(), len(attachments) > 0)
	return nil
}

// recordPulledReply stores a pull-mode ask's reply for the asker
// (service.PeerDelivery.RecordReply).
func (h *Hub) recordPulledReply(ctx context.Context, ask *service.Ask, sender, text string, attachments []map[string]any) {
	_ = h.ask.delivery.RecordReply(ctx, ask, sender, text, attachments)
}

// ----------------------------------------------------------------------------
// POST /answer
// ----------------------------------------------------------------------------

// AnswerRequest mirrors asks.py AnswerRequest.
type AnswerRequest struct {
	CorrelationID string           `json:"correlation_id"`
	FromPeer      *string          `json:"from_peer,omitempty"`
	OptionID      *string          `json:"option_id,omitempty"`
	Text          *string          `json:"text,omitempty"`
	Outcome       string           `json:"outcome,omitempty"`
	Message       *string          `json:"message,omitempty"`
	Attachments   []map[string]any `json:"attachments,omitempty"`
	// Surface is where the human answered from ("dashboard", "ios", ...),
	// recorded with their answer as an inbox reply's surface is.
	Surface string `json:"surface,omitempty"`
}

type AnswerResponse struct {
	OK bool `json:"ok"`
}

// handleAnswer answers a structured-question ask: 404 unknown, 422 plain ask
// (use /ack) or invalid option, 410 already answered/closed. Records the typed
// answerDirect (resolving any blocking waiter), then best-effort notifies a
// human-readable form back to the asker.
func (h *Hub) handleAnswer(w http.ResponseWriter, r *http.Request) {
	if !h.askReady(w) {
		return
	}
	var req AnswerRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	if req.Surface != "" {
		ctx = withInboxSurface(ctx, req.Surface)
	}
	result, err := h.answerDirect(ctx, req)
	if err != nil {
		writeRouteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// answerDirect is the typed structured-answer operation shared by HTTP and MCP callers.
func (h *Hub) answerDirect(ctx context.Context, req AnswerRequest) (AnswerResponse, error) {
	if err := service.CheckMessage(req.Text, req.Message); err != nil {
		return AnswerResponse{}, err
	}
	if err := h.askOperationReady(); err != nil {
		return AnswerResponse{}, err
	}
	existing, ok := h.ask.asks.Get(req.CorrelationID)
	if !ok {
		return AnswerResponse{}, routeErr(http.StatusNotFound, "No open ask with correlation_id: "+req.CorrelationID)
	}
	if existing.Question == nil {
		return AnswerResponse{}, routeErr(http.StatusUnprocessableEntity, fmt.Sprintf(
			"Ask %s is not a structured question; use /ack.", req.CorrelationID))
	}
	if _, err := h.claimAsk(req.CorrelationID, req.FromPeer); err != nil {
		if errors.Is(err, service.ErrAlreadyAnswered) {
			return AnswerResponse{}, routeErr(http.StatusGone, fmt.Sprintf(
				"Ask %s is already answered/closed.", req.CorrelationID))
		}
		return AnswerResponse{}, resolveClaimErr(req.CorrelationID, err)
	}
	defer h.ask.asks.Release(req.CorrelationID)
	scope, _ := existing.Question["scope"].(string)
	h.screenAllowSession(ctx, &req, scope)
	outcome := req.Outcome
	if outcome == "" {
		outcome = "answered"
	}
	ans := service.Answer{
		Outcome:  outcome,
		OptionID: req.OptionID,
		Text:     req.Text,
		Message:  req.Message,
	}
	recorded, err := h.ask.asks.AnswerClaimed(ctx, req.CorrelationID, ans)
	if err != nil {
		if errors.Is(err, service.ErrAlreadyAnswered) {
			return AnswerResponse{}, routeErr(http.StatusGone, fmt.Sprintf(
				"Ask %s is already answered/closed.", req.CorrelationID))
		}
		if errors.Is(err, service.ErrAskNotFound) {
			return AnswerResponse{}, routeErr(http.StatusNotFound,
				"No open ask with correlation_id: "+req.CorrelationID)
		}
		// Validation error (e.g. unknown option_id, choice w/o option).
		return AnswerResponse{}, routeErr(http.StatusUnprocessableEntity, err.Error())
	}

	// Best-effort deliver a human-readable form back to the asker. tool_permission
	// answers carry no body (the decision is consumed by the requesting transport,
	// not pasted to the asker). pull delivery is already satisfied by the waiter.
	body := answerReplyText(recorded, ans)
	isToolPermission := false
	if scope, _ := recorded.Question["scope"].(string); scope == "tool_permission" {
		isToolPermission = true
	}
	delivered := false
	if isToolPermission || body == "" {
		delivered = true // nothing to push
	} else if recorded.ReplyDelivery == "pull" {
		delivered = true // the resolved waiter returns the recorded answer
		h.recordPulledReply(ctx, recorded, string(recorded.ToPeerID), body, req.Attachments)
	} else {
		framed := recorded.ReplyFrame("ack") + " " + body
		res, derr := h.ask.delivery.Notify(ctx, service.NotifyParams{
			FromPeer:      string(recorded.ToPeerID),
			ToPeer:        string(recorded.FromPeerID),
			Text:          framed,
			BypassCircle:  true,
			Attachments:   req.Attachments,
			CorrelationID: req.CorrelationID,
			ThreadText:    body,
		})
		// The answer is already recorded (first-answer-wins); a failed notify-back
		// is logged via the ack event, not surfaced as an error (the answer stands).
		delivered = derr == nil && res.Delivered()
	}
	h.recordAskClosed(ctx, recorded, "answered", body, delivered, len(req.Attachments) > 0)
	return AnswerResponse{OK: true}, nil
}

// answerReplyText resolves the human-readable reply body for an answer: explicit
// text wins, else the chosen option's title, else the message. Mirrors
// AskService._answer_reply_text.
func answerReplyText(ask *service.Ask, ans service.Answer) string {
	if ans.Text != nil && *ans.Text != "" {
		return *ans.Text
	}
	if ans.OptionID != nil && *ans.OptionID != "" && ask.Question != nil {
		if opts, ok := ask.Question["options"].([]any); ok {
			for _, o := range opts {
				if m, ok := o.(map[string]any); ok {
					if id, _ := m["id"].(string); id == *ans.OptionID {
						if title, _ := m["title"].(string); title != "" {
							return title
						}
						return *ans.OptionID
					}
				}
			}
		}
		return *ans.OptionID
	}
	if ans.Message != nil {
		return *ans.Message
	}
	return ""
}

// ----------------------------------------------------------------------------
// POST /query — legacy blocking RPC, ask-based shim (parity default).
// ----------------------------------------------------------------------------

// QueryRequest mirrors messages.py QueryRequest.
type QueryRequest struct {
	FromPeer     *string  `json:"from_peer,omitempty"`
	ToPeer       string   `json:"to_peer"`
	Text         string   `json:"text"`
	Timeout      *float64 `json:"timeout,omitempty"`
	BypassCircle bool     `json:"bypass_circle,omitempty"`
	Circle       *string  `json:"circle,omitempty"`
}

// QueryResponse mirrors messages.py QueryResponse.
type QueryResponse struct {
	Text   *string `json:"text,omitempty"`
	Error  *string `json:"error,omitempty"`
	Status *string `json:"status,omitempty"`
}

// handleQuery is the blocking RPC compat shim: pre-check the target's status
// (BUSY/OFFLINE/unknown short-circuit to {error,status}), then register a
// BLOCKING text-question ask (scope mesh_ask, default_answer outcome=timed_out)
// and WaitForAnswer up to the timeout. Maps outcome → {text|error}. Mirrors
// messages.py query_peer.
func (h *Hub) handleQuery(w http.ResponseWriter, r *http.Request) {
	if !h.askReady(w) {
		return
	}
	var req QueryRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if writeTextTooLong(w, service.CheckMessage(req.Text)) {
		return
	}
	ctx := r.Context()

	fromPeer := "cli"
	if req.FromPeer != nil && *req.FromPeer != "" {
		fromPeer = *req.FromPeer
	}
	// CLI requests (no explicit from_peer) auto-bypass circles.
	bypass := req.BypassCircle || req.FromPeer == nil
	cid, decision := h.beginDecision(ctx, askAttempt{
		surface: routing.SurfaceQuery, fromPeer: fromPeer, circle: req.Circle, bypass: bypass, text: req.Text, question: true,
	}, false)

	target, err := h.ask.reg.GetPeerByName(req.ToPeer, req.Circle)
	if err != nil {
		declare(decision, req.ToPeer, nil, routing.ResolutionAmbiguous)
		h.recordRouteFailure(ctx, cid, decision, proto.PeerID(fromPeer), routing.ResolutionAmbiguous, err)
		writeJSON(w, http.StatusOK, QueryResponse{Error: strPtr(err.Error())})
		return
	}
	if target == nil {
		declare(decision, req.ToPeer, nil, routing.ResolutionUnknown)
		h.recordRouteFailure(ctx, cid, decision, proto.PeerID(fromPeer), routing.ResolutionUnknown, nil)
		writeJSON(w, http.StatusOK, QueryResponse{Error: strPtr("Unknown peer: " + req.ToPeer)})
		return
	}
	declare(decision, req.ToPeer, target, routing.ResolutionResolved)
	switch target.Status {
	case proto.StatusBusy, proto.StatusOffline:
		h.recordRouteFailure(ctx, cid, decision, proto.PeerID(fromPeer), string(target.Status), nil)
	}
	switch target.Status {
	case proto.StatusBusy:
		writeJSON(w, http.StatusOK, QueryResponse{
			Error:  strPtr(fmt.Sprintf("Peer '%s' is busy", req.ToPeer)),
			Status: strPtr(string(proto.StatusBusy)),
		})
		return
	case proto.StatusOffline:
		writeJSON(w, http.StatusOK, QueryResponse{
			Error:  strPtr(fmt.Sprintf("Peer '%s' is offline", req.ToPeer)),
			Status: strPtr(string(proto.StatusOffline)),
		})
		return
	}

	timeout := defaultQueryTimeout
	if req.Timeout != nil && *req.Timeout > 0 {
		timeout = time.Duration(*req.Timeout * float64(time.Second))
	}

	var fromIDPtr *string
	if from, ferr := h.ask.reg.GetPeerByName(fromPeer, &target.Circle); ferr == nil && from != nil {
		s := string(from.PeerID)
		fromIDPtr = &s
		h.rebaseSender(decision, from, bypass)
	}
	h.ask.reg.AddEvent(ctx, "query", map[string]any{
		"from": fromPeer, "to": req.ToPeer, "text": req.Text,
		"from_peer_id": fromIDPtr, "to_peer_id": string(target.PeerID), "status": "pending",
	})

	timeoutMsg := "Timeout waiting for " + req.ToPeer
	question := map[string]any{
		"kind":            "text",
		"prompt":          req.Text,
		"blocking":        true,
		"timeout_seconds": timeout.Seconds(),
		"scope":           "mesh_ask",
		"metadata":        map[string]any{"compat": "query"},
		"default_answer":  map[string]any{"outcome": "timed_out", "message": timeoutMsg},
	}

	h.recordDecision(ctx, cid, decision, target, proto.PeerID(fromPeer))
	cid, err = h.ask.asks.Register(ctx, service.RegisterAskParams{
		CorrelationID: cid,
		FromPeerID:    proto.PeerID(fromPeer),
		FromPeerName:  proto.DisplayName(fromPeer),
		ToPeerID:      target.PeerID,
		ToPeerName:    target.DisplayName,
		Text:          req.Text,
		Question:      question,
		SkipHistory:   true, // legacy /query keys FromPeerID by display name and writes no "created" stage
	})
	if err != nil {
		if errors.Is(err, service.ErrQuiesced) {
			writeJSON(w, http.StatusOK, QueryResponse{
				Error: strPtr(fmt.Sprintf("Peer %s is mid-switch; retry shortly.", req.ToPeer)),
			})
			return
		}
		writeJSON(w, http.StatusOK, QueryResponse{Error: strPtr(err.Error())})
		return
	}

	if _, derr := h.ask.delivery.DeliverAsk(ctx, service.DeliverAskParams{
		FromPeer:      fromPeer,
		ToPeer:        string(target.PeerID),
		Text:          req.Text,
		CorrelationID: cid,
		BypassCircle:  bypass,
		Circle:        req.Circle,
		Question:      question,
	}); derr != nil {
		_, _ = h.ask.asks.Close(ctx, cid, "send_failed")
		writeJSON(w, http.StatusOK, QueryResponse{Error: strPtr(derr.Error())})
		return
	}

	defaultAns := service.Answer{Outcome: "timed_out", Message: &timeoutMsg}
	ans, werr := h.ask.asks.WaitForAnswer(ctx, cid, timeout, &defaultAns)
	if werr != nil {
		writeJSON(w, http.StatusOK, QueryResponse{Error: strPtr(werr.Error())})
		return
	}
	switch ans.Outcome {
	case "timed_out":
		writeJSON(w, http.StatusOK, QueryResponse{Error: strPtr(timeoutMsg)})
	case "cancelled":
		writeJSON(w, http.StatusOK, QueryResponse{Error: strPtr(derefOr(ans.Message, "Query cancelled"))})
	default:
		text := ""
		if ans.Text != nil {
			text = *ans.Text
		} else if ans.Message != nil {
			text = *ans.Message
		} else if ans.OptionID != nil {
			text = *ans.OptionID
		}
		writeJSON(w, http.StatusOK, QueryResponse{Text: strPtr(text)})
	}
}

// ----------------------------------------------------------------------------
// POST /ask-many + GET /ask-many/{parent_id}
// ----------------------------------------------------------------------------

type AskManyRequest struct {
	FromPeer       string   `json:"from_peer"`
	ToPeers        []string `json:"to_peers"`
	Text           string   `json:"text"`
	Circle         *string  `json:"circle,omitempty"`
	BypassCircle   bool     `json:"bypass_circle,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
}

type AskManyChildResponse struct {
	Peer          string  `json:"peer"`
	CorrelationID *string `json:"correlation_id"`
	Delivered     bool    `json:"delivered"`
	// Deferred: the ask waits for its peer (queued), not yet delivered.
	Deferred bool    `json:"deferred,omitempty"`
	Error    *string `json:"error"`
}

type AskManyResponse struct {
	ParentID string                 `json:"parent_id"`
	Children []AskManyChildResponse `json:"children"`
}

func (h *Hub) handleAskMany(w http.ResponseWriter, r *http.Request) {
	if !h.askReady(w) {
		return
	}
	var req AskManyRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	out, err := h.openAskMany(r.Context(), req)
	if err != nil {
		writeRouteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// openAskMany is the typed fan-out operation shared by HTTP and MCP callers.
// notAddressableRouteErr maps proto.NotAddressableError to the 409
// peer_not_addressable body, carrying the parent peer when it is registered so
// the caller can reroute by hand. nil for any other error.
func (h *Hub) notAddressableRouteErr(err error) error {
	var na *proto.NotAddressableError
	if !errors.As(err, &na) {
		return nil
	}
	body := map[string]any{
		"error": "peer_not_addressable", "peer_id": na.PeerID, "display_name": na.DisplayName,
		"reason": na.Reason, "parent_peer_id": nil,
		"hint": "This peer cannot receive direct input (for example a Codex multi-agent sub-agent thread). Send to its parent or another addressable peer; nothing was queued.",
	}
	if h.reg != nil && na.ParentRuntimeID != "" {
		if parent := h.reg.ParentPeer(&proto.Peer{PeerID: na.PeerID, Provenance: proto.Provenance{ParentRuntimeID: na.ParentRuntimeID}}); parent != nil {
			body["parent_peer_id"] = parent.PeerID
		}
	}
	return routeErr(http.StatusConflict, body)
}

func (h *Hub) openAskMany(ctx context.Context, req AskManyRequest) (AskManyResponse, error) {
	if err := service.CheckMessage(req.Text); err != nil {
		return AskManyResponse{}, err
	}
	if err := h.askOperationReady(); err != nil {
		return AskManyResponse{}, err
	}
	if len(req.ToPeers) == 0 {
		return AskManyResponse{}, routeErr(http.StatusUnprocessableEntity, "to_peers must not be empty")
	}
	if len(req.ToPeers) > service.MaxAskManyPeers {
		return AskManyResponse{}, routeErr(http.StatusUnprocessableEntity,
			fmt.Sprintf("to_peers exceeds the %d-peer limit", service.MaxAskManyPeers))
	}
	parent := h.ask.askMany.Create(req.FromPeer, req.Text, req.TimeoutSeconds)
	out := AskManyResponse{ParentID: parent.ParentID}
	seenNames := map[string]struct{}{}
	seenPeerIDs := map[proto.PeerID]struct{}{}

	for _, toPeer := range req.ToPeers {
		if _, ok := seenNames[toPeer]; ok {
			continue
		}
		seenNames[toPeer] = struct{}{}

		cid, decision := h.beginDecision(ctx, askAttempt{
			surface: routing.SurfaceAskMany, fromPeer: req.FromPeer, circle: req.Circle,
			bypass: req.BypassCircle, text: req.Text, parentID: &parent.ParentID,
		}, false)
		target, terr := h.ask.reg.GetPeerByName(toPeer, req.Circle)
		if terr != nil || target == nil {
			msg := "peer not found: " + toPeer
			resolution := routing.ResolutionUnknown
			if terr != nil {
				msg = terr.Error()
				resolution = routing.ResolutionAmbiguous
			}
			declare(decision, toPeer, nil, resolution)
			h.recordRouteFailure(ctx, cid, decision, proto.PeerID(req.FromPeer), resolution, errors.New(msg))
			h.ask.askMany.AddChild(parent.ParentID, service.AskManyChild{PeerName: toPeer, DeliveryError: &msg})
			out.Children = append(out.Children, AskManyChildResponse{Peer: toPeer, Error: &msg})
			continue
		}
		if _, ok := seenPeerIDs[target.PeerID]; ok {
			continue
		}
		seenPeerIDs[target.PeerID] = struct{}{}

		fromID := proto.PeerID(req.FromPeer)
		fromName := proto.DisplayName(req.FromPeer)
		if from, ferr := h.ask.reg.GetPeerByName(req.FromPeer, &target.Circle); ferr == nil && from != nil {
			fromID = from.PeerID
			fromName = from.DisplayName
			h.rebaseSender(decision, from, req.BypassCircle)
		}
		declare(decision, toPeer, target, routing.ResolutionResolved)
		if fromID == target.PeerID {
			msg := "cannot ask the calling peer"
			h.recordRouteFailure(ctx, cid, decision, fromID, "self", nil)
			h.ask.askMany.AddChild(parent.ParentID, service.AskManyChild{PeerName: string(target.DisplayName), PeerID: strPtr(string(target.PeerID)), DeliveryError: &msg})
			out.Children = append(out.Children, AskManyChildResponse{Peer: string(target.DisplayName), Error: &msg})
			continue
		}
		h.recordDecision(ctx, cid, decision, target, fromID)
		cid, err := h.ask.asks.Register(ctx, service.RegisterAskParams{
			CorrelationID: cid,
			FromPeerID:    fromID,
			FromPeerName:  fromName,
			ToPeerID:      target.PeerID,
			ToPeerName:    target.DisplayName,
			Text:          req.Text,
			ParentID:      &parent.ParentID,
			SkipHistory:   true, // children write no "created" stage
		})
		if err != nil {
			msg := err.Error()
			h.ask.askMany.AddChild(parent.ParentID, service.AskManyChild{
				PeerName: string(target.DisplayName), PeerID: strPtr(string(target.PeerID)), DeliveryError: &msg,
			})
			out.Children = append(out.Children, AskManyChildResponse{Peer: string(target.DisplayName), Error: &msg})
			continue
		}

		delivered, deferred := true, false
		var errText *string
		if res, err := h.ask.delivery.DeliverAsk(ctx, service.DeliverAskParams{
			FromPeer:      string(fromID),
			ToPeer:        string(target.PeerID),
			Text:          req.Text,
			CorrelationID: cid,
			BypassCircle:  req.BypassCircle,
			Circle:        req.Circle,
		}); err != nil {
			_, _ = h.ask.asks.Close(ctx, cid, "send_failed")
			msg := err.Error()
			errText = &msg
			delivered = false
		} else if res.Transport == "deferred" {
			// Waiting (an agy peer's inbox, a peer away): not yet delivered.
			delivered, deferred = false, true
		}
		h.ask.askMany.AddChild(parent.ParentID, service.AskManyChild{
			PeerName:      string(target.DisplayName),
			CorrelationID: &cid,
			PeerID:        strPtr(string(target.PeerID)),
			DeliveryError: errText,
		})
		out.Children = append(out.Children, AskManyChildResponse{
			Peer: string(target.DisplayName), CorrelationID: &cid, Delivered: delivered, Deferred: deferred, Error: errText,
		})
	}
	return out, nil
}

func (h *Hub) handleAskManyResult(w http.ResponseWriter, r *http.Request) {
	if !h.askReady(w) {
		return
	}
	parentID := r.PathValue("parent_id")
	if parentID == "" || strings.Contains(parentID, "/") {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	out, err := h.askManyResult(r.Context(), parentID)
	if err != nil {
		writeRouteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// askManyResult returns the typed fan-out status for HTTP and MCP callers.
func (h *Hub) askManyResult(ctx context.Context, parentID string) (map[string]any, error) {
	if err := h.askOperationReady(); err != nil {
		return nil, err
	}
	if parentID == "" || strings.Contains(parentID, "/") {
		return nil, routeErr(http.StatusNotFound, "not found")
	}
	out, ok := h.ask.askMany.Status(ctx, parentID, time.Time{})
	if !ok {
		return nil, routeErr(http.StatusNotFound, "ask-many "+parentID+" not found")
	}
	return out, nil
}

// ----------------------------------------------------------------------------
// GET /asks/pending — the Stop-hook reminder source.
// ----------------------------------------------------------------------------

// PendingAsk mirrors asks.py PendingAsk.
type PendingAsk struct {
	CorrelationID string           `json:"correlation_id"`
	FromPeer      string           `json:"from_peer"`
	ToPeer        string           `json:"to_peer"`
	Text          string           `json:"text"`
	CreatedAt     string           `json:"created_at"`
	Direction     string           `json:"direction"`
	Delegations   []DelegationView `json:"delegations,omitempty"`
	// MessageID is the holder's message for an inbound ask, the id its
	// reply hint names.
	MessageID string `json:"message_id,omitempty"`
	// With include=answered only: open, answered (acked, answered or replied to, with or
	// without words) or closed (declined, cancelled, expired, not delivered),
	// and for a closed ask its close reason, who held it and the start of
	// the reply.
	Status       string `json:"status,omitempty"`
	CloseReason  string `json:"close_reason,omitempty"`
	Responder    string `json:"responder,omitempty"`
	ReplyPreview string `json:"reply_preview,omitempty"`
}

// replyPreviewRunes is how much of a reply include=answered shows; wait
// returns all of it.
const replyPreviewRunes = 200

// remindsHolder reports whether an open inbound ask is one its holder is
// reminded of, and counted as owed: never the human's mail, otherwise
// service.RemindsHolder.
func (h *Hub) remindsHolder(ask *service.Ask) bool {
	return !h.sentByHuman(ask) && service.RemindsHolder(ask)
}

// sentByHuman reports whether ask came from the human, here or on the
// owner's home machine.
func (h *Hub) sentByHuman(ask *service.Ask) bool {
	if (convLookup{h: h}).IsHuman(string(ask.FromPeerID)) {
		return true
	}
	name, _, _ := strings.Cut(string(ask.FromPeerName), "@")
	return proto.IsRemotePeerID(ask.FromPeerID) && name == remoteHumanName
}

// DelegationView is one hop of an ask's delegation chain on the wire.
type DelegationView struct {
	From string `json:"from"`
	To   string `json:"to"`
	Note string `json:"note,omitempty"`
	At   string `json:"at"`
}

func delegationViews(hops []service.Delegation) []DelegationView {
	if len(hops) == 0 {
		return nil
	}
	out := make([]DelegationView, 0, len(hops))
	for _, hop := range hops {
		out = append(out, DelegationView{From: string(hop.FromName), To: string(hop.ToName), Note: hop.Note, At: hop.At.Format(time.RFC3339Nano)})
	}
	return out
}

// PendingAsksResponse mirrors asks.py PendingAsksResponse.
type PendingAsksResponse struct {
	Asks []PendingAsk `json:"asks"`
	// Truncated says include=answered's limit left threads out.
	Truncated bool `json:"truncated,omitempty"`
}

// handlePendingAsks returns open asks for a peer (newest first): inbound,
// only the structured questions it holds; outbound, every open ask it sent. Lookup is by
// exactly one of pane_id or peer_id (400 otherwise); 404 if the peer is unknown.
// direction ∈ {inbound(default),outbound,both}. Mirrors asks.py pending_asks.
func (h *Hub) handlePendingAsks(w http.ResponseWriter, r *http.Request) {
	if !h.askReady(w) {
		return
	}
	q := r.URL.Query()
	paneID := q.Get("pane_id")
	peerID := q.Get("peer_id")
	direction := q.Get("direction")
	if direction == "" {
		direction = "inbound"
	}

	if paneID == "" && peerID == "" {
		writeJSONError(w, http.StatusBadRequest, "Must provide pane_id or peer_id")
		return
	}
	if paneID != "" && peerID != "" {
		writeJSONError(w, http.StatusBadRequest, "Provide only one of pane_id or peer_id")
		return
	}
	switch direction {
	case "inbound", "outbound", "both":
	default:
		writeJSONError(w, http.StatusBadRequest, "direction must be one of: inbound, outbound, both")
		return
	}
	// include=answered (#1114) adds the asker's closed asks, bounded: open
	// ones first, then closed, each newest first, up to limit. Without it the
	// response is as it was, limit and all.
	answered := q.Get("include") == "answered"
	if answered && direction != "outbound" {
		writeJSONError(w, http.StatusBadRequest, "include=answered lists an asker's threads: direction must be outbound")
		return
	}

	var resolved proto.PeerID
	if paneID != "" {
		p, ok := h.ask.reg.GetPeerByPane(proto.PaneOf(q.Get("tmux_socket"), paneID))
		if !ok {
			writeJSONError(w, http.StatusNotFound, "No peer for pane: "+paneID)
			return
		}
		resolved = p.PeerID
	} else {
		p, ok := h.ask.reg.GetPeer(proto.PeerID(peerID))
		if !ok {
			// HTTP callers may open asks without registering a live peer.
			// They can retrieve their outbound asks using the same identity.
			if direction != "outbound" {
				writeJSONError(w, http.StatusNotFound, "No peer with id: "+peerID)
				return
			}
			resolved = proto.PeerID(peerID)
		} else {
			resolved = p.PeerID
		}
	}
	// The asker's own hooks are the request that repairs its cross-machine
	// asks, whichever direction this call lists.
	h.reconcileRemote(r.Context(), resolved)

	// maxResults<0 → uncapped, matching the Python default (no cap on the poll).
	pending, err := h.ask.asks.PendingForPeer(r.Context(), resolved, -1, direction)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	out := PendingAsksResponse{Asks: make([]PendingAsk, 0, len(pending))}
	for _, ask := range pending {
		dir := "outbound"
		if ask.ToPeerID == resolved {
			dir = "inbound"
		}
		if dir == "inbound" && !h.remindsHolder(ask) {
			// Mail is not a reminder: it reached the recipient's context once
			// (live, or from the queue). See service.RemindsHolder.
			continue
		}
		row := PendingAsk{
			CorrelationID: ask.CorrelationID,
			FromPeer:      string(ask.FromPeerName),
			ToPeer:        string(ask.ToPeerName),
			Text:          ask.Text,
			CreatedAt:     ask.CreatedAt.Format(time.RFC3339Nano),
			Direction:     dir,
			Delegations:   delegationViews(ask.Delegations),
		}
		if dir == "inbound" && h.messages != nil {
			row.MessageID, _ = h.messages.AskMessageID(r.Context(), string(resolved), ask.CorrelationID)
		}
		if answered {
			row.Status = "open"
		}
		out.Asks = append(out.Asks, row)
	}
	if answered {
		for _, ask := range h.ask.asks.ClosedFromPeer(r.Context(), resolved) {
			out.Asks = append(out.Asks, closedThread(ask))
		}
		limit := pageLimit(queryLimit(q, askThreadsDefault), askThreadsDefault, pageMax)
		if len(out.Asks) > limit {
			out.Asks, out.Truncated = out.Asks[:limit], true
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// askThreadsDefault is include=answered's limit when the request names none.
const askThreadsDefault = 50

// closedThread is a closed outbound ask as include=answered lists it.
func closedThread(ask *service.Ask) PendingAsk {
	row := PendingAsk{
		CorrelationID: ask.CorrelationID, FromPeer: string(ask.FromPeerName), ToPeer: string(ask.ToPeerName),
		Text: ask.Text, CreatedAt: ask.CreatedAt.Format(time.RFC3339Nano), Direction: "outbound",
		Delegations: delegationViews(ask.Delegations), Status: "closed", CloseReason: ask.CloseReason,
		Responder: string(ask.ToPeerName),
	}
	reply := ""
	if ask.ReplyText != nil {
		reply = *ask.ReplyText
	} else if ask.Answer != nil && ask.Answer.Text != nil {
		reply = *ask.Answer.Text
	}
	switch ask.CloseReason {
	case "ack", "ack_with_msg", "answered", "reply_to":
		row.Status = "answered"
	}
	if runes := []rune(reply); len(runes) > replyPreviewRunes {
		reply = string(runes[:replyPreviewRunes]) + "…"
	}
	row.ReplyPreview = reply
	return row
}

// ----------------------------------------------------------------------------
// /asks/{correlation_id}/wait
// ----------------------------------------------------------------------------

// AskWaitRequest mirrors asks.py AskWaitRequest.
type AskWaitRequest struct {
	PeerID         string   `json:"peer_id"`
	TimeoutSeconds *float64 `json:"timeout_seconds,omitempty"`
}

// AskWaitResponse mirrors asks.py AskWaitResponse.
type AskWaitResponse struct {
	CorrelationID string           `json:"correlation_id"`
	Status        string           `json:"status"` // "resolved" | "pending"
	Reply         *string          `json:"reply,omitempty"`
	Outcome       *string          `json:"outcome,omitempty"`
	OptionID      *string          `json:"option_id,omitempty"`
	Message       *string          `json:"message,omitempty"`
	CloseReason   *string          `json:"close_reason,omitempty"`
	Responder     *string          `json:"responder,omitempty"`
	Attachments   []map[string]any `json:"attachments,omitempty"`
	Delegations   []DelegationView `json:"delegations,omitempty"`
	// Undelivered, on a pending ask, is how its holder's queued copy left
	// the queue without reaching it: expired, lost (given up after its
	// replays) or dropped (the queue was full, or its holder cannot take
	// input). The ask stays open (#1470).
	Undelivered string `json:"undelivered,omitempty"`
}

// undeliveredWarning is the message a pending wait carries for an ask whose
// holder's copy never reached it.
func undeliveredWarning(reason string) string {
	why := map[string]string{
		state.QueueExpired: "it expired in the queue",
		state.QueueLost:    "it was given up after " + strconv.Itoa(state.MaxReplayAttempts) + " replays",
		state.QueueDropped: "it was dropped from the agent's queue: full, or the agent cannot take input",
	}[reason]
	if why == "" {
		why = reason
	}
	return "Not delivered: the agent's copy never reached it (" + why + "). The ask stays open: the agent may still have it another way, and a late reply arrives as mail."
}

// handleAskWait blocks (bounded) until the ask resolves; pending on timeout. Only
// the original asker may wait (waiting flips the ask to pull delivery): 404 if
// the ask is unknown, 403 if peer_id is neither the asker's id nor name. Clamps
// the wait to askWaitMaxSeconds. Mirrors asks.py wait_on_ask.
func (h *Hub) handleAskWait(w http.ResponseWriter, r *http.Request) {
	if !h.askReady(w) {
		return
	}
	var req AskWaitRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.TimeoutSeconds != nil && *req.TimeoutSeconds > askWaitMaxSeconds.Seconds() {
		clamped := askWaitMaxSeconds.Seconds()
		req.TimeoutSeconds = &clamped
	}
	result, err := h.waitOnAck(r.Context(), r.PathValue("correlation_id"), req)
	if err != nil {
		writeRouteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// waitOnAck blocks for a tracked ask using the same bounded pull-delivery
// semantics as the HTTP endpoint.
func (h *Hub) waitOnAck(ctx context.Context, cid string, req AskWaitRequest) (AskWaitResponse, error) {
	if err := h.askOperationReady(); err != nil {
		return AskWaitResponse{}, err
	}
	timeout := askWaitDefaultSeconds
	if req.TimeoutSeconds != nil {
		timeout = time.Duration(*req.TimeoutSeconds * float64(time.Second))
	}
	if timeout < 0 {
		timeout = 0
	}
	// A cross-machine ask is answered from its durable row, which outlives
	// the tracker projection.
	if h.remote != nil {
		if row, err := h.store.GetOutbound(ctx, cid); err == nil {
			return h.waitRemote(ctx, row, req.PeerID, timeout)
		}
	}
	existing, ok := h.ask.asks.Get(cid)
	if !ok {
		return AskWaitResponse{}, routeErr(http.StatusNotFound, "No ask with correlation_id: "+cid)
	}
	if req.PeerID != string(existing.FromPeerID) && req.PeerID != string(existing.FromPeerName) {
		return AskWaitResponse{}, routeErr(http.StatusForbidden, map[string]any{
			"error":          "not_the_asker",
			"correlation_id": cid,
			"asker":          string(existing.FromPeerName),
		})
	}

	ask, err := h.ask.asks.WaitForResolution(ctx, cid, timeout, true)
	if err != nil {
		if errors.Is(err, service.ErrAskNotFound) {
			return AskWaitResponse{}, routeErr(http.StatusNotFound, "No ask with correlation_id: "+cid)
		}
		return AskWaitResponse{}, routeErr(http.StatusInternalServerError, err.Error())
	}
	if ask == nil {
		resp := AskWaitResponse{CorrelationID: cid, Status: "pending"}
		if current, ok := h.ask.asks.Get(cid); ok {
			resp.Delegations = delegationViews(current.Delegations)
		}
		if reason := h.ask.asks.UndeliveredReason(cid); reason != "" {
			resp.Undelivered, resp.Message = reason, strPtr(undeliveredWarning(reason))
		}
		return resp, nil
	}

	resp := AskWaitResponse{
		CorrelationID: cid,
		Status:        "resolved",
		CloseReason:   strPtr(ask.CloseReason),
		Responder:     strPtr(string(ask.ToPeerName)),
		Attachments:   ask.ReplyAttachments,
		Delegations:   delegationViews(ask.Delegations),
	}
	// reply: prefer the captured reply_text, else the answer text.
	if ask.ReplyText != nil {
		resp.Reply = ask.ReplyText
	} else if ask.Answer != nil {
		resp.Reply = ask.Answer.Text
	}
	if ask.Answer != nil {
		resp.Outcome = strPtr(ask.Answer.Outcome)
		resp.OptionID = ask.Answer.OptionID
		resp.Message = ask.Answer.Message
	}
	return resp, nil
}

// ----------------------------------------------------------------------------
// shared helpers
// ----------------------------------------------------------------------------

// emitAckEvent records the "ack" journal event with the truthful delivered flag,
// mirroring AskService._emit_ack_event. The from/to are swapped relative to the
// ask (the acker is the ask recipient replying to the original asker).
func (h *Hub) emitAckEvent(ctx context.Context, ask *service.Ask, reason string, delivered, hasMessage, hasAttachments bool) {
	h.ask.reg.AddEvent(ctx, "ack", map[string]any{
		"from":                     string(ask.ToPeerName),
		"to":                       string(ask.FromPeerName),
		"from_peer_id":             string(ask.ToPeerID),
		"to_peer_id":               string(ask.FromPeerID),
		"correlation_id":           ask.CorrelationID,
		"status":                   reason,
		"delivered":                delivered,
		"has_message":              hasMessage,
		"has_attachments":          hasAttachments,
		"repowire_session_id":      ask.FromRepowireSessionID,
		"from_repowire_session_id": ask.ToRepowireSessionID,
		"to_repowire_session_id":   ask.FromRepowireSessionID,
	})
}

func (h *Hub) sessionIDForPeer(ctx context.Context, peerID string) *string {
	if h.store == nil || peerID == "" {
		return nil
	}
	bindings, err := h.store.ListBindingsByPeer(ctx, peerID)
	if err != nil || len(bindings) == 0 {
		return nil
	}
	id := bindings[0].RepowireSessionID
	return &id
}

func derefOr(p *string, fallback string) string {
	if p != nil {
		return *p
	}
	return fallback
}

// ----------------------------------------------------------------------------
// GET /asks/history
// ----------------------------------------------------------------------------

// AskHistoryResponse lists the closed ask threads a peer took part in since a
// point in time, plus the peer's durable session id. Backs the git-trailer
// PreToolUse hook and `repowire advanced why`.
type AskHistoryResponse struct {
	PeerID            string   `json:"peer_id"`
	RepowireSessionID *string  `json:"repowire_session_id"`
	Threads           []string `json:"threads"`
}

// handleAskHistory reads the durable trace ledger, not the in-memory tracker,
// so threads survive the AskTracker TTL. Identify the peer with exactly one of
// pane_id or peer_id; `since` is RFC-3339 and optional.
func (h *Hub) handleAskHistory(w http.ResponseWriter, r *http.Request) {
	if !h.askReady(w) {
		return
	}
	if h.store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "trace ledger unavailable")
		return
	}
	q := r.URL.Query()
	paneID, peerID := q.Get("pane_id"), q.Get("peer_id")
	if (paneID == "") == (peerID == "") {
		writeJSONError(w, http.StatusBadRequest, "Provide exactly one of pane_id or peer_id")
		return
	}
	var since time.Time
	if raw := q.Get("since"); raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "since must be RFC-3339")
			return
		}
		since = parsed
	}
	var resolved proto.PeerID
	if paneID != "" {
		p, ok := h.ask.reg.GetPeerByPane(proto.PaneOf(q.Get("tmux_socket"), paneID))
		if !ok {
			writeJSONError(w, http.StatusNotFound, "No peer for pane: "+paneID)
			return
		}
		resolved = p.PeerID
	} else {
		p, ok := h.ask.reg.GetPeer(proto.PeerID(peerID))
		if !ok {
			writeJSONError(w, http.StatusNotFound, "No peer with id: "+peerID)
			return
		}
		resolved = p.PeerID
	}
	threads, err := h.store.ClosedAskThreadsSince(r.Context(), string(resolved), since)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if threads == nil {
		threads = []string{}
	}
	writeJSON(w, http.StatusOK, AskHistoryResponse{
		PeerID: string(resolved), RepowireSessionID: h.sessionIDForPeer(r.Context(), string(resolved)), Threads: threads,
	})
}

// replyAnswersAsk is the human replying to their open ask, or to its
// asker's message about it: that answers the ask (#734, reply_answers.go),
// wherever its asker runs. ok is false when the send is not such a reply.
func (h *Hub) replyAnswersAsk(ctx context.Context, req AskRequest) (AskResponse, bool, error) {
	if req.InReplyTo == "" || (req.Text == "" && len(req.Attachments) == 0) || req.Question != nil || req.ReplyTo != nil || !h.fromHuman(req.FromPeer) {
		return AskResponse{}, false, nil
	}
	item := h.askAnsweredBy(ctx, req.InReplyTo)
	if item == nil || !h.addressesAsker(req, item) {
		return AskResponse{}, false, nil
	}
	surface, ref := "", ""
	if req.Origin != nil {
		surface, ref = req.Origin.Surface, req.Origin.Ref
	}
	if surface == "" && req.FromPeer != "" && h.inbox.OwnerOf(req.FromPeer) != req.FromPeer {
		surface = req.FromPeer // a surface speaking for the human (dashboard)
	}
	result, err := h.replyToInboxItem(ctx, item, InboxReplyRequest{Surface: surface, Ref: ref, Text: req.Text, Attachments: req.Attachments})
	if err != nil {
		return AskResponse{}, true, err
	}
	action, _ := result["action"].(string)
	cid, _ := result["correlation_id"].(string)
	return AskResponse{CorrelationID: cid, Answered: action}, true, nil
}
