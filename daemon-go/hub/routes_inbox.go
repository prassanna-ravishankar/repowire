package hub

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/service/conversation"
	"github.com/repowire/repowire/daemon-go/state"
)

// ============================================================================
// Human inbox routes (#466). Every surface (Telegram, the dashboard, the CLI)
// reads and answers the same inbox through these:
//
//   GET  /inbox                  inbound items, newest first (?unread=1, ?limit=N,
//                                ?surface=S pushed there, ?through_ref=N up to that ref)
//   GET  /inbox/{id}             one item with its per-surface push records
//   POST /inbox/{id}/read        mark read everywhere
//   POST /inbox/{id}/reply       answer from a surface
//   POST /inbox/reply            answer by the surface's own message id
//                                (a Telegram reply-to)
//
// A reply to an open ask closes it with the reply (ack, or answer for a
// structured question); a reply to anything else opens a new ask from the
// human to the item's sender. Either way the item is marked replied.
// ============================================================================

func (h *Hub) registerInboxRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /inbox", h.requireAuth(h.handleInboxList))
	mux.HandleFunc("GET /inbox/{id}", h.requireAuth(h.handleInboxGet))
	mux.HandleFunc("POST /inbox/{id}/read", h.requireAuth(h.handleInboxRead))
	mux.HandleFunc("POST /inbox/{id}/reply", h.requireAuth(h.handleInboxReply))
	mux.HandleFunc("POST /inbox/{id}/rendered", h.requireAuth(h.handleInboxRendered))
	mux.HandleFunc("POST /inbox/reply", h.requireAuth(h.handleInboxReply))
}

// InboxReplyRequest is the reply body. Surface names where the human answered
// (telegram, dashboard, cli); SurfaceRef finds the item by the surface's
// message id when the path carries no id; Ref is the surface's id for the
// reply itself, so a follow-up answer can thread to it.
type InboxReplyRequest struct {
	Surface    string `json:"surface"`
	SurfaceRef string `json:"surface_ref,omitempty"`
	Ref        string `json:"ref,omitempty"`
	// MessageRef is the human's own message on the surface (a Telegram
	// message id, a Slack ts). A retry carrying the same one gets the first
	// outcome back instead of replying again (#725). Ref can differ: Slack
	// sets it to the thread root that an answer threads on.
	MessageRef string  `json:"message_ref,omitempty"`
	Text       string  `json:"text"`
	OptionID   *string `json:"option_id,omitempty"`
	// Attachments ride the answer or the new ask.
	Attachments []map[string]any `json:"attachments,omitempty"`
	// AnswerOnly makes the reply act only when the item rendered as exactly
	// that ref holds an ask the human can answer now with this reply (text
	// alone does not answer a choice), or is its asker's note pointing at
	// such an ask (#734); anything else is a 404 and nothing is sent. A
	// surface sets it for plain text typed right under a message.
	AnswerOnly bool `json:"answer_only,omitempty"`
}

// earlierAnswer is an immutable snapshot carried by a successful plain reply
// that answered an ask behind the rendered progress note. replyOnce caches it.
type earlierAnswer struct {
	ItemID        string `json:"item_id"`
	CorrelationID string `json:"correlation_id"`
	Excerpt       string `json:"excerpt"`
	SurfaceRef    string `json:"surface_ref,omitempty"`
}

type inboxReadRequest struct {
	Surface string `json:"surface"`
}

func (h *Hub) inboxReady(w http.ResponseWriter) bool {
	if h.inbox == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "human inbox not configured")
		return false
	}
	return true
}

// inboxPageDefault is a paged inbox list's page when the request names none.
const inboxPageDefault = 50

func (h *Hub) handleInboxList(w http.ResponseWriter, r *http.Request) {
	if !h.inboxReady(w) {
		return
	}
	h.repairHumanRemote(r.Context())
	query := r.URL.Query()
	limit, _ := strconv.Atoi(query.Get("limit"))
	throughRef, _ := strconv.ParseInt(query.Get("through_ref"), 10, 64)
	unread := query.Get("unread")
	filter := state.InboxFilter{
		UnreadOnly: unread == "1" || unread == "true", Limit: limit,
		Surface: query.Get("surface"), ThroughRef: throughRef,
	}
	// The plain list pages (rfcs/bounded-lists.md) when asked with limit or
	// cursor. A surface's list orders by that surface's message ids for
	// reply selection, which a (created_at, id) cursor cannot follow, so it
	// stays as it was: no next_cursor, and a cursor is refused.
	cursor := query.Get("cursor")
	surfaceList := filter.Surface != "" || filter.ThroughRef > 0
	if needs := query.Get("needs_reply"); needs == "1" || needs == "true" {
		// Every open ask, unpaged: an old one must not fall off a page.
		if surfaceList || cursor != "" || query.Has("limit") || filter.UnreadOnly {
			writeJSONError(w, http.StatusBadRequest, "needs_reply lists every open ask; it takes no limit, cursor, unread or surface")
			return
		}
		items, err := h.inbox.OpenAsks(r.Context())
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		h.writeInboxList(w, r, items, false, nil)
		return
	}
	if surfaceList && cursor != "" {
		writeJSONError(w, http.StatusBadRequest, "cursor pages the plain inbox list, not a surface's")
		return
	}
	paged := !surfaceList && (query.Has("limit") || cursor != "")
	if paged {
		limit = pageLimit(queryLimit(query, inboxPageDefault), inboxPageDefault, pageMax)
		filter.Limit = limit + 1
		if cursor != "" {
			before, err := decodeCursor(cursor)
			if err != nil {
				writeRouteError(w, err)
				return
			}
			filter.Before = &before
		}
	}
	items, err := h.inbox.List(r.Context(), filter)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	var next *string
	if paged {
		items, next = nextPage(items, limit, func(it state.InboxItem) state.PageCursor { return state.PageCursor{At: it.CreatedAt, ID: it.ID} })
	}
	h.writeInboxList(w, r, items, paged, next)
}

// writeInboxList writes a list of items with the human and the surfaces'
// presence; a paged list also carries next_cursor.
func (h *Hub) writeInboxList(w http.ResponseWriter, r *http.Request, items []state.InboxItem, paged bool, next *string) {
	out := make([]map[string]any, 0, len(items))
	look := h.lookup() // one roster for the page's labels
	for i := range items {
		out = append(out, h.inboxItemView(&items[i], look))
	}
	human, name := h.inbox.Human()
	resp := map[string]any{"human_peer_id": human, "human": name, "items": out}
	if paged {
		resp["next_cursor"] = next
	}
	// The surfaces' presence, quiet hours included (#476): which are live,
	// which are quiet and until when, and how many items wait for each.
	// Refreshed here, on the request (lazy, no timer): a window's start or
	// end changes "quiet" with nothing else happening.
	h.inbox.SyncPresence(r.Context())
	if p, ok := h.reg.GetPeer(human); ok && p.Metadata != nil {
		if surfaces, ok := p.Metadata["surfaces"]; ok {
			resp["surfaces"] = surfaces
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Hub) handleInboxGet(w http.ResponseWriter, r *http.Request) {
	if !h.inboxReady(w) {
		return
	}
	item, ok := h.inboxItem(w, r.Context(), r.PathValue("id"))
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, h.inboxItemView(item, h.lookup()))
}

// inboxItemView is an item as the surfaces read it, with whether the human
// can still answer it (an ask that closed or moved cannot be).
func (h *Hub) inboxItemView(item *state.InboxItem, look convLookup) map[string]any {
	out := inboxItemJSON(item)
	out["answerable"] = h.inbox.Answerable(item)
	// The sender and recipient as a person reads them (#832); none for the
	// human or a party with no name.
	if label := look.Label(item.FromPeerID); label != "" {
		out["from_label"] = label
	}
	if label := look.Label(item.ToPeerID); label != "" {
		out["to_label"] = label
	}
	// Who closed it, by name (the conversation projection's by_name), so a
	// surface can say "Withdrawn by @x" for a closer other than the sender.
	if name := conversation.ResolverName(item, look); name != "" {
		out["resolved_by_name"] = name
	}
	return out
}

func (h *Hub) handleInboxRead(w http.ResponseWriter, r *http.Request) {
	if !h.inboxReady(w) {
		return
	}
	var req inboxReadRequest
	if r.ContentLength != 0 && !decodeJSON(w, r, &req) {
		return
	}
	item, ok := h.inboxItem(w, r.Context(), r.PathValue("id"))
	if !ok {
		return
	}
	if err := h.inbox.MarkRead(r.Context(), item, surfaceOr(req.Surface)); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item_id": item.ID})
}

func (h *Hub) handleInboxReply(w http.ResponseWriter, r *http.Request) {
	if !h.inboxReady(w) || !h.askReady(w) {
		return
	}
	var req InboxReplyRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	id := r.PathValue("id")
	// A surface's retry of the same human message gets the first outcome back
	// (#725), before any lookup: by then the ask may be closed, and the retry
	// would otherwise 404 into a new message or open a new ask.
	result, err := h.replyOnce.do(ctx, surfaceOr(req.Surface), req.MessageRef, func(ctx context.Context) (map[string]any, error) {
		return h.inboxReply(ctx, id, req)
	})
	if err != nil {
		writeRouteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// inboxReply finds the item a reply is for (by id, or by the surface message
// it rendered as) and replies on it.
func (h *Hub) inboxReply(ctx context.Context, id string, req InboxReplyRequest) (map[string]any, error) {
	var item *state.InboxItem
	if id != "" {
		found, err := h.inbox.Get(ctx, id)
		if err != nil {
			return nil, routeErr(http.StatusInternalServerError, err.Error())
		}
		if found == nil {
			return nil, routeErr(http.StatusNotFound, "no inbox item "+id)
		}
		item = found
	} else {
		if req.Surface == "" || req.SurfaceRef == "" {
			return nil, routeErr(http.StatusUnprocessableEntity, "surface and surface_ref are required without an item id")
		}
		lookup := h.inbox.BySurfaceRef
		if req.AnswerOnly {
			// Only the item rendered as that very ref; whether it points at an
			// open ask is decided below, by the one rule (askAnsweredBy).
			lookup = h.inbox.RenderedAs
		}
		found, err := lookup(ctx, req.Surface, req.SurfaceRef)
		if err != nil {
			return nil, routeErr(http.StatusInternalServerError, err.Error())
		}
		if found == nil {
			return nil, routeErr(http.StatusNotFound, "no inbox item rendered as "+req.Surface+":"+req.SurfaceRef)
		}
		item = found
	}
	retargeted := false
	var targetPushes []state.InboxPush
	if req.AnswerOnly && req.OptionID == nil && !h.inbox.TextAnswerable(item) {
		// The message right above may be the asker's note about its open
		// ask: the plain text answers that ask (#734).
		if target := h.askAnsweredBy(ctx, item.ID); target != nil {
			retargeted = target.ID != item.ID
			if retargeted {
				// AskItems omits pushes. Preload only this exact target's receipts,
				// before the reply; never infer an anchor from a later/latest item.
				if full, err := h.inbox.Get(ctx, target.ID); err == nil && full != nil && full.ID == target.ID && full.CorrelationID == target.CorrelationID {
					targetPushes = full.Pushes
				}
			}
			item = target
		}
	}
	if req.AnswerOnly && !(h.inbox.Answerable(item) && (req.OptionID != nil || h.inbox.TextAnswerable(item))) {
		return nil, routeErr(http.StatusNotFound, "item "+item.ID+" holds no ask this reply can answer")
	}
	result, err := h.replyToInboxItem(ctx, item, req)
	if err == nil && req.AnswerOnly && retargeted && result["ok"] == true &&
		(result["action"] == "acked" || result["action"] == "answered") &&
		result["item_id"] == item.ID && result["correlation_id"] == item.CorrelationID {
		// The optional confirmation must not overstate an accepted response if a
		// terminal guard/competing close left this ask open or settled otherwise.
		closed, found := h.ask.asks.Get(item.CorrelationID)
		accepted := found && closed.Closed && ((result["action"] == "acked" && (closed.CloseReason == "ack" || closed.CloseReason == "ack_with_msg")) || (result["action"] == "answered" && closed.CloseReason == "answered"))
		if !accepted {
			return result, nil
		}
		snapshot := earlierAnswer{ItemID: item.ID, CorrelationID: item.CorrelationID, Excerpt: conversation.Excerpt(item.Text)}
		for _, push := range targetPushes {
			if push.Surface == surfaceOr(req.Surface) && push.Status == state.PushPushed && push.SurfaceRef != "" {
				snapshot.SurfaceRef = push.SurfaceRef
				break
			}
		}
		result["answered_earlier"] = snapshot
	}
	return result, err
}

// replyToInboxItem is the reply operation every surface shares.
func (h *Hub) replyToInboxItem(ctx context.Context, item *state.InboxItem, req InboxReplyRequest) (map[string]any, error) {
	if err := service.CheckMessage(req.Text); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Text) == "" {
		req.Text = "" // whitespace says nothing: a photo with it is a photo alone
	}
	surface := surfaceOr(req.Surface)
	ctx = withInboxSurface(ctx, surface)
	result := map[string]any{"ok": true, "item_id": item.ID}

	if item.Direction == state.InboxIn && item.Kind == "ask" && item.CorrelationID != "" {
		human, _ := h.inbox.Human()
		if ask, ok := h.ask.asks.Get(item.CorrelationID); ok && !ask.Closed && ask.ToPeerID != human {
			// The ask moved away from the human (a delegation or the operator's
			// reassign): its new holder answers it, so this reply must not
			// resolve it. Nothing is sent.
			_ = h.inbox.MarkRead(ctx, item, surface)
			return nil, routeErr(http.StatusConflict, map[string]any{
				"error": "ask_moved", "correlation_id": item.CorrelationID, "holder": string(ask.ToPeerName),
				"hint": fmt.Sprintf("This ask moved to @%s, who answers it now; your reply was not sent.", ask.ToPeerName),
			})
		}
		if ask, ok := h.ask.asks.Get(item.CorrelationID); ok && !ask.Closed {
			// The human answers as the human, so the resolution's own check
			// under the claim refuses it if the ask moved meanwhile; the check
			// above only words the common case.
			from := string(human)
			if ask.Question != nil {
				answer := AnswerRequest{CorrelationID: item.CorrelationID, OptionID: req.OptionID, FromPeer: &from, Attachments: req.Attachments}
				if req.Text != "" {
					answer.Text = &req.Text
				} else if req.OptionID == nil {
					answer.Outcome = "acknowledged"
				}
				if _, err := h.answerDirect(ctx, answer); err != nil {
					return nil, err
				}
				result["action"] = "answered"
			} else {
				ack := AckRequest{CorrelationID: item.CorrelationID, FromPeer: &from, Attachments: req.Attachments}
				if req.Text != "" {
					ack.Message = &req.Text
				}
				if _, err := h.ackDirect(ctx, ack); err != nil {
					return nil, err
				}
				result["action"] = "acked"
			}
			result["correlation_id"] = item.CorrelationID
			// Closing the ask recorded the reply on this item (recordHumanReply).
			return result, nil
		}
	}

	if req.Text == "" && len(req.Attachments) == 0 {
		// Nothing to send (an ack button on a closed ask, a "seen" tap).
		// Attachments alone go out as a new ask below, as text does.
		result["action"] = "read"
		if err := h.inbox.MarkRead(ctx, item, surface); err != nil {
			return nil, err
		}
		return result, nil
	}
	to := item.FromPeerID
	if item.Direction == state.InboxOut {
		to = item.ToPeerID
	}
	if to == "" {
		return nil, routeErr(http.StatusUnprocessableEntity, "item "+item.ID+" has no sender to reply to")
	}
	human, _ := h.inbox.Human()
	if opened := h.askAnsweredBy(ctx, item.ID); opened != nil && opened.ID != item.ID {
		// The item points at an open ask the human holds (#734).
		return h.replyToInboxItem(ctx, opened, req)
	}
	// Anything else is a reply on the item's thread (#994): mail, linked
	// back to the item, opening nothing.
	sent, err := h.humanSend(ctx, human, to, req.Text, req.Attachments, item.ID, surface, req.Ref)
	if err != nil {
		return nil, err
	}
	result["action"] = "replied"
	if sent.MessageID != "" {
		result["message_id"] = sent.MessageID
	}
	if sent.ID != "" {
		// The human's own reply, as their item: a surface marks its read
		// receipt on the message the reply was written in.
		result["sent_item"] = sent.ID
	}
	switch {
	case sent.Answered != "":
		// The new ask instead answered an open ask the human holds (#1129):
		// that is what happened, and to which item.
		result["action"] = sent.Answered
		result["correlation_id"] = sent.CorrelationID
		if sent.ID != "" {
			result["item_id"] = sent.ID
		}
	case !sent.Replied:
		// An agent on another machine still gets an ask.
		result["action"] = "asked"
		result["correlation_id"] = sent.CorrelationID
	}
	h.markInboxReplied(ctx, item, state.InboxReply{Surface: surface, Text: req.Text})
	return result, nil
}

// markInboxReplied records replied state after the reply itself went out. The
// reply already reached its recipient, so a failed bookkeeping write is logged
// rather than reported as a failed reply (which would invite a resend).
func (h *Hub) markInboxReplied(ctx context.Context, item *state.InboxItem, reply state.InboxReply) {
	if err := h.inbox.MarkReplied(ctx, item, reply); err != nil {
		log.Printf("inbox: mark %s replied: %v", item.ID, err)
	}
}

func (h *Hub) inboxItem(w http.ResponseWriter, ctx context.Context, id string) (*state.InboxItem, bool) {
	item, err := h.inbox.Get(ctx, id)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return nil, false
	}
	if item == nil {
		writeJSONError(w, http.StatusNotFound, "no inbox item "+id)
		return nil, false
	}
	return item, true
}

func surfaceOr(surface string) string {
	if surface == "" {
		return "api"
	}
	return surface
}

func inboxItemJSON(item *state.InboxItem) map[string]any {
	pushes := make([]map[string]any, 0, len(item.Pushes))
	for _, p := range item.Pushes {
		push := map[string]any{"surface": p.Surface, "status": p.Status, "ts": p.TS}
		if p.SurfaceRef != "" {
			push["surface_ref"] = p.SurfaceRef
		}
		if p.ErrorClass != "" {
			push["error_class"] = p.ErrorClass
		}
		pushes = append(pushes, push)
	}
	out := map[string]any{
		"id": item.ID, "direction": item.Direction, "kind": item.Kind,
		"from": item.FromName, "from_peer_id": item.FromPeerID,
		"to": item.ToName, "to_peer_id": item.ToPeerID,
		"text": item.Text, "created_at": item.CreatedAt,
		"read": item.ReadAt != "", "replied": item.RepliedAt != "",
		"pushes": pushes,
	}
	optional := map[string]string{
		"correlation_id": item.CorrelationID, "read_at": item.ReadAt, "read_surface": item.ReadSurface,
		"replied_at": item.RepliedAt, "reply_surface": item.ReplySurface,
		"reply_text": item.ReplyText, "reply_option_id": item.ReplyOptionID,
		"in_reply_to": item.InReplyTo,
		"resolution":  item.Resolution, "resolved_at": item.ResolvedAt,
		"resolved_by": item.ResolvedBy, "resolution_reason": item.ResolutionReason,
	}
	for k, v := range optional {
		if v != "" {
			out[k] = v
		}
	}
	if len(item.Attachments) > 0 {
		out["attachments"] = item.Attachments
	}
	proto.AddRemoteRefs(out)
	if item.Question != nil {
		out["question"] = item.Question
	}
	return out
}

// handleInboxRendered records that a surface showed an item as one of its
// own messages (surface_ref: a Telegram message id, a Slack ts), so a reply to
// that message there acts on the item, as one to a pushed item does. A
// surface echoing the human's send from elsewhere records its echo this way:
// a reply to the echo then continues that send's thread.
func (h *Hub) handleInboxRendered(w http.ResponseWriter, r *http.Request) {
	if !h.inboxReady(w) {
		return
	}
	var req struct {
		Surface    string `json:"surface"`
		SurfaceRef string `json:"surface_ref"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Surface == "" || req.SurfaceRef == "" {
		writeJSONError(w, http.StatusUnprocessableEntity, "surface and surface_ref are required")
		return
	}
	item, err := h.inbox.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if item == nil {
		writeJSONError(w, http.StatusNotFound, "no inbox item "+r.PathValue("id"))
		return
	}
	if err := h.inbox.RecordRendered(r.Context(), item.ID, req.Surface, req.SurfaceRef); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item_id": item.ID})
}
