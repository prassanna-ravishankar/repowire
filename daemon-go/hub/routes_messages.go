package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/repowire/repowire/daemon-go/hooks"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// ============================================================================
// Agent peer messages (rfcs/message-ids-pull-delegate.md). Every message an
// agent peer receives has an id; these routes list, peek at and fetch them,
// and set the peer's delivery mode:
//
//   GET  /messages?peer=P            P's messages, newest first (?unread=1, ?limit=N)
//   GET  /messages/{id}              one message, left unread (peek); ?peer=P
//                                    answers only if P is its recipient
//   POST /messages/{id}/read         one message, marked read (fetch); ?peer=P too
//   POST /peers/{name}/message-delivery   {"mode": "push" | "pull"}
//
// The human's messages are its inbox (/inbox), not these.
// ============================================================================

// WithMessages wires the agent message record behind /messages.
func (h *Hub) WithMessages(messages *service.Messages) *Hub {
	h.messages = messages
	h.observeMessages()
	return h
}

func (h *Hub) registerMessageRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /messages", h.requireAuth(h.handleMessageList))
	mux.HandleFunc("GET /messages/{id}", h.requireAuth(h.handleMessageGet))
	mux.HandleFunc("POST /messages/{id}/read", h.requireAuth(h.handleMessageGet))
	mux.HandleFunc("POST /peers/{name}/message-delivery", h.requireAuth(h.handleMessageDelivery))
}

// MessageView is one message on the wire. Text is set only when the message
// itself was asked for; a listing carries the preview.
type MessageView struct {
	MessageID     string `json:"message_id"`
	Kind          string `json:"kind"`
	From          string `json:"from"`
	FromPeerID    string `json:"from_peer_id,omitempty"`
	FromRole      string `json:"from_role,omitempty"` // "human" when the human sent it
	To            string `json:"to"`
	ToPeerID      string `json:"to_peer_id"`
	CorrelationID string `json:"correlation_id,omitempty"`
	InReplyTo     string `json:"in_reply_to,omitempty"`
	// ReplyingTo says what in_reply_to names, as the delivered text did
	// (read_message only).
	ReplyingTo string `json:"replying_to,omitempty"`
	// Surface is where the human sent it from, as recorded (schema 23).
	Surface     string           `json:"surface,omitempty"`
	Preview     string           `json:"preview"`
	Chars       int              `json:"chars"`
	Text        *string          `json:"text,omitempty"`
	Attachments []map[string]any `json:"attachments,omitempty"`
	Question    map[string]any   `json:"question,omitempty"`
	CreatedAt   string           `json:"created_at"`
	ReadAt      *string          `json:"read_at"`
}

// MessageListResponse is one peer's messages and its delivery mode.
type MessageListResponse struct {
	Peer     string        `json:"peer"`
	PeerID   string        `json:"peer_id"`
	Delivery string        `json:"delivery"`
	Messages []MessageView `json:"messages"`
	// NextCursor is on a paged list only: the cursor of the next page, or
	// null on the last one.
	NextCursor json.RawMessage `json:"next_cursor,omitempty"`
}

func (h *Hub) messageView(msg *state.PeerMessage, withBody bool) MessageView {
	text := msg.Text
	// Replies stored before #719 kept the wire frame in the body; the frame's
	// facts are the view's fields, so the body is shown without it.
	if msg.Kind == state.MessageReply {
		if stored, cid, ok := proto.SplitReplyFrame(text); ok && cid == msg.CorrelationID {
			text = stored
		}
	}
	view := MessageView{
		MessageID: msg.ID, Kind: msg.Kind, From: msg.FromName, FromPeerID: msg.FromPeerID,
		To: msg.PeerName, ToPeerID: msg.PeerID, CorrelationID: msg.CorrelationID, InReplyTo: msg.InReplyTo, Surface: msg.Surface,
		Preview: service.MessagePreview(text), Chars: utf8.RuneCountInString(text),
		CreatedAt: msg.CreatedAt, ReadAt: strPtr(msg.ReadAt),
	}
	if human, _ := h.inbox.Human(); human != "" && string(human) == msg.FromPeerID {
		view.FromRole = string(proto.RoleHuman)
	}
	if withBody {
		view.Text, view.Attachments, view.Question = &text, msg.Attachments, msg.Question
	}
	return view
}

func (h *Hub) messagesReady() error {
	if h.messages == nil {
		return routeErr(http.StatusServiceUnavailable, "message store not configured")
	}
	return nil
}

func (h *Hub) handleMessageList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page := messagePage{Limit: queryLimit(q, messagesPageDefault), Cursor: q.Get("cursor")}
	result, err := h.listMessages(r.Context(), q.Get("peer"), q.Get("unread") == "1" || q.Get("unread") == "true", q.Get("from"), page)
	if err != nil {
		writeRouteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Hub) handleMessageGet(w http.ResponseWriter, r *http.Request) {
	var reader proto.PeerID
	if scope := r.URL.Query().Get("peer"); scope != "" {
		p, err := h.messagePeer(scope)
		if err != nil {
			writeRouteError(w, err)
			return
		}
		reader = p.PeerID
	}
	view, err := h.readMessage(r.Context(), r.PathValue("id"), reader, r.Method == http.MethodGet)
	if err != nil {
		writeRouteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h *Hub) handleMessageDelivery(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode string `json:"mode"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	p, err := h.setMessageDelivery(r.Context(), r.PathValue("name"), req.Mode)
	if err != nil {
		writeRouteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"peer": string(p.DisplayName), "peer_id": string(p.PeerID), "delivery": req.Mode})
}

// settingsPeer resolves the peer whose own settings a request changes. Unlike
// an address, it never reads a surface alias as the human: "slack" names a
// peer called slack, or no one.
func (h *Hub) settingsPeer(identifier string) (*proto.Peer, error) {
	if identifier == "" {
		return nil, routeErr(http.StatusUnprocessableEntity, "peer is required")
	}
	var reg interface {
		ResolvePeer(string, *string) (*proto.Peer, error)
	}
	switch {
	case h.reg != nil:
		reg = h.reg
	case h.ask != nil && h.ask.reg != nil:
		reg = h.ask.reg
	default:
		return nil, routeErr(http.StatusServiceUnavailable, "the registry is not available on this daemon")
	}
	p, err := reg.ResolvePeer(identifier, nil)
	if err != nil {
		return nil, routeErr(http.StatusConflict, err.Error())
	}
	if p == nil {
		return nil, routeErr(http.StatusNotFound, "Unknown peer: "+identifier)
	}
	return p, nil
}

// messagePeer resolves the peer whose messages are asked for.
func (h *Hub) messagePeer(identifier string) (*proto.Peer, error) {
	if identifier == "" {
		return nil, routeErr(http.StatusUnprocessableEntity, "peer is required")
	}
	p, err := h.reg.GetPeerByName(identifier, nil)
	if err != nil {
		return nil, routeErr(http.StatusConflict, err.Error())
	}
	if p == nil {
		return nil, routeErr(http.StatusNotFound, "Unknown peer: "+identifier)
	}
	return p, nil
}

// messageMode is p's delivery mode as delivery applies it, or the recorded
// mode when delivery is not wired.
func (h *Hub) messageMode(ctx context.Context, p *proto.Peer) string {
	if h.ask != nil && h.ask.delivery != nil {
		return h.ask.delivery.MessageMode(ctx, p)
	}
	return h.messages.Mode(ctx, p)
}

// listMessages is the typed list operation shared by HTTP and MCP callers.
// messagesPageDefault is a message list's page when the request names none.
const messagesPageDefault = 50

// messagePage asks for one page of messages: with Limit or Cursor set the
// list is paged (rfcs/bounded-lists.md) and answers with next_cursor; with
// neither it is the newest 50, as before.
type messagePage struct {
	Limit  *int
	Cursor string
}

// listMessages lists identifier's messages, newest first; from, when set,
// keeps those from one sender (a name or peer id; the human is "human").
func (h *Hub) listMessages(ctx context.Context, identifier string, unreadOnly bool, from string, page messagePage) (MessageListResponse, error) {
	if err := h.messagesReady(); err != nil {
		return MessageListResponse{}, err
	}
	p, err := h.messagePeer(identifier)
	if err != nil {
		return MessageListResponse{}, err
	}
	paged := page.Limit != nil || page.Cursor != ""
	filter := state.PeerMessageFilter{PeerID: string(p.PeerID), UnreadOnly: unreadOnly, From: h.senderKey(from)}
	limit := pageLimit(page.Limit, messagesPageDefault, pageMax)
	if paged {
		filter.Limit = limit + 1
		if page.Cursor != "" {
			before, err := decodeCursor(page.Cursor)
			if err != nil {
				return MessageListResponse{}, err
			}
			filter.Before = &before
		}
	}
	msgs, err := h.messages.List(ctx, filter)
	if err != nil {
		return MessageListResponse{}, routeErr(http.StatusInternalServerError, err.Error())
	}
	var next *string
	if paged {
		msgs, next = nextPage(msgs, limit, func(m state.PeerMessage) state.PageCursor { return state.PageCursor{At: m.CreatedAt, ID: m.ID} })
	}
	out := MessageListResponse{Peer: string(p.DisplayName), PeerID: string(p.PeerID), Delivery: h.messageMode(ctx, p), Messages: make([]MessageView, 0, len(msgs))}
	if paged {
		out.NextCursor, _ = json.Marshal(next)
	}
	for i := range msgs {
		out.Messages = append(out.Messages, h.messageView(&msgs[i], false))
	}
	return out, nil
}

// senderKey is how a message's sender is matched: a registered peer by its
// id, the human by the human peer's id, anyone else by the name as given.
func (h *Hub) senderKey(from string) string {
	from = strings.TrimPrefix(from, "@")
	if from == "" {
		return ""
	}
	if from == "human" {
		if human, _ := h.inbox.Human(); human != "" {
			return string(human)
		}
	}
	if p, _ := h.reg.ResolvePeer(from, nil); p != nil {
		return string(p.PeerID)
	}
	return from
}

// readMessage returns one message with its body; unless peek, it is marked
// read. reader, when set, must be the message's recipient: anyone else is
// told it does not exist.
func (h *Hub) readMessage(ctx context.Context, id string, reader proto.PeerID, peek bool) (MessageView, error) {
	if err := h.messagesReady(); err != nil {
		return MessageView{}, err
	}
	msg, err := h.messages.Get(ctx, id)
	if err != nil {
		return MessageView{}, routeErr(http.StatusInternalServerError, err.Error())
	}
	if msg == nil || (reader != "" && proto.PeerID(msg.PeerID) != reader) {
		return MessageView{}, routeErr(http.StatusNotFound, "No message with id: "+id)
	}
	if !peek && msg.ReadAt == "" {
		h.messages.MarkRead(ctx, msg)
		if fresh, err := h.messages.Get(ctx, id); err == nil && fresh != nil {
			msg = fresh
		}
	}
	view := h.messageView(msg, true)
	if h.ask != nil && h.ask.delivery != nil {
		view.ReplyingTo = strings.TrimSpace(h.ask.delivery.ReplyContext(ctx, msg.InReplyTo, proto.PeerID(msg.PeerID)))
	}
	return view, nil
}

// setMessageDelivery records a peer's delivery mode.
func (h *Hub) setMessageDelivery(ctx context.Context, identifier, mode string) (*proto.Peer, error) {
	if err := h.messagesReady(); err != nil {
		return nil, err
	}
	p, err := h.settingsPeer(identifier)
	if err != nil {
		return nil, err
	}
	if err := h.messages.SetMode(ctx, p.PeerID, mode); err != nil {
		return nil, routeErr(http.StatusUnprocessableEntity, err.Error())
	}
	return p, nil
}

// formatMessage renders a fetched message for an agent with the same
// human/peer framing its push would have had.
func formatMessage(view MessageView) string {
	body := ""
	if view.Text != nil {
		body = *view.Text
	}
	if view.ReplyingTo != "" {
		body = view.ReplyingTo + "\n" + body
	}
	return hooks.FormatInboundMessage(view.From, view.FromRole, view.To, view.Kind, view.CorrelationID, view.MessageID, body+hooks.FormatAttachments(attachmentsAny(view.Attachments)))
}

func attachmentsAny(attachments []map[string]any) any {
	if len(attachments) == 0 {
		return nil
	}
	out := make([]any, len(attachments))
	for i, a := range attachments {
		out[i] = a
	}
	return out
}
