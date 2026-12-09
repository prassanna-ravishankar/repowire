package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/repowire/repowire/daemon-go/internal/statetest"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// askFakeRegistry satisfies BOTH accessRegistry (for PeerDelivery) and
// askRoutesRegistry (for the route handlers). It resolves by display_name or
// peer_id out of an in-memory slice; unknown targets error.
type askFakeRegistry struct {
	*fakeRegistry
	byPane map[string]*proto.Peer
}

func newAskFakeRegistry(peers ...*proto.Peer) *askFakeRegistry {
	return &askFakeRegistry{
		fakeRegistry: &fakeRegistry{peers: peers},
		byPane:       map[string]*proto.Peer{},
	}
}

func (r *askFakeRegistry) GetPeerByPane(pane proto.Pane) (*proto.Peer, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.byPane[pane.ID]
	return p, ok
}

func (r *askFakeRegistry) GetPeerByName(name string, circle *string) (*proto.Peer, error) {
	for _, p := range r.peers {
		if (string(p.DisplayName) == name || string(p.PeerID) == name) && (circle == nil || p.Circle == *circle) {
			return p, nil
		}
	}
	return nil, nil
}

func TestPostAskRejectsCrossCircleBeforeRegistration(t *testing.T) {
	from := peerWith("repow-zero-aaaa", "agentbox-2-codex", "0", proto.StatusOnline)
	target := peerWith("repow-other-bbbb", "agentbox-codex", "agentbox-sgp-dev", proto.StatusOnline)
	reg := newAskFakeRegistry(from, target)
	f := &fakeTransport{ackFrame: map[string]any{"status": "injected"}}
	srv, asks := newAskTestHub(t, reg, f)
	circle := target.Circle

	resp := postJSON(t, srv.URL+"/ask", AskRequest{
		FromPeer: string(from.PeerID), ToPeer: string(target.DisplayName), Text: "cross", Circle: &circle,
	})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-circle ask status = %d, want 403", resp.StatusCode)
	}
	if asks.OpenCount() != 0 || f.lastTarget != "" {
		t.Fatalf("cross-circle ask registered or delivered: open=%d target=%s", asks.OpenCount(), f.lastTarget)
	}
}

// newAskTestHub builds a hub with the ask-lifecycle deps wired over fakes, plus
// the httptest server serving its mux. The transport's ackFrame drives the WS
// delivery result.
func newAskTestHub(t *testing.T, reg *askFakeRegistry, f *fakeTransport) (*httptest.Server, *service.AskTracker) {
	return newAskTestHubWithQueue(t, reg, f, nil)
}

func newAskTestHubWithQueue(t *testing.T, reg *askFakeRegistry, f *fakeTransport, queue *fakeQueue) (*httptest.Server, *service.AskTracker) {
	srv, asks, _ := newAskTestHubWithTracer(t, reg, f, queue)
	return srv, asks
}

func newAskTestHubWithTracer(t *testing.T, reg *askFakeRegistry, f *fakeTransport, queue *fakeQueue) (*httptest.Server, *service.AskTracker, *captureTracer) {
	t.Helper()
	asks := service.NewAskTracker(0)
	delivery := service.NewPeerDelivery(reg, newRouterWithFake(f), f, asks, queue)
	tr := &captureTracer{}
	h := &Hub{authToken: "", deliveryTraces: tr}
	h.WithAskLifecycle(asks, delivery, reg)

	mux := http.NewServeMux()
	h.registerAskLifecycleRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, asks, tr
}

func TestRequireAuthAllowsOnlyLocalDashboard(t *testing.T) {
	h := &Hub{authToken: "secret"}
	handler := h.requireAuth(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	tests := []struct {
		name       string
		remoteAddr string
		host       string
		headers    map[string]string
		want       int
	}{
		{"same-origin dashboard", "127.0.0.1:1234", "localhost:8377", map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusNoContent},
		{"same-host dashboard referer", "127.0.0.1:1234", "localhost:8377", map[string]string{"Referer": "http://localhost:8377/dashboard"}, http.StatusNoContent},
		{"script without browser metadata", "127.0.0.1:1234", "localhost:8377", nil, http.StatusUnauthorized},
		{"remote spoof", "203.0.113.10:1234", "localhost:8377", map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusUnauthorized},
		{"non-loopback host spoof", "127.0.0.1:1234", "attacker.example", map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusUnauthorized},
		{"bearer client", "127.0.0.1:1234", "localhost:8377", map[string]string{"Authorization": "Bearer secret"}, http.StatusNoContent},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://"+tt.host+"/peers", nil)
			req.RemoteAddr = tt.remoteAddr
			for key, value := range tt.headers {
				req.Header.Set(key, value)
			}
			res := httptest.NewRecorder()
			handler(res, req)
			if res.Code != tt.want {
				t.Fatalf("status = %d, want %d", res.Code, tt.want)
			}
		})
	}
}

func TestPostAckQueuedReplyClosesWithoutDuplicate(t *testing.T) {
	asker := peerWith("repow-default-aaaa", "alpha", "default", proto.StatusOnline)
	responder := peerWith("repow-default-bbbb", "beta", "default", proto.StatusOnline)
	reg := newAskFakeRegistry(asker, responder)
	queue := &fakeQueue{}
	srv, asks := newAskTestHubWithQueue(t, reg, &fakeTransport{ackErr: service.ErrNotConnected}, queue)
	cid, err := asks.Register(context.Background(), service.RegisterAskParams{
		FromPeerID: asker.PeerID, FromPeerName: asker.DisplayName,
		ToPeerID: responder.PeerID, ToPeerName: responder.DisplayName, Text: "q",
	})
	if err != nil {
		t.Fatal(err)
	}

	reply := "durable reply"
	resp := postJSON(t, srv.URL+"/ack", AckRequest{CorrelationID: cid, Message: &reply})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("queued ack status = %d, want 200", resp.StatusCode)
	}
	closed, _ := asks.Get(cid)
	if !closed.Closed || closed.CloseReason != "ack_with_msg" || closed.ReplyText == nil || *closed.ReplyText != reply {
		t.Fatalf("ask not closed with captured reply: %+v", closed)
	}
	if len(queue.enqueued) != 1 {
		t.Fatalf("queued rows = %d, want 1", len(queue.enqueued))
	}

	// A retrying client can safely bare-ack the now-closed ask without another row.
	retry := postJSON(t, srv.URL+"/ack", AckRequest{CorrelationID: cid})
	retry.Body.Close()
	if retry.StatusCode != http.StatusOK || len(queue.enqueued) != 1 {
		t.Fatalf("retry status=%d queued rows=%d", retry.StatusCode, len(queue.enqueued))
	}
}

// postJSON is the shared test helper (routes_events_test.go).

// TestPostAskRegistersAndDelivers is the primary endpoint test: POST /ask with a
// live WS recipient registers an open ask, delivers it over the fake transport,
// and returns 200 with a minted ask-<hex8> correlation_id. The ask is then
// surfaced as inbound on GET /asks/pending for the recipient.
func TestPostAskRegistersAndDelivers(t *testing.T) {
	target := peerWith("repow-default-bbbb", "beta", "default", proto.StatusOnline)
	from := peerWith("repow-default-aaaa", "alpha", "default", proto.StatusOnline)
	reg := newAskFakeRegistry(from, target)
	f := &fakeTransport{ackFrame: map[string]any{"status": "injected"}, ackDelay: 0}
	srv, asks := newAskTestHub(t, reg, f)

	resp := postJSON(t, srv.URL+"/ask", AskRequest{
		FromPeer: "alpha", ToPeer: "beta", Text: "need a hand?",
	})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var out AskResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out.CorrelationID) < 4 || out.CorrelationID[:4] != "ask-" {
		t.Fatalf("expected minted ask-<hex8> cid, got %q", out.CorrelationID)
	}
	if f.lastTarget != target.PeerID {
		t.Fatalf("ask must route by PeerID, got %s", f.lastTarget)
	}

	// The open ask is the Stop-hook reminder source for the recipient (inbound).
	pending, err := asks.PendingForPeer(context.Background(), target.PeerID, -1, "inbound")
	if err != nil {
		t.Fatalf("pending: %v", err)
	}
	if len(pending) != 1 || pending[0].CorrelationID != out.CorrelationID {
		t.Fatalf("expected the open ask surfaced inbound, got %+v", pending)
	}
}

func TestPostAskAndAckRecordNativeDeliveryTrace(t *testing.T) {
	target := peerWith("repow-default-bbbb", "beta", "default", proto.StatusOnline)
	from := peerWith("repow-default-aaaa", "alpha", "default", proto.StatusOnline)
	reg := newAskFakeRegistry(from, target)
	f := &fakeTransport{ackFrame: map[string]any{"status": "accepted"}}
	srv, _, tr := newAskTestHubWithTracer(t, reg, f, nil)

	resp := postJSON(t, srv.URL+"/ask", AskRequest{FromPeer: "alpha", ToPeer: "beta", Text: "trace me"})
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("ask status = %d, want 200", resp.StatusCode)
	}
	var out AskResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		resp.Body.Close()
		t.Fatal(err)
	}
	resp.Body.Close()

	reply := "done"
	ack := postJSON(t, srv.URL+"/ack", AckRequest{CorrelationID: out.CorrelationID, Message: &reply})
	ack.Body.Close()
	if ack.StatusCode != http.StatusOK {
		t.Fatalf("ack status = %d, want 200", ack.StatusCode)
	}
	want := []string{"created", "resolved_peer", "routed", "thread_input_accepted", "acked", "closed"}
	if !equalStrings(tr.stages, want) {
		t.Fatalf("trace stages = %v, want %v", tr.stages, want)
	}
}

// TestPostAskInjectionFailureIs503 is the fail-loud contract: a delivery_ack with
// status=rejected (hook reached, pane rejected) yields 503 {injection_failed},
// the ask is closed send_failed, and the live peer is NOT marked offline.
func TestPostAskInjectionFailureIs503(t *testing.T) {
	target := peerWith("repow-default-bbbb", "beta", "default", proto.StatusOnline)
	reg := newAskFakeRegistry(target)
	f := &fakeTransport{ackFrame: map[string]any{"status": "rejected", "detail": "pane not safe"}, ackDelay: 0}
	srv, asks := newAskTestHub(t, reg, f)

	resp := postJSON(t, srv.URL+"/ask", AskRequest{FromPeer: "alpha", ToPeer: "beta", Text: "do it"})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on injection failure, got %d", resp.StatusCode)
	}
	if len(reg.offlined) != 0 {
		t.Fatalf("injection failure on a live socket must NOT mark the peer offline, got %v", reg.offlined)
	}
	if asks.OpenCount() != 0 {
		t.Fatalf("an injection-failed ask must be closed send_failed, open=%d", asks.OpenCount())
	}
}

// TestPostAckBareClosesIdempotently: a bare ack closes the open ask and returns
// 200; a second bare ack of the now-closed ask is idempotent (still 200).
func TestPostAckBareClosesIdempotently(t *testing.T) {
	target := peerWith("repow-default-bbbb", "beta", "default", proto.StatusOnline)
	reg := newAskFakeRegistry(target)
	f := &fakeTransport{ackFrame: map[string]any{"status": "injected"}, ackDelay: 0}
	srv, asks := newAskTestHub(t, reg, f)

	cid, err := asks.Register(context.Background(), service.RegisterAskParams{
		FromPeerID: "repow-default-aaaa", FromPeerName: "alpha",
		ToPeerID: target.PeerID, ToPeerName: target.DisplayName, Text: "q",
	})
	if err != nil {
		t.Fatalf("register: %v", err)
	}

	resp := postJSON(t, srv.URL+"/ack", AckRequest{CorrelationID: cid})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bare ack expected 200, got %d", resp.StatusCode)
	}
	if asks.OpenCount() != 0 {
		t.Fatalf("bare ack must close the ask, open=%d", asks.OpenCount())
	}
	// Idempotent re-ack of a closed ask.
	resp2 := postJSON(t, srv.URL+"/ack", AckRequest{CorrelationID: cid})
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("idempotent re-ack expected 200, got %d", resp2.StatusCode)
	}
}

func TestPostDeclineReturnsAskToAsker(t *testing.T) {
	asker := peerWith("repow-default-aaaa", "alpha", "default", proto.StatusOnline)
	responder := peerWith("repow-default-bbbb", "beta", "default", proto.StatusOnline)
	reg := newAskFakeRegistry(asker, responder)
	f := &fakeTransport{ackFrame: map[string]any{"status": "injected"}}
	srv, asks := newAskTestHub(t, reg, f)

	cid, err := asks.Register(context.Background(), service.RegisterAskParams{
		FromPeerID: asker.PeerID, FromPeerName: asker.DisplayName,
		ToPeerID: responder.PeerID, ToPeerName: responder.DisplayName, Text: "q",
	})
	if err != nil {
		t.Fatal(err)
	}

	resp := postJSON(t, srv.URL+"/decline", DeclineRequest{CorrelationID: cid, Reason: "tooling failed"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("decline status = %d, want 200", resp.StatusCode)
	}
	closed, _ := asks.Get(cid)
	if !closed.Closed || closed.CloseReason != "declined" || closed.ReplyText == nil || *closed.ReplyText != "tooling failed" {
		t.Fatalf("ask not declined with reason: %+v", closed)
	}
	frame, _ := f.lastFrame.(map[string]any)
	if text, _ := frame["text"].(string); text != "[declined #"+cid+" from @beta] tooling failed" {
		t.Fatalf("decline frame = %#v", f.lastFrame)
	}
}

func TestPostDeclineRequiresReason(t *testing.T) {
	srv, _ := newAskTestHub(t, newAskFakeRegistry(), &fakeTransport{})
	resp := postJSON(t, srv.URL+"/decline", DeclineRequest{CorrelationID: "ask-1"})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("decline without reason status = %d, want 422", resp.StatusCode)
	}
}

// TestPostAckUnknownIs404: acking an unknown correlation_id is a 404.
func TestPostAckUnknownIs404(t *testing.T) {
	reg := newAskFakeRegistry()
	f := &fakeTransport{}
	srv, _ := newAskTestHub(t, reg, f)

	resp := postJSON(t, srv.URL+"/ack", AckRequest{CorrelationID: "ask-nope"})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown ask, got %d", resp.StatusCode)
	}
}

// TestPendingAsksRequiresExactlyOneID: /asks/pending with neither or both of
// pane_id/peer_id is a 400.
func TestPendingAsksRequiresExactlyOneID(t *testing.T) {
	reg := newAskFakeRegistry()
	f := &fakeTransport{}
	srv, _ := newAskTestHub(t, reg, f)

	for _, q := range []string{"", "?pane_id=p&peer_id=x"} {
		resp, err := http.Get(srv.URL + "/asks/pending" + q)
		if err != nil {
			t.Fatalf("GET: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("query %q: expected 400, got %d", q, resp.StatusCode)
		}
	}
}

// TestAskWaitRejectsNonAsker: /asks/{cid}/wait is 403 when peer_id is not the
// original asker (waiting flips the ask to pull delivery — only the asker may).
func TestAskWaitRejectsNonAsker(t *testing.T) {
	target := peerWith("repow-default-bbbb", "beta", "default", proto.StatusOnline)
	reg := newAskFakeRegistry(target)
	f := &fakeTransport{}
	srv, asks := newAskTestHub(t, reg, f)

	cid, _ := asks.Register(context.Background(), service.RegisterAskParams{
		FromPeerID: "repow-default-aaaa", FromPeerName: "alpha",
		ToPeerID: target.PeerID, ToPeerName: target.DisplayName, Text: "q",
	})

	resp := postJSON(t, srv.URL+"/asks/"+cid+"/wait", AskWaitRequest{PeerID: "intruder"})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-asker wait expected 403, got %d", resp.StatusCode)
	}
}

func TestAskManyFansOutAndAggregates(t *testing.T) {
	alpha := peerWith("repow-default-aaaa", "alpha", "default", proto.StatusOnline)
	beta := peerWith("repow-default-bbbb", "beta", "default", proto.StatusOnline)
	gamma := peerWith("repow-default-cccc", "gamma", "default", proto.StatusOnline)
	reg := newAskFakeRegistry(alpha, beta, gamma)
	f := &fakeTransport{ackFrame: map[string]any{"status": "injected"}}
	srv, _ := newAskTestHub(t, reg, f)

	resp := postJSON(t, srv.URL+"/ask-many", AskManyRequest{
		FromPeer: "alpha",
		ToPeers:  []string{"beta", "missing", "gamma", "beta"},
		Text:     "status?",
	})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ask-many expected 200, got %d", resp.StatusCode)
	}
	var opened AskManyResponse
	if err := json.NewDecoder(resp.Body).Decode(&opened); err != nil {
		t.Fatalf("decode open: %v", err)
	}
	if len(opened.Children) != 3 {
		t.Fatalf("expected beta, missing, gamma children with beta deduped, got %+v", opened.Children)
	}
	if opened.Children[0].CorrelationID == nil {
		t.Fatalf("beta child should have a cid: %+v", opened.Children[0])
	}
	if opened.Children[1].Error == nil {
		t.Fatalf("missing child should carry an error: %+v", opened.Children[1])
	}

	reply := "done"
	ack := postJSON(t, srv.URL+"/ack", AckRequest{
		CorrelationID: *opened.Children[0].CorrelationID,
		Message:       &reply,
	})
	ack.Body.Close()
	if ack.StatusCode != http.StatusOK {
		t.Fatalf("ack child expected 200, got %d", ack.StatusCode)
	}
	decline := postJSON(t, srv.URL+"/decline", DeclineRequest{
		CorrelationID: *opened.Children[2].CorrelationID,
		Reason:        "cannot handle this one",
	})
	decline.Body.Close()
	if decline.StatusCode != http.StatusOK {
		t.Fatalf("decline child expected 200, got %d", decline.StatusCode)
	}

	res, err := http.Get(srv.URL + "/ask-many/" + opened.ParentID)
	if err != nil {
		t.Fatalf("GET aggregate: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("aggregate expected 200, got %d", res.StatusCode)
	}
	var agg map[string]any
	if err := json.NewDecoder(res.Body).Decode(&agg); err != nil {
		t.Fatalf("decode aggregate: %v", err)
	}
	if agg["state"] != "complete" {
		t.Fatalf("state = %v, want complete", agg["state"])
	}
	rollup := agg["rollup"].(map[string]any)
	if rollup["total"].(float64) != 3 || rollup["replied"].(float64) != 1 ||
		rollup["pending"].(float64) != 0 || rollup["failed"].(float64) != 2 {
		t.Fatalf("unexpected rollup: %#v", rollup)
	}
}

func TestAskManyRejectsEmptyPeerList(t *testing.T) {
	reg := newAskFakeRegistry()
	f := &fakeTransport{}
	srv, _ := newAskTestHub(t, reg, f)

	resp := postJSON(t, srv.URL+"/ask-many", AskManyRequest{FromPeer: "alpha", Text: "q"})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("empty ask-many should be 422, got %d", resp.StatusCode)
	}
}

func TestAskRejectsSelf(t *testing.T) {
	alpha := peerWith("repow-default-aaaa", "alpha", "default", proto.StatusOnline)
	reg := newAskFakeRegistry(alpha)
	f := &fakeTransport{}
	srv, _ := newAskTestHub(t, reg, f)

	resp := postJSON(t, srv.URL+"/ask", AskRequest{FromPeer: "alpha", ToPeer: "alpha", Text: "echo"})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("self ask expected 422, got %d", resp.StatusCode)
	}
}

// TestAskHistoryReadsClosedThreadsFromLedger is the git-trailer contract: after
// an ask closes, /asks/history lists it for both peers from the durable trace
// ledger, and the created/closed stages carry the text and reply for `why`.
func TestAskHistoryReadsClosedThreadsFromLedger(t *testing.T) {
	target := peerWith("repow-default-bbbb", "beta", "default", proto.StatusOnline)
	from := peerWith("repow-default-aaaa", "alpha", "default", proto.StatusOnline)
	reg := newAskFakeRegistry(from, target)
	f := &fakeTransport{ackFrame: map[string]any{"status": "accepted"}}
	store := statetest.NewStore(t, filepath.Join(t.TempDir(), "state.db"))
	asks := service.NewAskTracker(0)
	h := &Hub{deliveryTraces: store}
	h.WithReadDeps(asks, store)
	h.WithAskLifecycle(asks, service.NewPeerDelivery(reg, newRouterWithFake(f), f, asks, nil), reg)
	mux := http.NewServeMux()
	h.registerAskLifecycleRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	resp := postJSON(t, srv.URL+"/ask", AskRequest{FromPeer: "alpha", ToPeer: "beta", Text: "ship trailers?"})
	var out AskResponse
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	before := time.Now().UTC().Add(-time.Second).Format(time.RFC3339)
	reply := "yes, ship it"
	ack := postJSON(t, srv.URL+"/ack", AckRequest{CorrelationID: out.CorrelationID, Message: &reply})
	ack.Body.Close()

	for _, q := range []string{"peer_id=repow-default-aaaa", "peer_id=repow-default-bbbb"} {
		res, err := http.Get(srv.URL + "/asks/history?" + q + "&since=" + before)
		if err != nil {
			t.Fatal(err)
		}
		var hist AskHistoryResponse
		_ = json.NewDecoder(res.Body).Decode(&hist)
		res.Body.Close()
		if res.StatusCode != http.StatusOK || len(hist.Threads) != 1 || hist.Threads[0] != out.CorrelationID {
			t.Fatalf("%s: status=%d threads=%v, want [%s]", q, res.StatusCode, hist.Threads, out.CorrelationID)
		}
	}
	res, _ := http.Get(srv.URL + "/asks/history?peer_id=repow-default-aaaa&since=" + time.Now().UTC().Add(time.Hour).Format(time.RFC3339))
	var none AskHistoryResponse
	_ = json.NewDecoder(res.Body).Decode(&none)
	res.Body.Close()
	if len(none.Threads) != 0 {
		t.Fatalf("future since should exclude threads, got %v", none.Threads)
	}
	res, _ = http.Get(srv.URL + "/asks/history?since=" + before)
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing identifier status = %d, want 400", res.StatusCode)
	}

	stages, err := store.StagesFor(context.Background(), out.CorrelationID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]any{}
	for _, row := range stages {
		got[row.Stage] = row.Detail
	}
	if got["created"]["text"] != "ship trailers?" || got["created"]["from_peer"] != "alpha" {
		t.Fatalf("created detail = %v", got["created"])
	}
	if got["closed"]["reply"] != reply || got["closed"]["close_reason"] != "ack_with_msg" {
		t.Fatalf("closed detail = %v", got["closed"])
	}
}

// A remote HTTP caller need not have a live peer. Pull delivery must be set
// before the recipient can reply, not only when a waiter eventually arrives.
func TestPullAskImmediateReplyAndUnregisteredOutbound(t *testing.T) {
	target := peerWith("target-id", "worker", "one", proto.StatusOnline)
	reg := newAskFakeRegistry(target)
	transport := &fakeTransport{ackFrame: map[string]any{"status": "injected"}}
	srv, asks := newAskTestHub(t, reg, transport)
	response := postJSON(t, srv.URL+"/ask", AskRequest{FromPeer: "external-reader", ToPeer: string(target.PeerID), Text: "question", ReplyDelivery: "pull"})
	defer response.Body.Close()
	var opened AskResponse
	if response.StatusCode != 200 || json.NewDecoder(response.Body).Decode(&opened) != nil {
		t.Fatalf("open: %d", response.StatusCode)
	}
	ask, _ := asks.Get(opened.CorrelationID)
	if ask.ReplyDelivery != "pull" {
		t.Fatal("pull not set on creation")
	}
	reply := "answer before first wait"
	ack := postJSON(t, srv.URL+"/ack", AckRequest{CorrelationID: opened.CorrelationID, Message: &reply})
	ack.Body.Close()
	if ack.StatusCode != 200 {
		t.Fatalf("ack: %d", ack.StatusCode)
	}
	zero := float64(0)
	wait := postJSON(t, srv.URL+"/asks/"+opened.CorrelationID+"/wait", AskWaitRequest{PeerID: "external-reader", TimeoutSeconds: &zero})
	defer wait.Body.Close()
	var result AskWaitResponse
	_ = json.NewDecoder(wait.Body).Decode(&result)
	if wait.StatusCode != 200 || result.Reply == nil || *result.Reply != reply {
		t.Fatalf("reply: %#v", result)
	}
	second := postJSON(t, srv.URL+"/ask", AskRequest{FromPeer: "external-reader", ToPeer: string(target.PeerID), Text: "more", ReplyDelivery: "pull"})
	second.Body.Close()
	pending, err := http.Get(srv.URL + "/asks/pending?peer_id=external-reader&direction=outbound")
	if err != nil {
		t.Fatal(err)
	}
	defer pending.Body.Close()
	var list PendingAsksResponse
	_ = json.NewDecoder(pending.Body).Decode(&list)
	if pending.StatusCode != 200 || len(list.Asks) != 1 {
		t.Fatalf("pending: %d %#v", pending.StatusCode, list)
	}
}

// include=answered (#1114) adds an asker's closed asks to its outbound list:
// open first, then closed, each newest first, bounded by limit, a reply
// shown only in part. Without it the list is as it was.
func TestOutboundPendingIncludesAnsweredThreads(t *testing.T) {
	target := peerWith("target-id", "worker", "one", proto.StatusOnline)
	reg := newAskFakeRegistry(target)
	transport := &fakeTransport{ackFrame: map[string]any{"status": "injected"}}
	srv, asks := newAskTestHub(t, reg, transport)
	openAs := func(asker, text string) string {
		t.Helper()
		response := postJSON(t, srv.URL+"/ask", AskRequest{FromPeer: asker, ToPeer: string(target.PeerID), Text: text, ReplyDelivery: "pull"})
		defer response.Body.Close()
		var opened AskResponse
		if response.StatusCode != 200 || json.NewDecoder(response.Body).Decode(&opened) != nil {
			t.Fatalf("open %q: %d", text, response.StatusCode)
		}
		time.Sleep(2 * time.Millisecond) // distinct created_at
		return opened.CorrelationID
	}
	open := func(text string) string { return openAs("external-reader", text) }
	// Another app's answered ask is never listed for this one.
	foreign := openAs("other-reader", "not yours")
	ack := postJSON(t, srv.URL+"/ack", AckRequest{CorrelationID: foreign})
	ack.Body.Close()
	answered, cancelled, older, newer := open("answered one"), open("cancelled one"), open("open one"), open("open two")
	reply := strings.Repeat("é", 250)
	ack = postJSON(t, srv.URL+"/ack", AckRequest{CorrelationID: answered, Message: &reply})
	ack.Body.Close()
	if _, ok := asks.Close(context.Background(), cancelled, "cancelled"); !ok {
		t.Fatal("cancel")
	}
	list := func(query string) (int, string, PendingAsksResponse) {
		t.Helper()
		res, err := http.Get(srv.URL + "/asks/pending?peer_id=external-reader&direction=outbound" + query)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		var out PendingAsksResponse
		_ = json.Unmarshal(raw, &out)
		return res.StatusCode, string(raw), out
	}
	ids := func(out PendingAsksResponse) []string {
		var got []string
		for _, a := range out.Asks {
			got = append(got, a.CorrelationID)
		}
		return got
	}

	// The default is unchanged: open asks only, no new fields, limit ignored.
	code, raw, plain := list("&limit=1")
	if code != 200 || !reflect.DeepEqual(ids(plain), []string{newer, older}) || strings.Contains(raw, "status") || strings.Contains(raw, "truncated") {
		t.Fatalf("default list %d %s", code, raw)
	}

	code, raw, all := list("&include=answered")
	if code != 200 || !reflect.DeepEqual(ids(all), []string{newer, older, cancelled, answered}) || all.Truncated {
		t.Fatalf("include=answered %d %s", code, raw)
	}
	if all.Asks[0].Status != "open" || all.Asks[0].ReplyPreview != "" || all.Asks[0].CloseReason != "" {
		t.Fatalf("open row %+v", all.Asks[0])
	}
	if c := all.Asks[2]; c.Status != "closed" || c.CloseReason != "cancelled" || c.ReplyPreview != "" {
		t.Fatalf("cancelled row %+v", c)
	}
	if a := all.Asks[3]; a.Status != "answered" || a.CloseReason != "ack_with_msg" || a.Responder != "worker" ||
		a.ReplyPreview != strings.Repeat("é", replyPreviewRunes)+"…" {
		t.Fatalf("answered row %+v", a)
	}

	// The bound keeps open ones first: old answers never push them out.
	if _, raw, cut := list("&include=answered&limit=3"); !reflect.DeepEqual(ids(cut), []string{newer, older, cancelled}) || !cut.Truncated {
		t.Fatalf("limit=3 %s", raw)
	}
	if _, raw, cut := list("&include=answered&limit=1"); !reflect.DeepEqual(ids(cut), []string{newer}) || !cut.Truncated {
		t.Fatalf("limit=1 %s", raw)
	}

	res, err := http.Get(srv.URL + "/asks/pending?peer_id=external-reader&direction=both&include=answered")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("include=answered with direction=both: %d", res.StatusCode)
	}
}

// TestRuntimeClosesAreJournaledLikeAcks (#512): the recorder the hub installs
// on PeerDelivery writes the ack event and the terminal trace for an ask a
// runtime closed, as the ack route does; a runtime error closes as failed.
func TestRuntimeClosesAreJournaledLikeAcks(t *testing.T) {
	reg := newAskFakeRegistry(alphaPeer(), betaPeer())
	asks := service.NewAskTracker(0)
	wire := newRecordingTransport()
	delivery := service.NewPeerDelivery(reg, service.NewMessageRouter(wire, nil), wire, asks, nil)
	traces := &stageTracer{}
	h := &Hub{deliveryTraces: traces}
	h.WithAskLifecycle(asks, delivery, reg)

	ask := &service.Ask{CorrelationID: "ask-1", FromPeerID: "repow-default-aaaa", ToPeerID: "repow-default-bbbb", FromPeerName: "alpha", ToPeerName: "beta"}
	h.recordAskClosed(context.Background(), ask, "ack_with_msg", "done", true, false)
	if !traces.has("acked") || !traces.has("closed") {
		t.Fatalf("answer stages = %v", traces.stages)
	}
	h.recordAskClosed(context.Background(), ask, "send_failed", "ACP error: crashed", false, false)
	reg.mu.Lock()
	defer reg.mu.Unlock()
	if len(reg.events) != 2 || reg.events[0].typ != "ack" || reg.events[0].payload["status"] != "ack_with_msg" ||
		reg.events[0].payload["has_message"] != true || reg.events[1].payload["status"] != "send_failed" {
		t.Fatalf("ack events = %+v", reg.events)
	}
}

func (r *askFakeRegistry) ResolvePeer(identifier string, circle *string) (*proto.Peer, error) {
	return r.GetPeerByName(identifier, circle)
}

// A wait of zero only looks: on an open ask it answers pending at once
// rather than holding the request until its caller gives up (#1017).
func TestAskWaitZeroOnlyLooks(t *testing.T) {
	target := peerWith("target-id", "worker", "one", proto.StatusOnline)
	srv, _ := newAskTestHub(t, newAskFakeRegistry(target), &fakeTransport{ackFrame: map[string]any{"status": "injected"}})
	response := postJSON(t, srv.URL+"/ask", AskRequest{FromPeer: "external-reader", ToPeer: string(target.PeerID), Text: "question", ReplyDelivery: "pull"})
	var opened AskResponse
	if response.StatusCode != 200 || json.NewDecoder(response.Body).Decode(&opened) != nil {
		t.Fatalf("open: %d", response.StatusCode)
	}
	response.Body.Close()
	zero := float64(0)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	body, _ := json.Marshal(AskWaitRequest{PeerID: "external-reader", TimeoutSeconds: &zero})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/asks/"+opened.CorrelationID+"/wait", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	wait, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("a zero wait on an open ask blocked: %v", err)
	}
	defer wait.Body.Close()
	var result AskWaitResponse
	if wait.StatusCode != 200 || json.NewDecoder(wait.Body).Decode(&result) != nil || result.Status != "pending" {
		t.Fatalf("zero wait: %d %+v", wait.StatusCode, result)
	}
}
