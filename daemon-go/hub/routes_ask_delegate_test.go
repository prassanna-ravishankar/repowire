package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/internal/statetest"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// recordingTransport keeps every frame per peer, so a test can count what a
// peer received, and refuses peers marked offline as a dead socket would.
type recordingTransport struct {
	mu      sync.Mutex
	frames  map[proto.PeerID][]map[string]any
	offline map[proto.PeerID]bool
	// unheard peers take each frame, and its sender gets this error instead of
	// their receipt.
	unheard map[proto.PeerID]error
	// onUnheard is what such a peer, or the sender, does in between.
	onUnheard func(frame map[string]any)
	// slow holds each send this long, widening race windows in tests.
	slow time.Duration
}

func newRecordingTransport() *recordingTransport {
	return &recordingTransport{frames: map[proto.PeerID][]map[string]any{}, offline: map[proto.PeerID]bool{}}
}

func (r *recordingTransport) record(id proto.PeerID, v any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.offline[id] {
		return service.ErrNotConnected
	}
	frame, _ := v.(map[string]any)
	r.frames[id] = append(r.frames[id], frame)
	return nil
}

func (r *recordingTransport) Send(_ context.Context, id proto.PeerID, v any) error {
	return r.record(id, v)
}

func (r *recordingTransport) SendAndWaitDeliveryAck(_ context.Context, id proto.PeerID, v any, _ time.Duration) (map[string]any, error) {
	r.mu.Lock()
	slow := r.slow
	r.mu.Unlock()
	time.Sleep(slow)
	if err := r.record(id, v); err != nil {
		return nil, err
	}
	if err := r.unheard[id]; err != nil {
		if r.onUnheard != nil {
			frame, _ := v.(map[string]any)
			r.onUnheard(frame)
		}
		return nil, err
	}
	return map[string]any{"status": "accepted"}, nil
}

func (r *recordingTransport) IsConnected(id proto.PeerID) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.offline[id]
}
func (r *recordingTransport) GetAllSessions() []proto.PeerID               { return nil }
func (r *recordingTransport) ConnectionPaneID(proto.PeerID) (string, bool) { return "", false }
func (r *recordingTransport) Ping(context.Context, proto.PeerID, time.Duration) (map[string]any, error) {
	return nil, nil
}

func (r *recordingTransport) received(id proto.PeerID) []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.frames[id])
}

// stageTracer records trace stages; safe for concurrent requests.
type stageTracer struct {
	mu     sync.Mutex
	stages []string
}

func (s *stageTracer) RecordTrace(_ context.Context, _, _, stage, _, _, _, _ string, _ map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stages = append(s.stages, stage)
	return nil
}

func (s *stageTracer) has(stage string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.stages, stage)
}

type delegateRig struct {
	srv      *httptest.Server
	asks     *service.AskTracker
	wire     *recordingTransport
	messages *service.Messages
	store    *state.Store
	traces   *stageTracer
	reg      *askFakeRegistry
	h        *Hub
}

var (
	alphaPeer = func() *proto.Peer { return peerWith("repow-default-aaaa", "alpha", "default", proto.StatusOnline) }
	betaPeer  = func() *proto.Peer { return peerWith("repow-default-bbbb", "beta", "default", proto.StatusOnline) }
	gammaPeer = func() *proto.Peer { return peerWith("repow-default-cccc", "gamma", "default", proto.StatusOnline) }
	deltaPeer = func() *proto.Peer { return peerWith("repow-default-dddd", "delta", "default", proto.StatusOnline) }
)

// inPane makes p a Claude Code session in a tmux pane: its Stop hook drains
// its durable queue, so a plain ask is mail to it, not a reminder.
func inPane(p *proto.Peer) *proto.Peer {
	pane := "%" + string(p.DisplayName)
	p.Backend, p.PaneID = proto.AgentClaudeCode, &pane
	return p
}

func newDelegateRig(t *testing.T, peers ...*proto.Peer) *delegateRig {
	t.Helper()
	store := statetest.NewStore(t, filepath.Join(t.TempDir(), "state.db"))
	reg := newAskFakeRegistry(peers...)
	wire := newRecordingTransport()
	asks := service.NewAskTracker(0)
	messages := service.NewMessages(store)
	delivery := service.NewPeerDelivery(reg, service.NewMessageRouter(wire, nil), wire, asks, store).WithMessages(messages)
	traces := &stageTracer{}
	h := &Hub{deliveryTraces: traces, store: store}
	h.WithAskLifecycle(asks, delivery, reg)
	mux := http.NewServeMux()
	h.registerAskLifecycleRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &delegateRig{srv: srv, asks: asks, wire: wire, messages: messages, store: store, traces: traces, reg: reg, h: h}
}

// post sends body to path and decodes the JSON reply into a map.
func (r *delegateRig) post(t *testing.T, path string, body any) (int, map[string]any) {
	t.Helper()
	resp := postJSON(t, r.srv.URL+path, body)
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (r *delegateRig) ask(t *testing.T, from, to *proto.Peer, text string) string {
	t.Helper()
	status, out := r.post(t, "/ask", AskRequest{FromPeer: string(from.PeerID), ToPeer: string(to.DisplayName), Text: text})
	cid, _ := out["correlation_id"].(string)
	msgID, _ := out["message_id"].(string)
	if status != http.StatusOK || cid == "" || !strings.HasPrefix(msgID, "msg-") {
		t.Fatalf("ask: %d %v", status, out)
	}
	return cid
}

func (r *delegateRig) delegate(t *testing.T, cid string, by, to *proto.Peer, note string) (int, map[string]any) {
	t.Helper()
	from := string(by.PeerID)
	return r.post(t, "/asks/"+cid+"/delegate", DelegateRequest{ToPeer: string(to.DisplayName), Note: note, FromPeer: &from})
}

func (r *delegateRig) ack(t *testing.T, cid string, by *proto.Peer, message string) (int, map[string]any) {
	t.Helper()
	from := string(by.PeerID)
	return r.post(t, "/ack", AckRequest{CorrelationID: cid, Message: &message, FromPeer: &from})
}

func (r *delegateRig) pending(t *testing.T, p *proto.Peer, direction string) []PendingAsk {
	t.Helper()
	resp, err := http.Get(r.srv.URL + "/asks/pending?peer_id=" + string(p.PeerID) + "&direction=" + direction)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out PendingAsksResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Asks
}

func frameTexts(frames []map[string]any) []string {
	var out []string
	for _, f := range frames {
		text, _ := f["text"].(string)
		out = append(out, text)
	}
	return out
}

func TestDelegatedAskReplyReachesAskerExactlyOnce(t *testing.T) {
	alpha, beta, gamma := alphaPeer(), inPane(betaPeer()), inPane(gammaPeer())
	r := newDelegateRig(t, alpha, beta, gamma)
	cid := r.ask(t, alpha, beta, "review the parser?")

	status, out := r.delegate(t, cid, beta, gamma, "owns the parser")
	if status != http.StatusOK || out["delegated_to"] != "gamma" || out["correlation_id"] != cid {
		t.Fatalf("delegate: %d %v", status, out)
	}
	if hops, _ := out["delegations"].([]any); len(hops) != 1 {
		t.Fatalf("delegations = %v", out["delegations"])
	}
	got := r.wire.received(gamma.PeerID)
	// Sent by the delegator, never as the asker: the note is beta's words.
	if len(got) != 1 || got[0]["type"] != "ask" || got[0]["correlation_id"] != cid || got[0]["from_peer"] != "beta" ||
		!strings.HasPrefix(got[0]["text"].(string), "[delegated by @beta for @alpha: owns the parser]\nreview the parser?") {
		t.Fatalf("gamma received %v", got)
	}
	if !r.traces.has("delegated") {
		t.Fatal("no delegated trace stage")
	}
	msg, _ := r.messages.Get(context.Background(), got[0]["message_id"].(string))
	if msg == nil || msg.Kind != state.MessageAsk || msg.CorrelationID != cid || msg.PeerID != string(gamma.PeerID) {
		t.Fatalf("gamma's message record = %+v", msg)
	}
	if mine := r.pending(t, beta, "inbound"); len(mine) != 0 {
		t.Fatalf("beta is still reminded: %+v", mine)
	}
	// A plain ask is mail: no Stop reminder for gamma either. The asker's
	// view names the hop.
	if theirs := r.pending(t, gamma, "inbound"); len(theirs) != 0 {
		t.Fatalf("gamma is reminded of a plain ask: %+v", theirs)
	}
	if mine := r.pending(t, alpha, "outbound"); len(mine) != 1 || len(mine[0].Delegations) != 1 || mine[0].Delegations[0].From != "beta" {
		t.Fatalf("alpha's view = %+v", mine)
	}

	if status, out := r.ack(t, cid, beta, "I'll take it back"); status != http.StatusConflict || out["error"] != "ask_delegated" {
		t.Fatalf("former holder ack: %d %v", status, out)
	}
	if status, out := r.ack(t, cid, gamma, "done"); status != http.StatusOK {
		t.Fatalf("holder ack: %d %v", status, out)
	}
	if status, _ := r.ack(t, cid, gamma, "done again"); status != http.StatusGone {
		t.Fatalf("second ack: %d", status)
	}
	if status, _ := r.post(t, "/decline", DeclineRequest{CorrelationID: cid, Reason: "late", FromPeer: strp(string(beta.PeerID))}); status == http.StatusOK {
		t.Fatal("former holder declined a closed ask")
	}
	replies := frameTexts(r.wire.received(alpha.PeerID))
	if want := []string{"[ack #" + cid + " from @gamma via @beta] done"}; !slices.Equal(replies, want) {
		t.Fatalf("alpha received %q, want %q", replies, want)
	}
}

func TestDelegationChainNamesEveryHop(t *testing.T) {
	alpha, beta, gamma, delta := alphaPeer(), betaPeer(), gammaPeer(), deltaPeer()
	r := newDelegateRig(t, alpha, beta, gamma, delta)
	cid := r.ask(t, alpha, beta, "who owns the release?")
	if status, out := r.delegate(t, cid, beta, gamma, ""); status != http.StatusOK {
		t.Fatalf("first hop: %d %v", status, out)
	}
	if status, out := r.delegate(t, cid, gamma, delta, "release manager"); status != http.StatusOK {
		t.Fatalf("second hop: %d %v", status, out)
	}
	if text := frameTexts(r.wire.received(delta.PeerID)); len(text) != 1 || !strings.HasPrefix(text[0], "[delegated by @gamma for @alpha: release manager]\n") {
		t.Fatalf("delta received %q", text)
	}
	if mine := r.pending(t, alpha, "outbound"); len(mine) != 1 || mine[0].ToPeer != "delta" || len(mine[0].Delegations) != 2 {
		t.Fatalf("asker's view = %+v", mine)
	}
	if status, _ := r.ack(t, cid, delta, "me"); status != http.StatusOK {
		t.Fatalf("ack: %d", status)
	}
	if replies := frameTexts(r.wire.received(alpha.PeerID)); !slices.Equal(replies, []string{"[ack #" + cid + " from @delta via @beta, @gamma] me"}) {
		t.Fatalf("alpha received %q", replies)
	}
}

func TestDelegateToOfflinePeerLeavesAskWithDelegator(t *testing.T) {
	alpha, beta, gamma := alphaPeer(), betaPeer(), gammaPeer()
	r := newDelegateRig(t, alpha, beta, gamma)
	cid := r.ask(t, alpha, beta, "review?")
	r.wire.mu.Lock()
	r.wire.offline[gamma.PeerID] = true
	r.wire.mu.Unlock()

	status, out := r.delegate(t, cid, beta, gamma, "")
	if status != http.StatusServiceUnavailable || !strings.Contains(fmt.Sprint(out["detail"]), "stays with @beta") {
		t.Fatalf("delegate to offline peer: %d %v", status, out)
	}
	ask, _ := r.asks.Get(cid)
	if ask.Closed || ask.ToPeerID != beta.PeerID || len(ask.Delegations) != 0 {
		t.Fatalf("ask after a failed hand-off = %+v", ask)
	}
	if !r.traces.has("delegate_failed") {
		t.Fatal("no delegate_failed trace stage")
	}
	if msgs, _ := r.messages.List(context.Background(), state.PeerMessageFilter{PeerID: string(gamma.PeerID)}); len(msgs) != 0 {
		t.Fatalf("gamma has a record of an ask it never got: %+v", msgs)
	}
	if mine := r.pending(t, alpha, "outbound"); len(mine) != 1 || mine[0].ToPeer != "beta" {
		t.Fatalf("the ask left beta: %+v", mine)
	}
	if status, _ := r.ack(t, cid, beta, "fine"); status != http.StatusOK {
		t.Fatalf("delegator ack: %d", status)
	}
	if replies := frameTexts(r.wire.received(alpha.PeerID)); !slices.Equal(replies, []string{"[ack #" + cid + " from @beta] fine"}) {
		t.Fatalf("alpha received %q", replies)
	}
}

func TestDelegateToBusyPeerDefersToItsQueue(t *testing.T) {
	alpha, beta, gamma := alphaPeer(), betaPeer(), inPane(gammaPeer())
	gamma.Status = proto.StatusBusy
	r := newDelegateRig(t, alpha, beta, gamma)
	cid := r.ask(t, alpha, beta, "review?")
	status, out := r.delegate(t, cid, beta, gamma, "")
	if status != http.StatusOK || out["transport"] != "deferred" {
		t.Fatalf("delegate to busy peer: %d %v", status, out)
	}
	if got := r.wire.received(gamma.PeerID); len(got) != 0 {
		t.Fatalf("a busy peer was interrupted: %v", got)
	}
	// Delivered from the durable queue after gamma's turn (its Stop hook
	// drains it), not from a reminder.
	queued, err := r.store.DrainDeliveries(context.Background(), string(gamma.PeerID), 10, time.Time{})
	if err != nil || len(queued) != 1 || queued[0].CorrelationID == nil || *queued[0].CorrelationID != cid {
		t.Fatalf("gamma's queue = %+v (%v)", queued, err)
	}
}

// A delegation or an ask to a peer whose queue has no room answers 429; a
// delegated ask stays with the delegator (#1636).
func TestDelegateOrAskToAFullQueueIs429(t *testing.T) {
	alpha, beta, gamma := alphaPeer(), betaPeer(), inPane(gammaPeer())
	gamma.Status = proto.StatusBusy
	r := newDelegateRig(t, alpha, beta, gamma)
	r.h.ask.delivery.WithQueueConfig(3600, 1)
	ctx := context.Background()
	held, err := r.store.EnqueueDelivery(ctx, state.QueuedDelivery{PeerID: string(gamma.PeerID), Kind: state.DeliveryNotify, FromPeerName: "alpha", ToPeerName: "gamma", Text: "first"}, 3600, 1, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := r.store.HoldDelivery(ctx, held.DeliveryID, "replay", time.Time{}); err != nil || !ok {
		t.Fatalf("hold: %v %v", ok, err)
	}
	cid := r.ask(t, alpha, beta, "review?")
	status, out := r.delegate(t, cid, beta, gamma, "")
	if status != http.StatusTooManyRequests || !strings.Contains(fmt.Sprint(out), "inbox_full") {
		t.Fatalf("delegate to a full queue: %d %v", status, out)
	}
	if a, ok := r.asks.Get(cid); !ok || a.ToPeerID != beta.PeerID {
		t.Fatalf("the ask left its holder: %+v", a)
	}
	// Moved by the operator, who never held it, the answer names who does.
	_, err = r.h.reassignAsk(ctx, cid, "gamma", "beta is busy")
	moved := httptest.NewRecorder()
	writeRouteError(moved, err)
	if moved.Code != http.StatusTooManyRequests || !strings.Contains(moved.Body.String(), "stays with @beta") {
		t.Fatalf("reassign to a full queue answered %d %s", moved.Code, moved.Body.String())
	}
	// An ask sent straight to it gets the same answer, and does not stay open.
	open := r.asks.OpenCount()
	_, err = r.h.openAsk(ctx, AskRequest{FromPeer: string(alpha.PeerID), ToPeer: string(gamma.PeerID), Text: "and you?"})
	rec := httptest.NewRecorder()
	writeRouteError(rec, err)
	if rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), `"inbox_full"`) {
		t.Fatalf("ask to a full queue answered %d %s", rec.Code, rec.Body.String())
	}
	if now := r.asks.OpenCount(); now != open {
		t.Fatalf("%d asks open after the refusal, want %d", now, open)
	}
}

// A send whose receipt was lost may have been delivered: sent again, the work
// could run twice. So it is never answered as a refusal or with advice to
// retry, whatever error the receipt was lost with and whatever the queue then
// does with a copy; and the ledger does not call it undelivered (#1637 review).
func TestALostReceiptIsNeverAnsweredAsARefusal(t *testing.T) {
	human := &proto.Peer{PeerID: "repow-h", DisplayName: "prass", Role: proto.RoleHuman, Status: proto.StatusOnline}
	alpha, gamma := alphaPeer(), gammaPeer()
	ctx := context.Background()
	post := func(err error) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		writeRouteError(rec, err)
		return rec
	}
	// The ask's own outcome: its receipt was lost, in place of a failed stage.
	askTraced := func(t *testing.T, r *delegateRig) {
		t.Helper()
		if !r.traces.has("websocket_sent") || r.traces.has("no_connection") || r.traces.has("queue_failed") || r.traces.has("route_failed") || r.traces.has("injection_failed") {
			t.Errorf("trace stages %v, want websocket_sent and no failed delivery", r.traces.stages)
		}
	}
	sends := map[string]func(*testing.T, *delegateRig) *httptest.ResponseRecorder{
		"the human's ask": func(t *testing.T, r *delegateRig) *httptest.ResponseRecorder {
			_, err := r.h.openAsk(ctx, AskRequest{FromPeer: string(human.PeerID), ToPeer: string(gamma.PeerID), Text: "do it"})
			askTraced(t, r)
			return post(err)
		},
		"an agent's ask": func(t *testing.T, r *delegateRig) *httptest.ResponseRecorder {
			_, err := r.h.openAsk(ctx, AskRequest{FromPeer: string(alpha.PeerID), ToPeer: string(gamma.PeerID), Text: "do it"})
			askTraced(t, r)
			return post(err)
		},
		"the human's hand-off": func(t *testing.T, r *delegateRig) *httptest.ResponseRecorder {
			asked, err := r.h.openAsk(ctx, AskRequest{FromPeer: string(alpha.PeerID), ToPeer: string(human.PeerID), Text: "who can?"})
			if err != nil {
				t.Fatal(err)
			}
			from := string(human.PeerID)
			_, err = r.h.delegateAsk(ctx, asked.CorrelationID, DelegateRequest{ToPeer: string(gamma.PeerID), FromPeer: &from})
			rec := post(err)
			if !strings.Contains(rec.Body.String(), "stays with @prass") {
				t.Errorf("answered %s, want its holder named", rec.Body.String())
			}
			return rec
		},
		"a notify": func(t *testing.T, r *delegateRig) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			NewMessagingRoutes(r.h.ask.delivery, noopRepairer{}, r.traces).handleNotify(rec, httptest.NewRequest(http.MethodPost, "/notify", strings.NewReader(`{"from_peer":"alpha","to_peer":"gamma","text":"do it"}`)))
			askTraced(t, r)
			return rec
		},
	}
	for with, lostWith := range map[string]error{
		"its connection":                service.ErrNotConnected,
		"a failed re-send":              service.ErrTransportUnavailable,
		"a caller that hung up":         context.Canceled,
		"a caller that ran out of time": context.DeadlineExceeded,
	} {
		for then, queue := range map[string]*fakeQueue{
			"queue off":   {enqueueNil: true},
			"queue full":  {enqueueErr: state.ErrInboxFull},
			"queue fails": {enqueueErr: errors.New("disk I/O error")},
		} {
			for what, send := range sends {
				t.Run(what+"/"+with+"/"+then, func(t *testing.T) {
					r := newDelegateRig(t, human, alpha, gamma)
					inbox := service.NewInbox(r.store, inboxRegistry{r.reg.fakeRegistry}, r.wire, r.asks, config.HumanConfig{})
					t.Cleanup(inbox.Close)
					inbox.SetHuman(human.PeerID, human.DisplayName)
					r.h.WithInbox(inbox)
					r.h.ask.delivery = service.NewPeerDelivery(r.reg, service.NewMessageRouter(r.wire, nil), r.wire, r.asks, queue).WithMessages(r.messages).WithInbox(inbox)
					r.wire.unheard = map[proto.PeerID]error{gamma.PeerID: fmt.Errorf("%w: %w", service.ErrReceiptLost, lostWith)}

					rec := send(t, r)
					if got := len(r.wire.received(gamma.PeerID)); got != 1 {
						t.Fatalf("gamma got %d frames, want one", got)
					}
					body := rec.Body.String()
					if rec.Code != http.StatusServiceUnavailable || !strings.Contains(body, "may have been delivered. Do not resend it.") || strings.Contains(strings.ToLower(body), "retry") || strings.Contains(body, "inbox_full") || strings.Contains(body, "injection_failed") {
						t.Fatalf("answered %d %s, want 503 saying it may have been delivered", rec.Code, body)
					}
				})
			}
		}
	}
}

// An ask answered before its receipt arrives has ended: the caller hanging up
// then, which loses the receipt, adds no second ending to its ledger.
func TestALostReceiptDoesNotReopenAnAnsweredAsk(t *testing.T) {
	alpha, gamma := alphaPeer(), gammaPeer()
	r := newDelegateRig(t, alpha, gamma)
	ctx, hangUp := context.WithCancel(context.Background())
	defer hangUp()
	r.wire.unheard = map[proto.PeerID]error{gamma.PeerID: fmt.Errorf("%w: %w", service.ErrReceiptLost, context.Canceled)}
	r.wire.onUnheard = func(frame map[string]any) {
		if status, out := r.ack(t, frame["correlation_id"].(string), gamma, "done"); status != http.StatusOK {
			t.Errorf("ack: %d %v", status, out)
		}
		hangUp()
	}
	_, err := r.h.openAsk(ctx, AskRequest{FromPeer: string(alpha.PeerID), ToPeer: string(gamma.PeerID), Text: "do it"})
	rec := httptest.NewRecorder()
	writeRouteError(rec, err)
	if !strings.Contains(rec.Body.String(), "Do not resend it.") {
		t.Errorf("answered %d %s", rec.Code, rec.Body.String())
	}
	if got := frameTexts(r.wire.received(alpha.PeerID)); len(got) != 1 || !strings.Contains(got[0], "done") {
		t.Fatalf("alpha received %q, want gamma's answer", got)
	}
	ended := 0
	for _, stage := range r.traces.stages {
		if stage == "closed" {
			ended++
		}
	}
	if ended != 1 || r.traces.has("websocket_sent") {
		t.Fatalf("trace stages %v, want the answer's ending alone", r.traces.stages)
	}
}

// A hand-off whose receipt was lost, of an ask that closed before it could be
// undone: it may still have been delivered, and nobody holds it any more.
func TestALostHandOffOfAClosedAskStillWarns(t *testing.T) {
	alpha, beta, gamma := alphaPeer(), betaPeer(), gammaPeer()
	r := newDelegateRig(t, alpha, beta, gamma)
	cid := r.ask(t, alpha, beta, "review?")
	r.wire.unheard = map[proto.PeerID]error{gamma.PeerID: fmt.Errorf("%w: %w", service.ErrNotConnected, service.ErrReceiptLost)}
	r.wire.onUnheard = func(map[string]any) { // as when gamma stops taking input
		if _, ok := r.asks.Close(context.Background(), cid, "peer_not_addressable"); !ok {
			t.Error("the ask did not close")
		}
	}
	status, out := r.delegate(t, cid, beta, gamma, "")
	detail := fmt.Sprint(out["detail"])
	if status != http.StatusGone || !strings.Contains(detail, "may have been delivered. Do not resend it.") || !strings.Contains(detail, "closed meanwhile") || strings.Contains(detail, "stays with") {
		t.Fatalf("hand-off answered %d %v", status, out)
	}
}

func TestConcurrentRepliesReachAskerOnce(t *testing.T) {
	alpha, beta, gamma := alphaPeer(), betaPeer(), gammaPeer()
	r := newDelegateRig(t, alpha, beta, gamma)
	cid := r.ask(t, alpha, beta, "review?")
	if status, _ := r.delegate(t, cid, beta, gamma, ""); status != http.StatusOK {
		t.Fatal("delegate failed")
	}
	// Hold every reply on the wire, so the racers overlap between reading
	// the open ask and closing it.
	r.wire.mu.Lock()
	r.wire.slow = 50 * time.Millisecond
	r.wire.mu.Unlock()
	const racers = 16
	codes := make(chan int, racers)
	var wg sync.WaitGroup
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			status, _ := r.ack(t, cid, gamma, fmt.Sprintf("reply %d", i))
			codes <- status
		}(i)
	}
	wg.Wait()
	close(codes)
	ok := 0
	for code := range codes {
		switch code {
		case http.StatusOK:
			ok++
		case http.StatusConflict, http.StatusGone:
		default:
			t.Fatalf("unexpected status %d", code)
		}
	}
	if replies := r.wire.received(alpha.PeerID); ok != 1 || len(replies) != 1 {
		t.Fatalf("%d acks succeeded and alpha got %d replies, want 1 and 1", ok, len(replies))
	}
}

func TestDelegateRefusals(t *testing.T) {
	alpha, beta, gamma, delta := alphaPeer(), betaPeer(), gammaPeer(), deltaPeer()
	stranger := peerWith("repow-other-eeee", "epsilon", "other", proto.StatusOnline)
	r := newDelegateRig(t, alpha, beta, gamma, delta, stranger)
	cid := r.ask(t, alpha, beta, "review?")

	for _, tc := range []struct {
		name string
		req  DelegateRequest
		want int
	}{
		{"no target", DelegateRequest{FromPeer: strp(string(beta.PeerID))}, http.StatusUnprocessableEntity},
		{"unknown target", DelegateRequest{ToPeer: "nobody", FromPeer: strp(string(beta.PeerID))}, http.StatusNotFound},
		{"to the asker", DelegateRequest{ToPeer: "alpha", FromPeer: strp(string(beta.PeerID))}, http.StatusUnprocessableEntity},
		{"to the holder", DelegateRequest{ToPeer: "beta", FromPeer: strp(string(beta.PeerID))}, http.StatusUnprocessableEntity},
		{"by a non-holder", DelegateRequest{ToPeer: "gamma", FromPeer: strp(string(delta.PeerID))}, http.StatusForbidden},
		{"across circles", DelegateRequest{ToPeer: "epsilon", FromPeer: strp(string(beta.PeerID))}, http.StatusForbidden},
	} {
		if status, out := r.post(t, "/asks/"+cid+"/delegate", tc.req); status != tc.want {
			t.Fatalf("%s: %d %v, want %d", tc.name, status, out, tc.want)
		}
	}
	if ask, _ := r.asks.Get(cid); ask.ToPeerID != beta.PeerID || len(ask.Delegations) != 0 || len(r.wire.received(gamma.PeerID)) != 0 {
		t.Fatalf("a refused delegation changed the ask: %+v", ask)
	}
	if status, _ := r.post(t, "/asks/ask-missing/delegate", DelegateRequest{ToPeer: "gamma"}); status != http.StatusNotFound {
		t.Fatalf("unknown ask: %d", status)
	}

	// A job's dispatch ask stays with its assigned peer.
	jobCid := r.ask(t, alpha, beta, "job prompt")
	if _, err := r.store.CreateWork(context.Background(), state.WorkCreate{Title: "nightly", CorrelationID: &jobCid}); err != nil {
		t.Fatal(err)
	}
	if status, out := r.delegate(t, jobCid, beta, gamma, ""); status != http.StatusConflict || out["error"] != "job_ask" {
		t.Fatalf("job ask: %d %v", status, out)
	}

	if status, _ := r.ack(t, cid, beta, "done"); status != http.StatusOK {
		t.Fatal("ack failed")
	}
	if status, _ := r.delegate(t, cid, beta, gamma, ""); status != http.StatusGone {
		t.Fatalf("closed ask: %d", status)
	}
}

// Review #523: nothing that acts as the holder may interleave with a
// hand-off in flight. Without the claim, beta's bare ack could close the ask
// gamma was being handed, and gamma could hand on an ask whose delivery to it
// then failed.
func TestNothingInterleavesWithAnInFlightDelegation(t *testing.T) {
	alpha, beta, gamma, delta := alphaPeer(), betaPeer(), gammaPeer(), deltaPeer()
	r := newDelegateRig(t, alpha, beta, gamma, delta)
	cid := r.ask(t, alpha, beta, "review?")
	r.wire.mu.Lock()
	r.wire.slow = 300 * time.Millisecond
	r.wire.mu.Unlock()

	done := make(chan int, 1)
	go func() {
		status, _ := r.delegate(t, cid, beta, gamma, "")
		done <- status
	}()
	time.Sleep(60 * time.Millisecond) // the hand-off now holds the claim

	bare := string(beta.PeerID)
	if status, _ := r.post(t, "/ack", AckRequest{CorrelationID: cid, FromPeer: &bare}); status != http.StatusConflict {
		t.Fatalf("beta's bare ack during the hand-off: %d", status)
	}
	if status, _ := r.ack(t, cid, gamma, "early"); status != http.StatusConflict {
		t.Fatalf("gamma's ack during the hand-off: %d", status)
	}
	if status, _ := r.delegate(t, cid, gamma, delta, ""); status != http.StatusConflict {
		t.Fatalf("gamma's delegation during the hand-off: %d", status)
	}
	if status := <-done; status != http.StatusOK {
		t.Fatalf("the hand-off: %d", status)
	}
	if ask, _ := r.asks.Get(cid); ask.Closed || ask.ToPeerID != gamma.PeerID {
		t.Fatalf("ask after the hand-off = %+v", ask)
	}
	if got := r.wire.received(alpha.PeerID); len(got) != 0 {
		t.Fatalf("alpha received %v before anyone answered", got)
	}
	r.wire.mu.Lock()
	r.wire.slow = 0
	r.wire.mu.Unlock()
	if status, _ := r.ack(t, cid, gamma, "done"); status != http.StatusOK {
		t.Fatalf("gamma's ack: %d", status)
	}
	if got := frameTexts(r.wire.received(alpha.PeerID)); !slices.Equal(got, []string{"[ack #" + cid + " from @gamma via @beta] done"}) {
		t.Fatalf("alpha received %q", got)
	}
}

// Review #523: a follow-up's reply_to closes the prior ask as a holder would,
// so a former holder cannot close an ask it delegated away.
func TestReplyToRespectsDelegation(t *testing.T) {
	alpha, beta, gamma := alphaPeer(), betaPeer(), gammaPeer()
	r := newDelegateRig(t, alpha, beta, gamma)
	cid := r.ask(t, alpha, beta, "review?")
	if status, _ := r.delegate(t, cid, beta, gamma, ""); status != http.StatusOK {
		t.Fatal("delegate failed")
	}
	status, out := r.post(t, "/ask", AskRequest{FromPeer: string(beta.PeerID), ToPeer: "alpha", Text: "follow-up", ReplyTo: &cid})
	if status != http.StatusConflict || out["error"] != "ask_delegated" {
		t.Fatalf("former holder's reply_to: %d %v", status, out)
	}
	if ask, _ := r.asks.Get(cid); ask.Closed || ask.ToPeerID != gamma.PeerID {
		t.Fatalf("the former holder's reply_to touched the ask: %+v", ask)
	}
	if status, _ := r.post(t, "/ask", AskRequest{FromPeer: string(gamma.PeerID), ToPeer: "alpha", Text: "follow-up", ReplyTo: &cid}); status != http.StatusOK {
		t.Fatalf("holder's reply_to: %d", status)
	}
	if ask, _ := r.asks.Get(cid); !ask.Closed || ask.CloseReason != "reply_to" {
		t.Fatalf("the holder's reply_to did not close the ask: %+v", ask)
	}
}

// An ask never returns to a peer that held it, and a former holder the
// registry no longer knows cannot answer it by naming its own id.
func TestDelegationHasNoWayBackAndFormerHoldersStayRefused(t *testing.T) {
	alpha, beta, gamma, delta := alphaPeer(), betaPeer(), gammaPeer(), deltaPeer()
	r := newDelegateRig(t, alpha, beta, gamma, delta)
	cid := r.ask(t, alpha, beta, "who owns the release?")
	if status, out := r.delegate(t, cid, beta, gamma, ""); status != http.StatusOK {
		t.Fatalf("first hop: %d %v", status, out)
	}
	status, out := r.delegate(t, cid, gamma, beta, "")
	if status != http.StatusUnprocessableEntity || out["error"] != "former_holder" {
		t.Fatalf("back to beta: %d %v", status, out)
	}
	if ask, _ := r.asks.Get(cid); ask.ToPeerID != gamma.PeerID || ask.Generation != 1 {
		t.Fatalf("a refused move changed the ask: %+v", ask)
	}

	r.reg.mu.Lock()
	r.reg.peers = slices.DeleteFunc(r.reg.peers, func(p *proto.Peer) bool { return p.PeerID == beta.PeerID })
	r.reg.mu.Unlock()
	if status, out := r.ack(t, cid, beta, "stale"); status != http.StatusConflict {
		t.Fatalf("gone former holder's ack: %d %v", status, out)
	}
	if status, _ := r.ack(t, cid, gamma, "mine"); status != http.StatusOK {
		t.Fatalf("holder's ack: %d", status)
	}
}
