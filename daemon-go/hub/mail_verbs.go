package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// The mail verbs (send, reply, forward, wait; inbox and read are
// list_messages and read_message). Every message is mail; nothing needs
// closing. Each verb is an existing operation chosen by what the message is:
//
//   - send: plain mail is a notify to each recipient (a broadcast for "*");
//     expect_reply or a question opens an ask (ask_many for several), whose
//     correlation id is the thread a sender can wait on.
//   - reply: to a message whose thread is an open ask the caller holds, an
//     answer (option_id, or a question's text) or an ack with the message,
//     which closes it and returns the asker's wait; to anything else, a
//     notify to its sender with in_reply_to, threaded where it began.
//   - forward: an open ask the caller holds is delegated (the reply still
//     reaches the asker); other mail is sent on, quoted.
//   - wait: blocks on an ask, or on every child of a fan-out.
//
// The old verbs stay one release as deprecated aliases with their old
// meaning (#999 lists their removal).

// MailDelivery is one recipient's outcome of a mail verb.
type MailDelivery struct {
	To         string `json:"to"`
	MessageID  string `json:"message_id,omitempty"`
	DeliveryID string `json:"delivery_id,omitempty"`
	InboxItem  string `json:"inbox_item,omitempty"`
	State      string `json:"state,omitempty"`
	Error      string `json:"error,omitempty"`
	// Note says why a waiting copy waits, when the sender should know.
	Note string `json:"note,omitempty"`
	// remote is a notify sent to another machine.
	remote bool
}

// SendRequest is POST /send. To is a name, a list of names, "*" (every
// eligible peer in the sender's circle) or "circle:<name>".
type SendRequest struct {
	FromPeer    string           `json:"from_peer"`
	To          any              `json:"to"`
	Message     string           `json:"message"`
	Cc          []string         `json:"cc,omitempty"`
	InReplyTo   string           `json:"in_reply_to,omitempty"`
	ExpectReply bool             `json:"expect_reply,omitempty"`
	Question    map[string]any   `json:"question,omitempty"`
	Attachments []map[string]any `json:"attachments,omitempty"`
	Circle      string           `json:"circle,omitempty"`
	// TimeoutSeconds bounds a fan-out that expects replies (default 300).
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
}

// SendResult names the thread a reply is expected on (empty for plain mail)
// and each recipient's message.
type SendResult struct {
	ThreadID   string         `json:"thread_id,omitempty"`
	Recipients []MailDelivery `json:"recipients"`
	// Broadcast is a broadcast's summary line (sent=N failed=M ...).
	Broadcast string `json:"broadcast,omitempty"`
}

// ReplyRequest is POST /reply. MessageID is a message the caller received
// (msg-...) or an ask's correlation id.
type ReplyRequest struct {
	FromPeer    string           `json:"from_peer"`
	MessageID   string           `json:"message_id"`
	Message     *string          `json:"message,omitempty"`
	OptionID    *string          `json:"option_id,omitempty"`
	Attachments []map[string]any `json:"attachments,omitempty"`
	// Withdraw, from the sender of MessageID, withdraws what it sent with
	// Message as the reason (#1036). Without it the sender's reply adds to
	// what it sent and closes nothing.
	Withdraw bool `json:"withdraw,omitempty"`
}

// ReplyResult says what the reply did: "answered" or "replied" (an open ask
// closed with it), or "sent" (mail to the sender).
type ReplyResult struct {
	Outcome  string        `json:"outcome"`
	ThreadID string        `json:"thread_id,omitempty"`
	Sent     *MailDelivery `json:"sent,omitempty"`
}

// ForwardRequest is POST /forward.
type ForwardRequest struct {
	FromPeer  string `json:"from_peer"`
	MessageID string `json:"message_id"`
	To        string `json:"to"`
	Note      string `json:"note,omitempty"`
	Circle    string `json:"circle,omitempty"`
}

// ForwardResult is "delegated" (an open ask now held by To) or "sent".
type ForwardResult struct {
	Outcome   string            `json:"outcome"`
	ThreadID  string            `json:"thread_id,omitempty"`
	Delegated *DelegateResponse `json:"delegated,omitempty"`
	Sent      *MailDelivery     `json:"sent,omitempty"`
}

// WaitRequest is POST /wait. ID is a thread id (an ask's correlation id or a
// fan-out's parent id) or a message id the caller sent.
type WaitRequest struct {
	FromPeer       string   `json:"from_peer"`
	ID             string   `json:"id"`
	TimeoutSeconds *float64 `json:"timeout_seconds,omitempty"`
}

// errNothingToWaitOn is wait on mail that opened no thread.
var errNothingToWaitOn = routeErr(http.StatusUnprocessableEntity, "nothing to wait on: plain mail opens no thread; send with expect_reply=true to wait for a reply")

func (h *Hub) registerMailRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /send", h.requireAuth(mailRoute(h, func(ctx context.Context, req SendRequest) (any, error) {
		return h.sendMail(ctx, h.ask.delivery, req)
	})))
	mux.HandleFunc("POST /reply", h.requireAuth(mailRoute(h, func(ctx context.Context, req ReplyRequest) (any, error) {
		return h.replyMail(ctx, h.ask.delivery, req)
	})))
	mux.HandleFunc("POST /forward", h.requireAuth(mailRoute(h, func(ctx context.Context, req ForwardRequest) (any, error) {
		return h.forwardMail(ctx, h.ask.delivery, req)
	})))
	mux.HandleFunc("POST /wait", h.requireAuth(mailRoute(h, func(ctx context.Context, req WaitRequest) (any, error) {
		if req.TimeoutSeconds != nil && *req.TimeoutSeconds > askWaitMaxSeconds.Seconds() {
			clamped := askWaitMaxSeconds.Seconds()
			req.TimeoutSeconds = &clamped
		}
		return h.waitMail(ctx, req)
	})))
}

func mailRoute[T any](h *Hub, op func(context.Context, T) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.askReady(w) {
			return
		}
		var req T
		if !decodeJSON(w, r, &req) {
			return
		}
		result, err := op(r.Context(), req)
		if err != nil {
			writeRouteError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	}
}

// recipients reads send's to: a string or a list of strings.
func recipients(to any) ([]string, error) {
	var out []string
	switch v := to.(type) {
	case string:
		out = []string{v}
	case []string:
		out = v
	case []any:
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, routeErr(http.StatusUnprocessableEntity, "to must be a name or a list of names")
			}
			out = append(out, s)
		}
	case nil:
	default:
		return nil, routeErr(http.StatusUnprocessableEntity, "to must be a name or a list of names")
	}
	clean := out[:0]
	for _, name := range out {
		if name = strings.TrimSpace(name); name != "" {
			clean = append(clean, name)
		}
	}
	if len(clean) == 0 {
		return nil, routeErr(http.StatusUnprocessableEntity, "to is required")
	}
	return clean, nil
}

// circleMembers is everyone a send to circle:<name> reaches: the online,
// directly addressable peers in that circle, other than the sender.
// mailKey identifies a recipient for de-duplication: its peer id when the
// name resolves, else the name as given (the human, a name@machine address,
// or an unknown name, which its send then reports). An ambiguous name is
// refused here: it could be a second copy to a peer already named.
func (h *Hub) mailKey(name string, circle *string) (string, error) {
	p, err := h.reg.GetPeerByName(name, circle)
	if err != nil {
		return "", routeErr(http.StatusConflict, err.Error())
	}
	if p != nil {
		return string(p.PeerID), nil
	}
	return name, nil
}

// mailNames shows recipients as people read them: a circle member's peer id
// as its display name.
func (h *Hub) mailNames(names []string) []string {
	out := make([]string, len(names))
	for i, name := range names {
		out[i] = name
		if p, ok := h.reg.GetPeer(proto.PeerID(name)); ok {
			out[i] = string(p.DisplayName)
		}
	}
	return out
}

func (h *Hub) circleMembers(circle, from string) []string {
	me, _ := h.reg.ResolvePeer(from, nil)
	var out []string
	for _, p := range h.reg.GetAllPeers() {
		if p.Circle != circle || (p.Status != proto.StatusOnline && p.Status != proto.StatusBusy) || !h.listedByDefault(p) {
			continue
		}
		if p.Role == proto.RoleHuman || p.Role == proto.RoleService || (me != nil && p.PeerID == me.PeerID) {
			continue
		}
		out = append(out, string(p.PeerID))
	}
	return out
}

// sendMail is send.
func (h *Hub) sendMail(ctx context.Context, delivery *service.PeerDelivery, req SendRequest) (SendResult, error) {
	if err := service.CheckMessage(req.Message, req.Question); err != nil {
		return SendResult{}, err
	}
	if req.Message == "" {
		return SendResult{}, routeErr(http.StatusUnprocessableEntity, "message is required")
	}
	to, err := recipients(req.To)
	if err != nil {
		return SendResult{}, err
	}
	expect := req.ExpectReply || req.Question != nil
	circle := strPtr(req.Circle)
	if req.Circle == "" {
		circle = h.mcpSendCircle(req.FromPeer, "")
	}

	if len(to) == 1 && to[0] == "*" {
		if expect || len(req.Cc) > 0 || len(req.Attachments) > 0 || req.InReplyTo != "" {
			return SendResult{}, routeErr(http.StatusUnprocessableEntity, `to "*" is an announcement: it takes no expect_reply, question, cc, attachments or in_reply_to; name the recipients instead`)
		}
		if delivery == nil {
			return SendResult{}, routeErr(http.StatusServiceUnavailable, "delivery not configured")
		}
		sent, failed := delivery.Broadcast(ctx, req.FromPeer, req.Message, nil, false)
		line := fmt.Sprintf("sent=%d failed=%d", len(sent), len(failed))
		if remote := h.broadcastAcross(ctx, req.FromPeer, req.Message); remote != nil {
			line += remote.String()
		}
		result := SendResult{Broadcast: line, Recipients: []MailDelivery{}}
		for _, name := range sent {
			result.Recipients = append(result.Recipients, MailDelivery{To: string(name), State: "delivered"})
		}
		for _, f := range failed {
			result.Recipients = append(result.Recipients, MailDelivery{To: string(f.PeerID), Error: f.Error})
		}
		return result, nil
	}
	// Each recipient keeps the circle it was named in: a circle: entry's
	// members resolve in that circle, and every other name in the send's.
	// A peer named twice (directly, through a circle, or again on cc) gets
	// one copy.
	seen := map[string]bool{}
	var names []string
	circles := map[string]*string{}
	add := func(name string, in *string) error {
		name = h.localAddress(name)
		key, err := h.mailKey(name, in)
		if err != nil || seen[key] {
			return err
		}
		seen[key] = true
		names, circles[name] = append(names, name), in
		return nil
	}
	for _, name := range to {
		if member, ok := strings.CutPrefix(name, "circle:"); ok {
			for _, id := range h.circleMembers(member, req.FromPeer) {
				if err := add(id, &member); err != nil {
					return SendResult{}, err
				}
			}
			continue
		}
		if name == "*" {
			return SendResult{}, routeErr(http.StatusUnprocessableEntity, `"*" is a recipient of its own: send to "*" alone`)
		}
		if err := add(name, circle); err != nil {
			return SendResult{}, err
		}
	}
	if len(names) == 0 {
		return SendResult{}, routeErr(http.StatusUnprocessableEntity, "no one to send to: the circle has no other online peer")
	}
	var cc []string
	for _, name := range req.Cc {
		name = h.localAddress(name)
		key, err := h.mailKey(name, circle)
		if err != nil {
			return SendResult{}, err
		}
		if !seen[key] {
			seen[key] = true
			cc = append(cc, name)
		}
	}
	if expect {
		// One ask's circle authorizes all of its recipients.
		circle = circles[names[0]]
		for _, name := range names[1:] {
			if derefString(circles[name]) != derefString(circle) {
				return SendResult{}, routeErr(http.StatusUnprocessableEntity, "a send expecting replies goes to one circle at a time")
			}
		}
	}

	var result SendResult
	switch {
	case expect && len(names) == 1:
		asked, err := h.openAsk(ctx, AskRequest{FromPeer: req.FromPeer, ToPeer: names[0], Text: req.Message, Question: req.Question,
			Attachments: req.Attachments, InReplyTo: req.InReplyTo, Circle: circle})
		if err != nil {
			return SendResult{}, err
		}
		sent := MailDelivery{To: names[0], MessageID: asked.MessageID, State: "delivered"}
		switch {
		case asked.Error != nil:
			// A cross-machine send whose outcome is unknown: the thread is
			// live and must not be resent.
			sent.DeliveryID, sent.State, sent.Note = asked.CorrelationID, "uncertain", *asked.Error
		case asked.Deferred:
			sent.State = "deferred"
		}
		if asked.Inbox != nil {
			sent.InboxItem = asked.Inbox.ItemID
		}
		result = SendResult{ThreadID: asked.CorrelationID, Recipients: []MailDelivery{sent}}
	case expect:
		if req.Question != nil || len(req.Attachments) > 0 || req.InReplyTo != "" {
			return SendResult{}, routeErr(http.StatusUnprocessableEntity, "a send expecting replies from several recipients carries text only: no question, attachments or in_reply_to")
		}
		many, err := h.openAskMany(ctx, AskManyRequest{FromPeer: req.FromPeer, ToPeers: names, Text: req.Message, Circle: circle, TimeoutSeconds: defaultInt(req.TimeoutSeconds, 300)})
		if err != nil {
			return SendResult{}, err
		}
		result = SendResult{ThreadID: many.ParentID}
		for _, child := range many.Children {
			sent := MailDelivery{To: child.Peer, State: "delivered"}
			switch {
			case child.Error != nil:
				sent.State, sent.Error = "", *child.Error
			case child.Deferred:
				sent.State = "deferred" // waiting in its inbox, as one recipient's would
			}
			result.Recipients = append(result.Recipients, sent)
		}
	default:
		thread := h.threadOf(ctx, req.InReplyTo)
		for _, name := range names {
			sent, _, err := h.notifyOne(ctx, delivery, notifyArgs{PeerName: name, Message: req.Message, Attachments: req.Attachments, InReplyTo: req.InReplyTo, Circle: derefString(circles[name])}, req.FromPeer)
			if err != nil {
				if len(names) == 1 {
					return SendResult{}, err
				}
				sent = MailDelivery{To: name, Error: err.Error()}
			}
			result.Recipients = append(result.Recipients, sent)
		}
		result.ThreadID = thread
	}
	// A copy waiting for a session with no native inbox may wait until
	// someone next uses that session: the sender is told so.
	for i, sent := range result.Recipients {
		if sent.Error == "" && (sent.State == "queued" || sent.State == "deferred") {
			result.Recipients[i].Note = h.turnEndNote(sent.To, circles[sent.To])
		}
	}
	// Cc: a copy each, on the same thread; a reply goes to the sender.
	// A copy of a send that opened a thread names it, and links to the
	// message the thread began with when there is one.
	if len(cc) > 0 {
		head := "(cc; sent to @" + strings.Join(h.mailNames(names), ", @")
		link := req.InReplyTo
		if result.ThreadID != "" && expect {
			head += "; thread " + result.ThreadID
			if len(result.Recipients) == 1 && result.Recipients[0].MessageID != "" {
				link = result.Recipients[0].MessageID
			}
		}
		head += ")\n"
		for _, name := range cc {
			sent, _, err := h.notifyOne(ctx, delivery, notifyArgs{PeerName: name, Message: head + req.Message, Attachments: req.Attachments, InReplyTo: link, Circle: derefString(circle)}, req.FromPeer)
			if err != nil {
				sent = MailDelivery{To: name, Error: err.Error()}
			}
			sent.State = firstNonempty(sent.State, "cc")
			result.Recipients = append(result.Recipients, sent)
		}
	}
	return result, nil
}

// turnEndNote is the note for mail queued to a session whose client refuses
// frames, or "" for any other recipient.
func (h *Hub) turnEndNote(name string, circle *string) string {
	p, err := h.reg.ResolvePeer(name, circle)
	if err != nil || p == nil || !service.RefusesFrames(p.Metadata) {
		return ""
	}
	return fmt.Sprintf("@%s receives it at its next turn end (%s)", p.DisplayName, service.NoInboxHint(string(p.Backend)))
}

// threadOf is the thread an earlier message belongs to: its ask's
// correlation id, or "" when it opened none.
func (h *Hub) threadOf(ctx context.Context, id string) string {
	if id == "" {
		return ""
	}
	if strings.HasPrefix(id, "msg-") && h.messages != nil {
		if msg, _ := h.messages.Get(ctx, id); msg != nil {
			return msg.CorrelationID
		}
		return ""
	}
	if _, ok := h.ask.asks.Get(id); ok {
		return id
	}
	return ""
}

// mailRef is the message a reply or forward acts on.
type mailRef struct {
	id     string // as given
	thread string // its ask's correlation id, or ""
	msg    *state.PeerMessage
	// sender is how to address its sender: a peer id, or "human", already
	// read (senderAddress, #1468).
	sender string
}

// resolveMail finds a message the caller received: msg-... must be addressed
// to the caller; anything else is an ask's correlation id the caller holds
// or held.
func (h *Hub) resolveMail(ctx context.Context, caller, id string) (mailRef, *proto.Peer, error) {
	id = strings.TrimPrefix(strings.TrimSpace(id), "#")
	if id == "" {
		return mailRef{}, nil, routeErr(http.StatusUnprocessableEntity, "message_id is required")
	}
	me, err := h.reg.ResolvePeer(caller, nil)
	if err != nil {
		return mailRef{}, nil, routeErr(http.StatusConflict, err.Error())
	}
	if strings.HasPrefix(id, "msg-") {
		if h.messages == nil {
			return mailRef{}, nil, routeErr(http.StatusServiceUnavailable, "message store not configured")
		}
		msg, err := h.messages.Get(ctx, id)
		if err != nil || msg == nil || me == nil || msg.PeerID != string(me.PeerID) {
			return mailRef{}, nil, routeErr(http.StatusNotFound, "no message "+id+" for you")
		}
		return mailRef{id: id, thread: msg.CorrelationID, msg: msg, sender: h.senderAddress(msg.FromPeerID, msg.FromName)}, me, nil
	}
	ask, ok := h.ask.asks.Get(id)
	if !ok {
		return mailRef{}, nil, routeErr(http.StatusNotFound, "no message or thread "+id)
	}
	if !inThread(ask, me) {
		return mailRef{}, nil, routeErr(http.StatusForbidden, "thread "+id+" is not yours: you neither sent it nor hold it")
	}
	return mailRef{id: id, thread: id, sender: h.senderAddress(string(ask.FromPeerID), string(ask.FromPeerName))}, me, nil
}

// senderAddress addresses a message's sender for a reply.
func (h *Hub) senderAddress(peerID, name string) string {
	if peerID != "" && (convLookup{h: h}).IsHuman(peerID) {
		return "human"
	}
	if peerID != "" && !proto.IsRemotePeerID(proto.PeerID(peerID)) {
		return peerID
	}
	// A recorded name is what a client typed (a /notify from_peer may be
	// "@name"): it is read here, the edge for a stored sender (#1468).
	return h.localAddress(firstNonempty(name, peerID))
}

// inThread reports whether me took part in ask: its asker, or a recipient
// now or before a hand-off.
func inThread(ask *service.Ask, me *proto.Peer) bool {
	if me == nil {
		return false
	}
	if ask.FromPeerID == me.PeerID || ask.ToPeerID == me.PeerID {
		return true
	}
	for _, hop := range ask.Delegations {
		if hop.FromPeerID == me.PeerID {
			return true
		}
	}
	return false
}

// replyableAsk is the ask on thread that me holds and can still reply on, if
// any: an open one, or the human's message that became mail at upgrade
// (closed, but a reply still reaches the human on its thread).
func (h *Hub) replyableAsk(thread string, me *proto.Peer) *service.Ask {
	if thread == "" || me == nil {
		return nil
	}
	ask, ok := h.ask.asks.Get(thread)
	if !ok || ask.ToPeerID != me.PeerID || (ask.Closed && ask.CloseReason != service.CloseMail) {
		return nil
	}
	return ask
}

// replyMail is reply.
func (h *Hub) replyMail(ctx context.Context, delivery *service.PeerDelivery, req ReplyRequest) (ReplyResult, error) {
	if err := service.CheckMessage(req.Message); err != nil {
		return ReplyResult{}, err
	}
	// withdraw=true: the sender withdraws what it sent (#1036, withdraw.go).
	// Only on request: a withdraw is never what a reply means by default.
	if req.Withdraw {
		if req.OptionID != nil {
			return ReplyResult{}, routeErr(http.StatusUnprocessableEntity, "withdraw takes a reason as message, not option_id")
		}
		closed, handled, err := h.replyOwn(ctx, req.FromPeer, req.MessageID, req.Message, req.Attachments)
		if err != nil {
			return ReplyResult{}, err
		}
		if !handled {
			return ReplyResult{}, routeErr(http.StatusUnprocessableEntity, "withdraw closes what you sent while it waits on its recipient; "+strings.TrimSpace(req.MessageID)+" is not that")
		}
		return ReplyResult{Outcome: closed, ThreadID: strings.TrimPrefix(strings.TrimSpace(req.MessageID), "#")}, nil
	}
	// The sender's plain reply on what it sent adds to it.
	if result, handled, err := h.followUpOwn(ctx, delivery, req); handled {
		return result, err
	}
	ref, me, err := h.resolveMail(ctx, req.FromPeer, req.MessageID)
	if err != nil {
		return ReplyResult{}, err
	}
	text := ""
	if req.Message != nil {
		text = *req.Message
	}
	from := req.FromPeer
	if ask, ok := h.ask.asks.Get(ref.thread); ok && ref.msg == nil && me != nil && ask.FromPeerID == me.PeerID {
		// An ask to itself: there is no one else to add to it for.
		return ReplyResult{}, routeErr(http.StatusUnprocessableEntity, "you sent thread "+ref.id+" to yourself; reply with withdraw=true to withdraw it")
	}
	if ask := h.replyableAsk(ref.thread, me); ask != nil {
		switch {
		case !ask.Closed && (req.OptionID != nil || (ask.Question != nil && text != "")):
			if _, err := h.answerDirect(ctx, AnswerRequest{CorrelationID: ask.CorrelationID, FromPeer: &from, OptionID: req.OptionID, Text: req.Message, Attachments: req.Attachments}); err != nil {
				return ReplyResult{}, err
			}
			return ReplyResult{Outcome: "answered", ThreadID: ask.CorrelationID}, nil
		case text != "" || len(req.Attachments) > 0:
			if _, err := h.ackDirect(ctx, AckRequest{CorrelationID: ask.CorrelationID, FromPeer: &from, Message: req.Message, Attachments: req.Attachments}); err != nil {
				return ReplyResult{}, err
			}
			return ReplyResult{Outcome: "replied", ThreadID: ask.CorrelationID}, nil
		default:
			return ReplyResult{}, routeErr(http.StatusUnprocessableEntity, "message or option_id is required")
		}
	}
	if req.OptionID != nil {
		return ReplyResult{}, routeErr(http.StatusConflict, "option_id answers an open question you hold; "+ref.id+" is not one")
	}
	if text == "" {
		return ReplyResult{}, routeErr(http.StatusUnprocessableEntity, "message is required")
	}
	sent, _, err := h.notifyOne(ctx, delivery, notifyArgs{PeerName: ref.sender, Message: text, Attachments: req.Attachments, InReplyTo: ref.id}, from)
	if err != nil {
		return ReplyResult{}, err
	}
	return ReplyResult{Outcome: "sent", ThreadID: ref.thread, Sent: &sent}, nil
}

// forwardMail is forward.
func (h *Hub) forwardMail(ctx context.Context, delivery *service.PeerDelivery, req ForwardRequest) (ForwardResult, error) {
	if err := service.CheckMessage(req.Note); err != nil {
		return ForwardResult{}, err
	}
	if strings.TrimSpace(req.To) == "" {
		return ForwardResult{}, routeErr(http.StatusUnprocessableEntity, "to is required")
	}
	req.To = h.localAddress(req.To) // read once, at the edge (#1468)
	ref, me, err := h.resolveMail(ctx, req.FromPeer, req.MessageID)
	if err != nil {
		return ForwardResult{}, err
	}
	from := req.FromPeer
	if ask := h.replyableAsk(ref.thread, me); ask != nil && !ask.Closed {
		delegated, err := h.delegateAsk(ctx, ask.CorrelationID, DelegateRequest{ToPeer: req.To, Note: req.Note, FromPeer: &from, Circle: h.mcpSendCircle(from, req.Circle)})
		if err != nil {
			return ForwardResult{}, err
		}
		return ForwardResult{Outcome: "delegated", ThreadID: ask.CorrelationID, Delegated: &delegated}, nil
	}
	if ref.msg == nil {
		if ask, ok := h.ask.asks.Get(ref.thread); ok && !ask.Closed {
			return ForwardResult{}, routeErr(http.StatusForbidden, "ask "+ref.id+" is not yours to forward: @"+string(ask.ToPeerName)+" holds it")
		}
		return ForwardResult{}, routeErr(http.StatusConflict, ref.id+" is closed: forward a message by its message_id")
	}
	head := "[forwarded by @" + firstNonempty(peerName(me), from) + ", from @" + firstNonempty(ref.msg.FromName, ref.msg.FromPeerID)
	if req.Note != "" {
		head += ": " + req.Note
	}
	// A quoted copy is new mail, linked to the message it forwards; it does
	// not join that message's thread.
	sent, _, err := h.notifyOne(ctx, delivery, notifyArgs{PeerName: req.To, Message: head + "]\n" + ref.msg.Text, Attachments: ref.msg.Attachments, InReplyTo: ref.id, Circle: req.Circle}, from)
	if err != nil {
		return ForwardResult{}, err
	}
	return ForwardResult{Outcome: "sent", Sent: &sent}, nil
}

func peerName(p *proto.Peer) string {
	if p == nil {
		return ""
	}
	return string(p.DisplayName)
}

// waitMail is wait: an ask's thread (wait_on_ack), a fan-out's parent (every
// child, within the one timeout), or a message the caller sent (its thread).
func (h *Hub) waitMail(ctx context.Context, req WaitRequest) (any, error) {
	if err := h.askOperationReady(); err != nil {
		return nil, err
	}
	id := strings.TrimPrefix(strings.TrimSpace(req.ID), "#")
	if id == "" {
		return nil, routeErr(http.StatusUnprocessableEntity, "id is required")
	}
	if strings.HasPrefix(id, "msg-") {
		if h.messages == nil {
			return nil, routeErr(http.StatusServiceUnavailable, "message store not configured")
		}
		msg, err := h.messages.Get(ctx, id)
		me, _ := h.reg.ResolvePeer(req.FromPeer, nil)
		if err != nil || msg == nil || me == nil || msg.FromPeerID != string(me.PeerID) {
			return nil, routeErr(http.StatusNotFound, "no message "+id+" from you")
		}
		if msg.CorrelationID == "" {
			return nil, errNothingToWaitOn
		}
		id = msg.CorrelationID
	}
	if h.ask.askMany.Exists(id) {
		return h.waitFanOut(ctx, id, req)
	}
	return h.waitOnAck(ctx, id, AskWaitRequest{PeerID: req.FromPeer, TimeoutSeconds: req.TimeoutSeconds})
}

// waitFanOut waits on each child of a fan-out in turn, all within the one
// timeout, then returns the fan-out's result.
func (h *Hub) waitFanOut(ctx context.Context, parentID string, req WaitRequest) (map[string]any, error) {
	status, _ := h.ask.askMany.Status(ctx, parentID, time.Time{})
	if asker, _ := status["from_peer"].(string); asker != "" && !h.samePeer(asker, req.FromPeer) {
		return nil, routeErr(http.StatusForbidden, map[string]any{"error": "not_the_asker", "correlation_id": parentID, "asker": asker})
	}
	timeout := askWaitDefaultSeconds
	if req.TimeoutSeconds != nil {
		timeout = time.Duration(*req.TimeoutSeconds * float64(time.Second))
	}
	deadline := time.Now().Add(max(timeout, 0))
	children, _ := status["children"].([]map[string]any)
	for _, child := range children {
		cid, _ := child["correlation_id"].(*string)
		if cid == nil {
			continue
		}
		left := time.Until(deadline)
		if left <= 0 {
			break
		}
		if _, err := h.ask.asks.WaitForResolution(ctx, *cid, left, true); err != nil && !errors.Is(err, service.ErrAskNotFound) {
			return nil, routeErr(http.StatusInternalServerError, err.Error())
		}
	}
	return h.askManyResult(ctx, parentID)
}

// samePeer reports whether a and b name one peer.
func (h *Hub) samePeer(a, b string) bool {
	if a == b {
		return true
	}
	pa, _ := h.reg.ResolvePeer(a, nil)
	pb, _ := h.reg.ResolvePeer(b, nil)
	return pa != nil && pb != nil && pa.PeerID == pb.PeerID
}

type mcpSendArgs struct {
	To          any              `json:"to" jsonschema:"Who receives it: a peer name, a list of names, human for the user, * for every eligible peer in your circle, or circle:<name>"`
	Message     string           `json:"message" jsonschema:"The message"`
	Cc          []string         `json:"cc,omitempty" jsonschema:"Peers who get a copy; a reply still goes to you only"`
	InReplyTo   string           `json:"in_reply_to,omitempty" jsonschema:"The message this replies to, by message_id; shown as a reply link. To answer a message, prefer reply"`
	ExpectReply bool             `json:"expect_reply,omitempty" jsonschema:"You need an answer: the send opens a thread you can wait on, and a send to human counts as needing them until they reply"`
	Question    map[string]any   `json:"question,omitempty" jsonschema:"A structured question (choice or approval); implies expect_reply"`
	Attachments []map[string]any `json:"attachments,omitempty"`
	Circle      string           `json:"circle,omitempty" jsonschema:"Circle scope for resolving names"`
}
type mcpReplyArgs struct {
	MessageID   string           `json:"message_id" jsonschema:"The message you are answering (msg-...), or a thread id"`
	Message     *string          `json:"message,omitempty" jsonschema:"Your reply. To decline, reply with the reason"`
	OptionID    *string          `json:"option_id,omitempty" jsonschema:"The option you choose, for a structured question"`
	Attachments []map[string]any `json:"attachments,omitempty"`
	Withdraw    bool             `json:"withdraw,omitempty" jsonschema:"On a message you sent: withdraw it, with message as the reason, once it no longer needs its recipient. Without it, your reply adds to what you sent"`
}
type mcpForwardArgs struct {
	MessageID string `json:"message_id" jsonschema:"The message to hand on (msg-...)"`
	To        string `json:"to" jsonschema:"The better-placed peer"`
	Note      string `json:"note,omitempty" jsonschema:"Why, shown to the new recipient"`
	Circle    string `json:"circle,omitempty"`
}
type mcpWaitMailArgs struct {
	ID             string `json:"id" jsonschema:"The thread_id send returned, or the message_id of a message you sent with expect_reply"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"How long to block (default 600)"`
}
type mcpInboxArgs struct {
	Unread bool   `json:"unread,omitempty" jsonschema:"Only messages not yet read"`
	From   string `json:"from,omitempty" jsonschema:"Only messages from this sender (a name, or human)"`
	Limit  int    `json:"limit,omitempty" jsonschema:"Maximum messages, newest first (default 20, at most 500)"`
	Cursor string `json:"cursor,omitempty" jsonschema:"the next_cursor of the previous page, for older messages"`
}

func registerMCPMailTools(srv *mcp.Server, h *Hub, delivery *service.PeerDelivery) {
	addMCPTool(srv, "send", "Send mail to a peer, several peers, or the human (to=human). Contact peers only when their context or ownership materially helps; they may be occupied. Add expect_reply=true when you need an answer (then wait(thread_id) if you must block). Returns each recipient's message_id and the thread_id.", func(ctx context.Context, caller string, a mcpSendArgs) (string, error) {
		result, err := h.sendMail(ctx, delivery, SendRequest{FromPeer: caller, To: a.To, Message: a.Message, Cc: a.Cc, InReplyTo: a.InReplyTo, ExpectReply: a.ExpectReply, Question: a.Question, Attachments: a.Attachments, Circle: a.Circle})
		if err != nil {
			return "", err
		}
		return sendToolResult(result), nil
	})
	addMCPTool(srv, "reply", "Reply to a message you received, by its message_id: it goes to the sender on the message's thread. option_id answers a structured question. To decline, reply with the reason. Nothing needs closing: reply only when a reply is useful. On a message you sent (its message_id or thread_id), reply adds to it, and the thread stays open; withdraw=true withdraws it instead, with your message as the reason.", func(ctx context.Context, caller string, a mcpReplyArgs) (string, error) {
		result, err := h.replyMail(ctx, delivery, ReplyRequest{FromPeer: caller, MessageID: a.MessageID, Message: a.Message, OptionID: a.OptionID, Attachments: a.Attachments, Withdraw: a.Withdraw})
		if err != nil {
			return "", err
		}
		switch result.Outcome {
		case "answered", "replied":
			return result.Outcome + " on thread " + result.ThreadID, nil
		case service.ResolutionWithdrawn, service.ResolutionResolved:
			return result.Outcome + " " + result.ThreadID + ": it no longer waits on its recipient", nil
		case "added":
			return "added to " + result.ThreadID + ": " + mailLine(*result.Sent), nil
		}
		return "sent " + mailLine(*result.Sent), nil
	})
	addMCPTool(srv, "forward", "Hand a message you received to a better-placed peer. A message that expects a reply keeps its thread, and the reply still reaches the original sender.", func(ctx context.Context, caller string, a mcpForwardArgs) (string, error) {
		result, err := h.forwardMail(ctx, delivery, ForwardRequest{FromPeer: caller, MessageID: a.MessageID, To: a.To, Note: a.Note, Circle: a.Circle})
		if err != nil {
			return "", err
		}
		return forwardToolResult(result), nil
	})
	addMCPTool(srv, "wait", "Block until the reply to a send with expect_reply arrives (for a send to several peers, until each has replied), or until the timeout. Returns the reply, or status pending.", func(ctx context.Context, caller string, a mcpWaitMailArgs) (string, error) {
		timeout := float64(defaultInt(a.TimeoutSeconds, 600))
		result, err := h.waitMail(ctx, WaitRequest{FromPeer: caller, ID: a.ID, TimeoutSeconds: &timeout})
		return jsonResult(result), err
	})
	addMCPTool(srv, "inbox", "List messages you received, newest first, each with its message_id and a preview.", func(ctx context.Context, caller string, a mcpInboxArgs) (string, error) {
		self, err := h.mcpCallerPeer(caller, "inbox")
		if err != nil {
			return "", err
		}
		limit := defaultInt(a.Limit, 20)
		result, err := h.listMessages(ctx, string(self.PeerID), a.Unread, a.From, messagePage{Limit: &limit, Cursor: a.Cursor})
		return jsonResult(result), err
	})
	addMCPTool(srv, "read", "Open one message you received by message_id; marks it read (the sender sees it was read) unless peek.", func(ctx context.Context, caller string, a mcpReadMessageArgs) (string, error) {
		if err := required("message_id", a.MessageID); err != nil {
			return "", err
		}
		self, err := h.mcpCallerPeer(caller, "read")
		if err != nil {
			return "", err
		}
		view, err := h.readMessage(ctx, a.MessageID, self.PeerID, a.Peek)
		if err != nil {
			return "", err
		}
		return formatMessage(view), nil
	})
}

// mailLine is one recipient's outcome as a tool reports it.
func mailLine(d MailDelivery) string {
	out := firstNonempty(d.MessageID, d.InboxItem, d.DeliveryID, "?") + " to @" + d.To
	if d.Error != "" {
		return out + " failed: " + d.Error
	}
	state := strings.ReplaceAll(d.State, "_", " ")
	if d.Note != "" {
		return out + " " + state + ": " + d.Note
	}
	if state != "" {
		out += " (" + state + ")"
	}
	return out
}

// forwardToolResult is the forward tool's text: a delegation names the
// thread and carries any warning (an uncertain delivery to another machine:
// do not forward again).
func forwardToolResult(r ForwardResult) string {
	if r.Delegated == nil {
		text := "forwarded " + mailLine(*r.Sent)
		if r.Sent.State == "uncertain" {
			// A quoted copy is new mail each time: forwarding it again could
			// land a second copy.
			text += "; do not forward it again"
		}
		return text
	}
	text := fmt.Sprintf("forwarded thread %s to @%s; the reply goes to the original sender", r.ThreadID, r.Delegated.DelegatedTo)
	if w := r.Delegated.Warning; w != "" {
		text += "; " + w
	}
	return text
}

func sendToolResult(r SendResult) string {
	if r.Broadcast != "" {
		return r.Broadcast
	}
	lines := make([]string, 0, len(r.Recipients)+1)
	for _, d := range r.Recipients {
		lines = append(lines, mailLine(d))
	}
	if r.ThreadID != "" {
		lines = append(lines, "thread_id="+r.ThreadID)
	}
	return strings.Join(lines, "\n")
}
