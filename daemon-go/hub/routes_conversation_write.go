package hub

// POST /conversation (#740 step 2, chat-activity-gateway section 2a): the
// human's front door. A message to the viewed peer (or, in the Every agent
// view, the orchestrator), sent as a notify; or, when it replies to an open
// ask the human holds, the answer to that ask (the #734 rule). Retries are
// safe: an idempotency key returns the first result.

import (
	"context"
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
}

// ConversationPostResponse is its result.
type ConversationPostResponse struct {
	OK            bool   `json:"ok"`
	ID            string `json:"id"`
	Peer          string `json:"peer"`
	Answered      string `json:"answered,omitempty"`
	CorrelationID string `json:"correlation_id,omitempty"`
	Duplicate     bool   `json:"duplicate"`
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
	switch {
	case req.IdempotencyKey == "" || len(req.IdempotencyKey) > 128:
		writeJSONError(w, http.StatusBadRequest, "idempotency_key is required (at most 128 bytes); reuse it on a retry")
		return
	case strings.TrimSpace(req.Text) == "" && len(req.Attachments) == 0:
		writeJSONError(w, http.StatusBadRequest, "text is required")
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
			if action == "asked" {
				// The ask closed meanwhile: the reply went out as a new ask.
				resp := ConversationPostResponse{OK: true, Peer: item.FromPeerID, CorrelationID: cid}
				resp.ID, _ = h.sentItem(ctx, cid)
				return resp, nil
			}
			peer := ix.place[item.ID]
			if peer == "" {
				peer = item.FromPeerID
			}
			return ConversationPostResponse{OK: true, ID: item.ID, Peer: peer, Answered: action, CorrelationID: cid}, nil
		}
	}
	to, err := h.conversationTarget(ctx, ix, req)
	if err != nil {
		return ConversationPostResponse{}, err
	}
	if h.messaging == nil {
		return ConversationPostResponse{}, routeErr(http.StatusServiceUnavailable, "messaging is not wired on this daemon")
	}
	params := service.NotifyParams{
		FromPeer: string(human), ToPeer: to, Text: req.Text, Attachments: req.Attachments,
		InReplyTo: req.InReplyTo, Surface: req.Surface,
	}
	_, deliveryID, err := h.messaging.notifyTraced(ctx, params)
	if err != nil {
		h.messaging.writeNotifyError(w, ctx, notifyRequest{FromPeer: string(human), ToPeer: to, Text: req.Text}, deliveryID, err)
		return ConversationPostResponse{}, nil
	}
	resp := ConversationPostResponse{OK: true, Peer: to}
	if id, peer := h.sentItem(ctx, deliveryID); id != "" {
		resp.ID, resp.Peer = id, peer
	}
	return resp, nil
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
		if _, _, err := h.remoteAddress(ctx, req.To); err == nil {
			return "", routeErr(http.StatusUnprocessableEntity, "a peer on another machine is not a conversation here; use POST /notify")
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
			if look := (convLookup{h}); look.IsHuman(m.FromPeerID) || (m.FromPeerID == "" && look.IsHuman(m.FromName)) {
				return m.PeerID
			}
			return m.FromPeerID
		}
	}
	return ""
}
