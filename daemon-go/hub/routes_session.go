package hub

// Session-wiring HTTP route group: the three "polling peer / stop hook" endpoints
// that close the messaging-wiring gaps left after the ask/notify ports.
//
//	POST /session/update      report status / turn_state / model / metadata
//	GET  /deliveries/pending  drain the durable queued-delivery queue
//
// Port of repowire/daemon/routes/messages.py (update_session, deliver_response)
// and asks.py (pending_deliveries). Wire shapes match the Python daemon
// byte-for-byte — CLI/bot/relay/hook clients depend on them.
//
// Identity discipline: routing-sensitive state resolves to proto.PeerID via the
// registry; status/turn_state are applied by peer_id (resolve first), model and
// metadata via the by-name updaters. Fail loud over silent degrade — a missing
// required field is a 400, an unknown peer a 404, a bad status a 400.

import (
	"context"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// sessionRegistry is the narrow registry seam the session routes need. It mirrors
// the PeerRegistry methods the Python update_session / deliver_response /
// pending_deliveries handlers call.
//
// The concrete registry satisfies this seam. Keeping it narrow makes the
// handlers independently testable without SQLite or a live transport.
type sessionRegistry interface {
	// GetPeerByPane resolves a tmux-pane-keyed transport to its peer.
	GetPeerByPane(pane proto.Pane) (*proto.Peer, bool)
	// ResolvePeer resolves a peer id or display_name within an optional
	// circle scope, never through the human's surface aliases (these routes
	// change a peer's state); err is the ambiguous-name rejection.
	ResolvePeer(name string, circle *string) (*proto.Peer, error)
	// ReportStatus applies a runtime's turn state and status by canonical
	// peer_id (through the FSM) and records one peer_status carrying both.
	// Resolve the identifier first.
	ReportStatus(ctx context.Context, id proto.PeerID, status *proto.PeerStatus, ts *proto.TurnState) error
	// UpdateModelByName / UpdateMetadataByName resolve an addressing string and
	// patch the field, returning (found, err). err is the ambiguous-name reject.
	UpdateModelByName(ctx context.Context, identifier, model string) (found bool, err error)
	UpdateMetadataByName(ctx context.Context, identifier string, metadata map[string]any) (found bool, err error)
	// ApplyNativeName renames the peer from its runtime's session name;
	// SeedDescription fills an empty description from a runtime title.
	ApplyNativeName(ctx context.Context, id proto.PeerID, native string) (proto.DisplayName, bool)
	SeedDescription(ctx context.Context, id proto.PeerID, text string) bool
}

// sessionDeps bundles the deps the session routes compose. Wired onto the Hub via
// WithSessionRoutes; the store is the durable queued-delivery seam (nil → the
// /deliveries/pending endpoint returns an empty list, matching the Python
// getattr(state, "queued_delivery_store", None) is None early-return).
type sessionDeps struct {
	reg   sessionRegistry
	store queuedDrainStore
}

// queuedDrainStore is the drain seam for /deliveries/pending and the flush-on-
// connect path. *state.Store satisfies it via DrainDeliveries. nil → empty list.
type queuedDrainStore interface {
	DrainDeliveries(ctx context.Context, peerID string, maxResults int, now time.Time) ([]state.QueuedDelivery, error)
	// DeleteDeliveriesForPeer drops everything queued for a peer that can no
	// longer take direct input; the drain must never hand those out.
	DeleteDeliveriesForPeer(ctx context.Context, peerID string) (int, error)
}

// WithSessionRoutes wires the session route group onto the hub. The concrete
// *peer.Registry satisfies sessionRegistry once the by-name updaters land; until
// then a test/fake registry is passed. store may be nil. Returns the receiver.
func (h *Hub) WithSessionRoutes(reg sessionRegistry, store queuedDrainStore) *Hub {
	h.session = &sessionDeps{reg: reg, store: store}
	return h
}

// registerSessionRoutes attaches the session endpoints, each behind requireAuth.
func (h *Hub) registerSessionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /session/update", h.requireAuth(h.handleSessionUpdate))
	mux.HandleFunc("GET /deliveries/pending", h.requireAuth(h.handleDeliveriesPending))
}

// sessionReady reports whether the session deps are wired; 503 otherwise.
func (h *Hub) sessionReady(w http.ResponseWriter) bool {
	if h.session == nil || h.session.reg == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "session routes not configured")
		return false
	}
	return true
}

// ----------------------------------------------------------------------------
// POST /session/update
// ----------------------------------------------------------------------------

// SessionUpdateRequest mirrors messages.py SessionUpdateRequest.
type SessionUpdateRequest struct {
	PeerName *string `json:"peer_name,omitempty"`
	PaneID   *string `json:"pane_id,omitempty"`
	// TmuxSocket is the server PaneID is in (#1033).
	TmuxSocket *string        `json:"tmux_socket,omitempty"`
	Status     *string        `json:"status,omitempty"`
	TurnState  *string        `json:"turn_state,omitempty"`
	Model      *string        `json:"model,omitempty"`
	Metadata   map[string]any `json:"metadata,omitempty"`
	// NativeName is the runtime's own session name (renames the peer);
	// NativeTitle a runtime-generated title (seeds an empty description).
	NativeName  *string `json:"native_name,omitempty"`
	NativeTitle *string `json:"native_title,omitempty"`
}

// handleSessionUpdate updates a peer's status / turn_state / model / metadata.
// At least one of status/turn_state/model is required (400 otherwise). The peer
// is resolved by peer_name (wins) else pane_id (404 if no peer owns the pane).
// status is validated against online|busy|offline (400). status/turn_state apply
// by resolved peer_id; model/metadata via the by-name updaters. Mirrors
// messages.py update_session.
func (h *Hub) handleSessionUpdate(w http.ResponseWriter, r *http.Request) {
	if !h.sessionReady(w) {
		return
	}
	var req SessionUpdateRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()

	if req.Status == nil && req.TurnState == nil && req.Model == nil && req.NativeName == nil && req.NativeTitle == nil {
		writeJSONError(w, http.StatusBadRequest,
			"At least one of status, turn_state, model, native_name or native_title is required")
		return
	}

	// Validate status BEFORE resolving (a bad value is a request error regardless
	// of whether the peer exists), matching the Python ordering.
	var peerStatus proto.PeerStatus
	if req.Status != nil {
		switch proto.PeerStatus(*req.Status) {
		case proto.StatusOnline, proto.StatusBusy, proto.StatusOffline:
			peerStatus = proto.PeerStatus(*req.Status)
		default:
			writeJSONError(w, http.StatusBadRequest,
				"Invalid status: "+*req.Status+". Must be one of: online, busy, offline")
			return
		}
	}

	// Resolve the addressing identifier: peer_name wins, else pane_id.
	var identifier string
	var resolved proto.PeerID
	switch {
	case req.PeerName != nil && *req.PeerName != "":
		identifier = *req.PeerName
		// Resolve to peer_id for the status/turn_state by-id mutators. An
		// ambiguous name is a fail-loud 409; an unknown one a 404.
		p, err := h.session.reg.ResolvePeer(identifier, nil)
		if err != nil {
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
		if p == nil {
			writeJSONError(w, http.StatusNotFound, "Unknown peer: "+identifier)
			return
		}
		resolved = p.PeerID
	case req.PaneID != nil && *req.PaneID != "":
		p, ok := h.session.reg.GetPeerByPane(proto.PaneOf(derefString(req.TmuxSocket), *req.PaneID))
		if !ok {
			writeJSONError(w, http.StatusNotFound, "No peer for pane: "+*req.PaneID)
			return
		}
		identifier = string(p.PeerID)
		resolved = p.PeerID
	default:
		writeJSONError(w, http.StatusBadRequest, "Either peer_name or pane_id required")
		return
	}

	var status *proto.PeerStatus
	if req.Status != nil {
		status = &peerStatus
	}
	var turn *proto.TurnState
	if req.TurnState != nil {
		ts := proto.TurnState(*req.TurnState)
		turn = &ts
	}
	if status != nil || turn != nil {
		h.reportStatus(ctx, resolved, status, turn, h.session.reg.ReportStatus)
	}
	if req.Model != nil {
		if _, err := h.session.reg.UpdateModelByName(ctx, identifier, *req.Model); err != nil {
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
	}
	if len(req.Metadata) > 0 {
		if _, err := h.session.reg.UpdateMetadataByName(ctx, identifier, req.Metadata); err != nil {
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
	}
	resp := map[string]any{"ok": true}
	if req.NativeTitle != nil {
		h.session.reg.SeedDescription(ctx, resolved, *req.NativeTitle)
	}
	if req.NativeName != nil {
		if name, ok := h.session.reg.ApplyNativeName(ctx, resolved, *req.NativeName); ok {
			resp["display_name"] = name
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// ----------------------------------------------------------------------------
// GET /deliveries/pending
// ----------------------------------------------------------------------------

// PendingDelivery mirrors asks.py PendingDelivery.
type PendingDelivery struct {
	DeliveryID    string           `json:"delivery_id"`
	Kind          string           `json:"kind"`
	FromPeer      string           `json:"from_peer"`
	FromRole      string           `json:"from_role,omitempty"`
	ToPeer        string           `json:"to_peer"`
	CorrelationID *string          `json:"correlation_id"`
	Text          string           `json:"text"`
	Attachments   []map[string]any `json:"attachments"`
	CreatedAt     string           `json:"created_at"`
	ExpiresAt     string           `json:"expires_at"`
	MessageID     string           `json:"message_id,omitempty"`
	// Question marks an ask row that is a structured question, so its
	// reader shows the option_id form of the reply hint.
	Question bool `json:"question,omitempty"`
	// Brief marks a spawn's opening message (proto.BriefKey).
	Brief bool `json:"brief,omitempty"`
}

// PendingDeliveriesResponse mirrors asks.py PendingDeliveriesResponse.
type PendingDeliveriesResponse struct {
	Deliveries []PendingDelivery `json:"deliveries"`
	// DroppedNotAddressable counts rows discarded because the peer cannot
	// take direct input; Reason is "peer_not_addressable" when non-zero.
	DroppedNotAddressable int    `json:"dropped_not_addressable,omitempty"`
	Reason                string `json:"reason,omitempty"`
}

// handleDeliveriesPending drains the durable queued-delivery queue for one peer
// (delete-on-drain so a notify/ask paste is not replayed indefinitely). Lookup is
// by exactly one of pane_id or peer_id (400 otherwise); 404 if the peer is
// unknown. A nil store returns an empty list. Mirrors asks.py pending_deliveries.
func (h *Hub) handleDeliveriesPending(w http.ResponseWriter, r *http.Request) {
	if !h.sessionReady(w) {
		return
	}
	q := r.URL.Query()
	paneID := q.Get("pane_id")
	peerID := q.Get("peer_id")

	if paneID == "" && peerID == "" {
		writeJSONError(w, http.StatusBadRequest, "Must provide pane_id or peer_id")
		return
	}
	if paneID != "" && peerID != "" {
		writeJSONError(w, http.StatusBadRequest, "Provide only one of pane_id or peer_id")
		return
	}

	maxResults := 50
	if v := q.Get("max_results"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			maxResults = n
		}
	}

	// nil store → empty list (queue disabled), matching Python's None early-return.
	if h.session.store == nil {
		writeJSON(w, http.StatusOK, PendingDeliveriesResponse{Deliveries: []PendingDelivery{}})
		return
	}

	var resolved proto.PeerID
	if paneID != "" {
		p, ok := h.session.reg.GetPeerByPane(proto.PaneOf(q.Get("tmux_socket"), paneID))
		if !ok {
			writeJSONError(w, http.StatusNotFound, "No peer for pane: "+paneID)
			return
		}
		resolved = p.PeerID
	} else {
		p, err := h.session.reg.ResolvePeer(peerID, nil)
		if err != nil {
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
		if p == nil {
			writeJSONError(w, http.StatusNotFound, "No peer with id: "+peerID)
			return
		}
		resolved = p.PeerID
	}

	// A drain is inbound delivery: a non-addressable peer gets nothing, and
	// whatever was queued for it is dropped rather than left to strand.
	if target, terr := h.session.reg.ResolvePeer(string(resolved), nil); terr == nil && target != nil && proto.RequireAddressable(nil, target) != nil {
		dropped, derr := h.session.store.DeleteDeliveriesForPeer(r.Context(), string(resolved))
		if derr != nil {
			writeJSONError(w, http.StatusInternalServerError, derr.Error())
			return
		}
		writeJSON(w, http.StatusOK, PendingDeliveriesResponse{Deliveries: []PendingDelivery{}, DroppedNotAddressable: dropped, Reason: "peer_not_addressable"})
		return
	}
	drained, err := h.drainReadable(r.Context(), resolved, maxResults)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// The verdict can flip between the pre-check and the drain; the rows are
	// already gone from the store, so a late denial reports them as dropped
	// rather than handing them to a peer that cannot take input.
	// Their traces already say dequeued, so each is recorded dropped too.
	if target, terr := h.session.reg.ResolvePeer(string(resolved), nil); terr == nil && target != nil && proto.RequireAddressable(nil, target) != nil {
		if rec, ok := h.session.store.(dropRecorder); ok {
			// The rows are gone already: the record outlives the request.
			wctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
			err := rec.RecordDropped(wctx, drained, "peer_not_addressable")
			cancel()
			if err != nil {
				log.Printf("deliveries: record late-denied drain for %s: %v", resolved, err)
			}
		}
		writeJSON(w, http.StatusOK, PendingDeliveriesResponse{Deliveries: []PendingDelivery{}, DroppedNotAddressable: len(drained), Reason: "peer_not_addressable"})
		return
	}
	out := PendingDeliveriesResponse{Deliveries: make([]PendingDelivery, 0, len(drained))}
	for _, d := range drained {
		out.Deliveries = append(out.Deliveries, h.pendingDelivery(d))
		h.queuedDelivered(r.Context(), d)
	}
	writeJSON(w, http.StatusOK, out)
}

// queuedMessageID is the message record a queued delivery replays, if any.
func queuedMessageID(d state.QueuedDelivery) string {
	id, _ := d.Metadata["message_id"].(string)
	return id
}

// pendingDelivery is one drained row as /deliveries/pending returns it.
func (h *Hub) pendingDelivery(d state.QueuedDelivery) PendingDelivery {
	attachments := d.Attachments
	if attachments == nil {
		attachments = []map[string]any{}
	}
	return PendingDelivery{
		DeliveryID:    d.DeliveryID,
		Kind:          string(d.Kind),
		FromPeer:      d.FromPeerName,
		FromRole:      h.queuedSenderRole(d.FromPeerID),
		ToPeer:        d.ToPeerName,
		CorrelationID: d.CorrelationID,
		Text:          d.Text,
		Attachments:   attachments,
		CreatedAt:     d.CreatedAt,
		ExpiresAt:     d.ExpiresAt,
		MessageID:     queuedMessageID(d),
		Question:      h.queuedQuestion(d),
		Brief:         d.Metadata[proto.BriefKey] == true,
	}
}

// queuedQuestion reports whether queued row d is an open structured question.
func (h *Hub) queuedQuestion(d state.QueuedDelivery) bool {
	if d.CorrelationID == nil || h.ask == nil || h.ask.asks == nil {
		return false
	}
	ask, ok := h.ask.asks.Get(*d.CorrelationID)
	return ok && ask.Question != nil
}

// readableDrainer drains only rows a reader can take, parking the rest in the
// same transaction; *state.Store is one.
// dropRecorder records rows a drain took as dropped after the fact: the
// batch was withheld once the drain had committed.
type dropRecorder interface {
	RecordDropped(ctx context.Context, rows []state.QueuedDelivery, reason string) error
}

type readableDrainer interface {
	DrainReadable(ctx context.Context, peerID string, maxResults int, now time.Time,
		held func(state.QueuedDelivery) bool,
		unreadable func(state.QueuedDelivery) (int, bool)) (drained, parked []state.QueuedDelivery, err error)
}

// acpInbox reports whether id's queue is an ACP peer's inbox, whose worker
// is its one reader (#1433): a drain or a socket replay would take rows it
// never hands to the agent, or hand one over twice. By canonical peer_id.
func (h *Hub) acpInbox(id proto.PeerID) bool {
	if h.reg == nil {
		return false
	}
	p, ok := h.reg.GetPeer(id)
	return ok && service.IsACPPeer(p)
}

// drainReadable drains a peer's queue for the Stop hook. A row too large for
// the hook to read is parked, not handed out: one would make the whole
// response unreadable, losing every row drained with it (rfcs/text-limits.md
// rule 3). The check and the delete are one transaction, so no row leaves
// the queue unchecked.
func (h *Hub) drainReadable(ctx context.Context, id proto.PeerID, maxResults int) ([]state.QueuedDelivery, error) {
	if h.acpInbox(id) {
		return nil, nil
	}
	// The socket replay lists, writes, then deletes: holding the peer's queue
	// lock keeps this drain from handing out a row it is writing.
	unlock := h.lockQueue(id)
	defer unlock()
	store, ok := h.session.store.(readableDrainer)
	if !ok {
		return h.session.store.DrainDeliveries(ctx, string(id), maxResults, time.Time{})
	}
	causes := map[string]error{}
	// A row replayed over the socket and awaiting its receipt stays: the
	// runtime may be taking it now.
	held := func(d state.QueuedDelivery) bool { return h.held(id, d.DeliveryID) }
	drained, parked, err := store.DrainReadable(ctx, string(id), maxResults, time.Time{}, held, func(d state.QueuedDelivery) (int, bool) {
		_, err := proto.EncodeFrame(h.pendingDelivery(d))
		if err == nil {
			return 0, false
		}
		causes[d.DeliveryID] = err
		return frameSize(err), true
	})
	for _, d := range parked {
		journalParked(ctx, h.reg, id, d, causes[d.DeliveryID])
	}
	return drained, err
}
