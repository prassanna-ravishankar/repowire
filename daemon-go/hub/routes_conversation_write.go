package hub

// POST /conversation (#740 step 2, chat-activity-gateway section 2a): the
// human's front door, which works like email: Send, Reply and Forward, as often
// as they like, with no ask/notify choice (Prass, ask-69a8c432).
//   - Send: mail to the viewed peer (or, in the Every agent view, the
//     orchestrator). It opens nothing; it reads sent, then read.
//   - Reply: in_reply_to. A reply to an open ask the human holds answers it
//     (the #734 rule); any other reply is mail on the item's thread.
//   - Forward: forward names an item and to an agent. An open ask the human
//     holds is delegated (its answer still goes to its asker, and the human
//     gets a copy, Inbox.ccForwarded); anything else is sent on, quoted.
// Retries are safe: an idempotency key returns the first result.

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/service/conversation"
	"github.com/repowire/repowire/daemon-go/state"
)

// ConversationPostRequest is POST /conversation.
type ConversationPostRequest struct {
	Text           string           `json:"text"`
	To             string           `json:"to"`
	InReplyTo      string           `json:"in_reply_to"`
	IdempotencyKey string           `json:"idempotency_key"`
	Attachments    []map[string]any `json:"attachments"`
	// Surface is where the human wrote it ("ios", "dashboard", ...): stored
	// as the message's surface, and where answers to it are pushed back.
	Surface string `json:"surface"`
	// Forward names an item (inb- or msg-) to pass to to, with text as the
	// human's note.
	Forward string `json:"forward"`
	// ForwardRef names the item to forward by the surface message that
	// rendered it (a Telegram message id), with surface; for a surface that
	// knows its own messages, not the daemon's ids.
	ForwardRef string `json:"forward_ref"`
	// Ref is the surface's own id for the human's message (a Telegram
	// message id), so an agent's answer is threaded under it there.
	Ref string `json:"ref"`
}

// ConversationPostResponse is its result.
type ConversationPostResponse struct {
	OK       bool   `json:"ok"`
	ID       string `json:"id"`
	Peer     string `json:"peer"`
	Answered string `json:"answered,omitempty"`
	// Forwarded is how a forward went: "delegated" (the open ask moved) or
	// "sent" (a new send quoting the item).
	Forwarded string `json:"forwarded,omitempty"`
	// KeptAsk names the human's open ask a cross-machine forward copied
	// without handing it off (#812): the copy went to the agent, the ask
	// is still the human's to answer. Surfaces say "Copy sent to @x;
	// still yours to answer".
	KeptAsk       string `json:"kept_ask,omitempty"`
	CorrelationID string `json:"correlation_id,omitempty"`
	// Replied says the message went out as a reply on the thread of the
	// item it answers, with nothing opened (#994).
	Replied bool `json:"replied,omitempty"`
	// MessageID is the agent's copy of the message (msg-…).
	MessageID string `json:"message_id,omitempty"`
	Duplicate bool   `json:"duplicate"`
	// Warning says a send was accepted with an outcome not yet known.
	Warning string `json:"warning,omitempty"`
}

// idempotencyTTL is how long a key returns its first result.
const idempotencyTTL = 24 * time.Hour

// sendOnce remembers each idempotency key's first result for a day. It is
// kept in memory: a retry comes within seconds or minutes, and a daemon
// restart forgets the keys. Expired keys are dropped when a new one is
// added, never on a timer.
type sendOnce struct {
	mu   sync.Mutex
	keys map[string]*sentKey
	now  func() time.Time
}

type sentKey struct {
	done   chan struct{}
	at     time.Time
	result ConversationPostResponse
	err    error
}

// claim returns the key's entry and whether the caller sends: false means
// another request has it (wait on done, then reuse its result).
func (s *sendOnce) claim(key string) (*sentKey, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if e, ok := s.keys[key]; ok && now.Sub(e.at) < idempotencyTTL {
		return e, false
	}
	for k, e := range s.keys {
		if now.Sub(e.at) >= idempotencyTTL {
			delete(s.keys, k)
		}
	}
	e := &sentKey{done: make(chan struct{}), at: now}
	s.keys[key] = e
	return e, true
}

// finish records the result; a failed send frees the key for a retry.
func (s *sendOnce) finish(key string, e *sentKey, result ConversationPostResponse, err error) {
	e.result, e.err = result, err
	if err != nil {
		s.mu.Lock()
		if s.keys[key] == e {
			delete(s.keys, key)
		}
		s.mu.Unlock()
	}
	close(e.done)
}

func (h *Hub) handleConversationPost(w http.ResponseWriter, r *http.Request) {
	if !h.inboxReady(w) {
		return
	}
	var req ConversationPostRequest
	if !readJSONBody(w, r, &req) {
		return
	}
	req.IdempotencyKey = strings.TrimSpace(req.IdempotencyKey)
	req.To = h.localAddress(req.To)
	if req.ForwardRef != "" {
		if req.Forward != "" || req.Surface == "" {
			writeJSONError(w, http.StatusBadRequest, "forward_ref takes surface, and not forward")
			return
		}
		// The message itself, not its thread: forwarding a note filed under
		// an open ask forwards the note, it does not move the ask.
		item, err := h.inbox.RenderedAs(r.Context(), req.Surface, req.ForwardRef)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if item == nil {
			writeJSONError(w, http.StatusNotFound, "no inbox item rendered as "+req.Surface+":"+req.ForwardRef)
			return
		}
		req.Forward = item.ID
	}
	switch {
	case req.IdempotencyKey == "" || len(req.IdempotencyKey) > 128:
		writeJSONError(w, http.StatusBadRequest, "idempotency_key is required (at most 128 bytes); reuse it on a retry")
		return
	case strings.TrimSpace(req.Text) == "" && len(req.Attachments) == 0 && req.Forward == "":
		writeJSONError(w, http.StatusBadRequest, "text is required")
		return
	case req.Forward != "" && (strings.TrimSpace(req.To) == "" || req.To == conversation.AllPeers):
		writeJSONError(w, http.StatusBadRequest, "a forward names the agent it goes to: to is required")
		return
	case req.Forward != "" && req.InReplyTo != "":
		writeJSONError(w, http.StatusBadRequest, "forward and in_reply_to cannot be combined")
		return
	}
	if writeTextTooLong(w, service.CheckMessage(req.Text)) {
		return
	}
	if err := service.CheckInReplyTo(req.InReplyTo); err != nil {
		writeJSONError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if req.To == conversation.AllPeers {
		req.To = "" // the Every agent view names no peer
	}
	var entry *sentKey
	for {
		var mine bool
		entry, mine = h.sent.claim(req.IdempotencyKey)
		if mine {
			break
		}
		select {
		case <-entry.done:
		case <-r.Context().Done():
			return
		}
		if entry.err == nil {
			result := entry.result
			result.Duplicate = true
			writeJSON(w, http.StatusOK, result)
			return
		}
		// That attempt failed and freed the key: claim it again.
	}
	rec := &statusRecorder{ResponseWriter: w}
	var (
		result ConversationPostResponse
		err    error
	)
	func() {
		// The key is released whatever happens, a panic included, so a
		// retry never waits on a send that is gone.
		finished := false
		defer func() {
			if !finished {
				h.sent.finish(req.IdempotencyKey, entry, ConversationPostResponse{}, routeErr(http.StatusInternalServerError, "send failed"))
			}
		}()
		// The send outlives the request: a phone that drops mid-send retries
		// with the key and must find this send's result.
		result, err = h.conversationPost(context.WithoutCancel(r.Context()), rec, req)
		if err == nil && rec.status != 0 {
			// The notify path wrote its own error response.
			err = routeErr(rec.status, "send failed")
		}
		h.sent.finish(req.IdempotencyKey, entry, result, err)
		finished = true
	}()
	switch {
	case rec.status != 0:
	case err != nil:
		writeRouteError(w, err)
	default:
		writeJSON(w, http.StatusOK, result)
	}
}

// statusRecorder notes whether a handler helper already wrote a response.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (h *Hub) conversationPost(ctx context.Context, w http.ResponseWriter, req ConversationPostRequest) (ConversationPostResponse, error) {
	human, _ := h.humanPeer()
	if human == "" {
		return ConversationPostResponse{}, routeErr(http.StatusServiceUnavailable, "the human peer is not registered")
	}
	ix, err := h.convIndex(ctx)
	if err != nil {
		return ConversationPostResponse{}, err
	}
	// A reply to an open ask the human holds answers it (#734), a photo
	// alone included.
	if req.InReplyTo != "" && (strings.TrimSpace(req.Text) != "" || len(req.Attachments) > 0) {
		if item := h.askAnsweredBy(ctx, req.InReplyTo); item != nil && h.addressesAsker(AskRequest{ToPeer: req.To}, item) {
			result, err := h.replyToInboxItem(ctx, item, InboxReplyRequest{Surface: req.Surface, Text: req.Text, Attachments: req.Attachments})
			if err != nil {
				return ConversationPostResponse{}, err
			}
			action, _ := result["action"].(string)
			cid, _ := result["correlation_id"].(string)
			if action == "replied" {
				// The ask closed meanwhile: the reply went out as mail on
				// its thread.
				mid, _ := result["message_id"].(string)
				peer := ix.place[item.ID]
				if peer == "" {
					peer = item.FromPeerID
				}
				resp := ConversationPostResponse{OK: true, ID: item.ID, Peer: peer, Replied: true, MessageID: mid}
				// The sent item is the one that carries a caveat (#1435).
				if sent, _ := result["sent_item"].(string); sent != "" {
					resp.ID = sent
				}
				resp.Warning, _ = result["warning"].(string)
				return resp, nil
			}
			peer := ix.place[item.ID]
			if peer == "" {
				peer = item.FromPeerID
			}
			return ConversationPostResponse{OK: true, ID: item.ID, Peer: peer, Answered: action, CorrelationID: cid}, nil
		}
	}
	if req.Forward != "" {
		return h.conversationForward(ctx, ix, human, req)
	}
	to, err := h.conversationTarget(ctx, ix, req)
	if err != nil {
		return ConversationPostResponse{}, err
	}
	return h.humanSend(ctx, human, to, req.Text, req.Attachments, req.InReplyTo, req.Surface, req.Ref)
}

// humanSend sends the human's message to an agent as mail: a message,
// linked to the item it replies to (in_reply_to) when it is a reply, which
// places it on that item's thread and quotes it to the agent (#994). It opens
// nothing: no ask, no ack, no Stop reminder. Its state is sent, then read
// once the agent has it. An agent with no live connection gets it when it is
// back (queued). An agent on another machine gets it as mail too
// (humanMail).
func (h *Hub) humanSend(ctx context.Context, human proto.PeerID, to, text string, attachments []map[string]any, inReplyTo, surface, ref string) (ConversationPostResponse, error) {
	if _, _, err := h.remoteAddress(ctx, to); err == nil || proto.IsRemotePeerID(proto.PeerID(to)) {
		return h.humanMail(ctx, human, to, text, attachments, inReplyTo, surface, ref)
	}
	if h.messaging == nil {
		return ConversationPostResponse{}, routeErr(http.StatusServiceUnavailable, "messaging not configured")
	}
	result, deliveryID, err := h.messaging.notifyTraced(ctx, service.NotifyParams{
		FromPeer: string(human), ToPeer: to, Text: text, Attachments: attachments,
		InReplyTo: inReplyTo, BypassCircle: true, Surface: surface, SurfaceRef: ref,
	})
	switch {
	case err == nil:
	case isTransportUnavailable(err):
		return ConversationPostResponse{}, routeErr(http.StatusServiceUnavailable, "@"+to+" has no live connection")
	case errors.Is(err, service.ErrQueueUnavailable) && !errors.Is(err, service.ErrReceiptLost):
		// The store failed and nothing was delivered: retry later. The iOS app
		// resends on a 503, so a message that may have landed never gets one.
		return ConversationPostResponse{}, routeErr(http.StatusServiceUnavailable, err.Error())
	case errors.As(err, new(*proto.NotAddressableError)):
		return ConversationPostResponse{}, routeErr(http.StatusConflict, err.Error())
	case strings.HasPrefix(err.Error(), "Unknown peer"):
		return ConversationPostResponse{}, routeErr(http.StatusNotFound, err.Error())
	case strings.HasPrefix(err.Error(), "Ambiguous peer name"):
		return ConversationPostResponse{}, routeErr(http.StatusConflict, err.Error())
	default:
		return ConversationPostResponse{}, routeErr(http.StatusUnprocessableEntity, err.Error())
	}
	resp := ConversationPostResponse{OK: true, Peer: to, Replied: inReplyTo != "", MessageID: result.MessageID}
	if id, peer := h.sentItem(ctx, deliveryIfEmpty(result.DeliveryID, deliveryID)); id != "" {
		resp.ID, resp.Peer = id, peer
	}
	return resp, nil
}

// humanMail sends the human's message to an agent on another machine as
// mail (#798), as Send is here: a note through /remote/notify that opens
// nothing, never an ask. The human's send is in their conversation once the
// other machine took it, and reads read once its agent has it: on the
// create receipt, or pushed later through /remote/settled (#1137). Its
// attachments are uploaded to the other machine first, all or nothing, as
// an agent's send's are (#1134). The send is recorded before it goes, as an
// ask's envelope is, so a read receipt that comes back before the create
// answers finds it (#1150); one refused then reads Not delivered, with the
// reason the error gives.
func (h *Hub) humanMail(ctx context.Context, human proto.PeerID, to, text string, attachments []map[string]any, inReplyTo, surface, ref string) (ConversationPostResponse, error) {
	if h.remote == nil {
		return ConversationPostResponse{}, routeErr(http.StatusServiceUnavailable, "cross-machine messages need the relay")
	}
	name, machine := "", ""
	if m, peerID, ok := proto.ParseRemotePeerID(proto.PeerID(to)); ok {
		name, machine = peerID, m
	} else {
		var err error
		if name, machine, err = h.remoteAddress(ctx, to); err != nil {
			return ConversationPostResponse{}, err
		}
	}
	_, from, err := h.remoteCaller(string(human), false, true)
	if err != nil {
		return ConversationPostResponse{}, err
	}
	target, epoch, err := h.resolveRemote(ctx, from, name, machine)
	if err != nil {
		return ConversationPostResponse{}, err
	}
	refs, err := h.shipAttachments(ctx, from, machine, target, attachments)
	if err != nil {
		return ConversationPostResponse{}, err // nothing was sent
	}
	id := newRemoteID("notif")
	peer := &proto.Peer{PeerID: proto.RemotePeerID(machine, target.PeerID), DisplayName: proto.DisplayName(remoteName(machine, target))}
	if h.inbox != nil {
		h.inbox.RecordOutboundNotify(ctx, id, peer, text, surface, ref, inReplyTo)
	}
	_, outcome, read, err := h.sendRemoteNote(ctx, from, machine, target, epoch, id, text, "", inReplyTo, refs)
	if err != nil {
		if h.inbox != nil {
			h.inbox.RecordSendFailed(ctx, id, err.Error())
		}
		return ConversationPostResponse{}, err // refused: nothing was sent
	}
	if read && h.inbox != nil {
		// Read during delivery, as the create receipt says (#1137); a read
		// pushed before this answer found the send recorded already.
		h.inbox.MarkSentRead(ctx, id)
	}
	resp := ConversationPostResponse{OK: true, Peer: string(peer.PeerID), Replied: inReplyTo != ""}
	if outcome == "uncertain" {
		// It may have landed: accepted, and a retry under the same key is
		// answered from this result, never sent again.
		resp.Warning = "delivery to " + string(peer.DisplayName) + " is uncertain; do not resend"
	}
	if item, p := h.sentItem(context.WithoutCancel(ctx), id); item != "" { // found even if the caller left
		resp.ID, resp.Peer = item, p
	}
	h.markUncertain(ctx, resp)
	return resp, nil
}

// markUncertain puts a send's caveat on the item its answer names, before
// the answer goes, so every read of that item carries it (#1435).
func (h *Hub) markUncertain(ctx context.Context, resp ConversationPostResponse) {
	if resp.Warning != "" && h.inbox != nil {
		h.inbox.MarkSentUncertain(context.WithoutCancel(ctx), resp.ID, resp.Warning)
	}
}

// conversationForward passes an item to another agent. An open ask the human
// holds is delegated: it keeps its correlation id and its answer goes to its
// asker, with a copy to the human. Anything else is sent on as a new send
// that quotes it and links back to it. A held ask from an agent on another
// machine is delegated here too: its answer settles back to that machine.
// A held text ask forwarded to an agent on another machine is delegated
// there (#812); one with attachments or a question goes as a quoted copy
// and stays the human's (kept_ask).
func (h *Hub) conversationForward(ctx context.Context, ix convIndex, human proto.PeerID, req ConversationPostRequest) (ConversationPostResponse, error) {
	to := req.To
	// An agent on another machine: an open text ask the human holds is
	// delegated there; anything else is sent on, quoted, as the human's
	// cross-machine send.
	_, _, remoteErr := h.remoteAddress(ctx, to)
	remote := remoteErr == nil
	if p := h.senderPeer(&to); !remote && p != nil {
		if p.PeerID == human {
			return ConversationPostResponse{}, routeErr(http.StatusUnprocessableEntity, "forward to an agent, not to yourself")
		}
		to = string(p.PeerID)
	}
	held := h.heldAsk(ctx, req.Forward, human)
	if item := held; item != nil && (!remote || h.delegableAcross(item.CorrelationID)) {
		from := string(human)
		delegated, err := h.delegateAsk(ctx, item.CorrelationID, DelegateRequest{ToPeer: to, Note: strings.TrimSpace(req.Text), FromPeer: &from, asHuman: true,
			uncertain: func(ctx context.Context, warning string) {
				h.markUncertain(ctx, ConversationPostResponse{ID: item.ID, Warning: warning})
			}})
		if err != nil {
			return ConversationPostResponse{}, err
		}
		peer := ix.place[item.ID]
		if peer == "" {
			peer = item.FromPeerID
		}
		// An uncertain delivery to another machine stays delegated, and says so.
		// Its caveat was recorded under the ask's claim (uncertain).
		return ConversationPostResponse{OK: true, ID: item.ID, Peer: peer, Forwarded: "delegated", CorrelationID: item.CorrelationID, Warning: delegated.Warning}, nil
	}
	from, body, err := h.forwardedBody(ctx, req.Forward)
	if err != nil {
		return ConversationPostResponse{}, err
	}
	head := "Forwarded from @" + from + ":\n"
	if note := strings.TrimSpace(req.Text); note != "" {
		head = note + "\n\n" + head
	}
	text := head + quoteLines(clipForQuote(body, service.MessageTextLimit-len(head)))
	// Like an email Fwd, it starts a new thread in the recipient's
	// conversation: no in_reply_to, so it neither sits under the original nor
	// answers an ask the original points at.
	resp, err := h.humanSend(ctx, human, to, text, req.Attachments, "", req.Surface, req.Ref)
	if err != nil {
		return ConversationPostResponse{}, err
	}
	resp.Forwarded = "sent"
	if held != nil {
		resp.KeptAsk = held.CorrelationID
	}
	return resp, nil
}

// delegableAcross reports whether the ask cid can be delegated to another
// machine: a text ask (only text crosses). Any other the human forwards
// there goes as a quoted copy, and stays theirs (kept_ask).
func (h *Hub) delegableAcross(cid string) bool {
	ask, ok := h.ask.asks.Get(cid)
	return ok && textOnlyAcross(ask)
}

// forwardedBody is who wrote an item and its full text: an inbox item or a
// peer message. 404 for anything else.
func (h *Hub) forwardedBody(ctx context.Context, id string) (from, body string, err error) {
	switch {
	case strings.HasPrefix(id, "inb-"):
		if it, err := h.inbox.Get(ctx, id); err != nil {
			return "", "", err
		} else if it != nil {
			from = it.FromName
			if it.Direction == state.InboxOut {
				from = "human"
			}
			return from, it.Text, nil
		}
	case strings.HasPrefix(id, "msg-"):
		if m, err := h.store.PeerMessage(ctx, id); err != nil {
			return "", "", err
		} else if m != nil {
			from = m.FromName
			if (convLookup{h: h}).IsHuman(m.FromPeerID) {
				from = "human"
			}
			return from, m.Text, nil
		}
	}
	return "", "", routeErr(http.StatusNotFound, "no item "+id+" to forward")
}

// heldAsk is the inbox item named id when it is an ask the human holds now
// (any kind: text, choice or acknowledge), else nil.
func (h *Hub) heldAsk(ctx context.Context, id string, human proto.PeerID) *state.InboxItem {
	if !strings.HasPrefix(id, "inb-") {
		return nil
	}
	item, err := h.inbox.Get(ctx, id)
	if err != nil || item == nil || item.Direction != state.InboxIn || item.Kind != "ask" || item.CorrelationID == "" {
		return nil
	}
	if ask, ok := h.ask.asks.Get(item.CorrelationID); !ok || ask.Closed || ask.ToPeerID != human {
		return nil
	}
	return item
}

// clipForQuote cuts text so its quoted form ("> " per line) fits in limit
// bytes, marking the cut.
func clipForQuote(text string, limit int) string {
	quoted := func(t string) int { return len(t) + 2*(strings.Count(t, "\n")+1) }
	if limit <= 0 || quoted(text) <= limit {
		return text
	}
	const mark = "\n[… cut]"
	for len(text) > 0 && quoted(text)+len(mark)+2 > limit {
		text = text[:len(text)*9/10]
	}
	return strings.ToValidUTF8(text, "") + mark
}

// quoteLines prefixes each line with "> ".
func quoteLines(text string) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	for i, line := range lines {
		lines[i] = "> " + line
	}
	return strings.Join(lines, "\n")
}

// sentItem is the human's own item for a delivery (a notify's delivery id or
// an ask's correlation id), and the conversation it is in.
func (h *Hub) sentItem(ctx context.Context, traceID string) (id, peer string) {
	ix, err := h.convIndex(ctx)
	if err != nil {
		return "", ""
	}
	for _, r := range ix.rows {
		if r.Direction == state.InboxOut && r.TraceID == traceID {
			return r.ID, ix.place[r.ID]
		}
	}
	return "", ""
}

// conversationTarget is who a message goes to: the peer named, else the
// conversation of the item it replies to, else the orchestrator (the Every
// agent view). A peer named explicitly wins, as on POST /ask: a reply
// addressed to someone else is a message to them.
func (h *Hub) conversationTarget(ctx context.Context, ix convIndex, req ConversationPostRequest) (string, error) {
	if req.To != "" {
		// An agent on another machine (name@machine): the send goes there
		// as the human's cross-machine ask (rfcs/machines.md).
		if _, _, err := h.remoteAddress(ctx, req.To); err == nil {
			return req.To, nil
		}
		to := req.To
		if p := h.senderPeer(&to); p != nil {
			if human, _ := h.humanPeer(); p.PeerID == human {
				return "", routeErr(http.StatusUnprocessableEntity, "the human cannot message themselves; name an agent")
			}
			return string(p.PeerID), nil
		}
		return req.To, nil // unknown: the send says 404
	}
	if req.InReplyTo != "" {
		if peer := h.replyPeer(ctx, ix, req.InReplyTo); peer != "" {
			return peer, nil
		}
	}
	var live, known []*proto.Peer
	for _, p := range h.ask.reg.GetAllPeers() {
		if p.Role != proto.RoleOrchestrator {
			continue
		}
		known = append(known, p)
		if p.Status == proto.StatusOnline || p.Status == proto.StatusBusy {
			live = append(live, p)
		}
	}
	pick := live
	if len(pick) == 0 {
		pick = known
	}
	if len(pick) == 0 {
		return "", routeErr(http.StatusConflict, map[string]any{
			"error": "no_orchestrator", "hint": "No orchestrator is registered: name a peer with to.",
		})
	}
	sort.Slice(pick, func(a, b int) bool { return pick[a].PeerID < pick[b].PeerID })
	return string(pick[0].PeerID), nil
}

// replyPeer is the conversation an item belongs to, by inbox id, message id,
// or the correlation id of an item in the human's inbox. "" when unknown.
func (h *Hub) replyPeer(ctx context.Context, ix convIndex, ref string) string {
	if peer := ix.place[ref]; peer != "" {
		return peer
	}
	for _, r := range ix.rows {
		if r.CorrelationID == ref {
			return ix.place[r.ID]
		}
	}
	if strings.HasPrefix(ref, "msg-") {
		if m, err := h.store.PeerMessage(ctx, ref); err == nil && m != nil {
			if look := (convLookup{h: h}); look.IsHuman(m.FromPeerID) || (m.FromPeerID == "" && look.IsHuman(m.FromName)) {
				return m.PeerID
			}
			return m.FromPeerID
		}
	}
	return ""
}
