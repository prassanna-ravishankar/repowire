package hub

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// A rejected terminal transition must not close the human's projected send.
func TestFailedCancelKeepsHumanSendOpen(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	result := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{
		"from_peer": "prass", "to_peer": string(alpha.id), "text": "review it", "reply_delivery": "pull",
	}))
	cid, ok := result["correlation_id"].(string)
	if !ok {
		t.Fatalf("send: %+v", result)
	}
	ask, _ := s.asks.Get(cid)
	if ask.FromPeerID != s.human || ask.ReplyDelivery != "pull" {
		t.Fatalf("ask: %+v", ask)
	}
	items, err := s.store.UnresolvedOutboundAsks(context.Background(), cid)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	for _, it := range items {
		if it.Direction == state.InboxOut && it.CorrelationID == cid {
			id = it.ID
		}
	}
	if id == "" {
		t.Fatalf("no human send: %+v", items)
	}
	// Existing tracker guard models a durable close rejected before transition.
	s.asks.SetCloseGuard(func(_ *service.Ask, reason string) error {
		if reason == "cancelled" {
			return errors.New("injected close rejection")
		}
		return nil
	})
	// Adapt the same cancel owner/error mapper to a local-only HTTP request.
	cancelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := s.h.cancelAsk(r.Context(), operator, cid, "not needed")
		if err != nil {
			writeRouteError(w, err)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer cancelServer.Close()
	resp := postJSON(t, cancelServer.URL, map[string]any{})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("cancel status %d", resp.StatusCode)
	}
	ask, _ = s.asks.Get(cid)
	item, err := s.store.InboxItem(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("failed cancel: HTTP%d ask.closed=%v send.resolution=%q by=%q reason=%q", resp.StatusCode, ask.Closed, item.Resolution, item.ResolvedBy, item.ResolutionReason)
	if ask.Closed {
		t.Fatal("failed cancellation closed ask")
	}
	if item.Resolution != "" {
		t.Fatalf("open ask has terminal human send: %+v", item)
	}
	s.asks.SetCloseGuard(nil)
	answer := ackAs(t, s, string(alpha.id), cid, "done")
	defer answer.Body.Close()
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("later answer: %d", answer.StatusCode)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		item, err = s.store.InboxItem(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if item.Resolution != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("answer outcome not recorded")
		}
		time.Sleep(time.Millisecond)
	}
	if item.Resolution != "answered" || item.ResolvedBy != string(alpha.id) {
		t.Fatalf("later genuine answer: %+v", item)
	}
}

// Exercise the existing claim/eviction/drainer seams in the adverse order.
// This models the route's intent-write/terminal gap, not a timed live race.
func TestClaimedEvictionWinsOverCancellationIntent(t *testing.T) {
	s := newInboxStack(t)
	ctx := context.Background()
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	cid, id := humanAsk(t, s, string(alpha.id), "review it")
	_, err := s.asks.Claim(cid)
	if err != nil {
		t.Fatal(err)
	}
	defer s.asks.Release(cid)
	var events []service.AskSettled
	s.asks.SetOnSettled(func(ev service.AskSettled) { events = append(events, ev) })
	// Delay the drainer until the eviction and losing cancellation have run.
	if n := s.asks.ForgetPeer(ctx, alpha.id); n != 1 {
		t.Fatalf("forgot %d asks", n)
	}
	ask, ok := s.asks.Get(cid)
	if !ok || !ask.Closed || ask.CloseReason != "evicted" {
		t.Fatalf("claimed evicted ID lost: %+v", ask)
	}
	if _, closed := s.asks.Resolve(ctx, cid, "cancelled", nil, nil, service.CancelAttribution{By: "operator", ByName: "the operator", Reason: "not needed"}); closed {
		t.Fatal("cancel won after eviction")
	}

	if _, closed := s.asks.Close(ctx, cid, "cancelled", service.CancelAttribution{By: "late"}); closed {
		t.Fatal("late Close won")
	}
	if _, err := s.asks.Register(ctx, service.RegisterAskParams{CorrelationID: cid, FromPeerID: s.human, ToPeerID: alpha.id, Text: "reused"}); err != nil {
		t.Fatal(err)
	}
	retained, _ := s.asks.Get(cid)
	if retained == nil || !retained.Closed || retained.Text == "reused" {
		t.Fatal("claimed evicted ID was reused")
	}

	barrierCID, barrierID := humanAsk(t, s, string(alpha.id), "drainer barrier")
	if _, closed := s.asks.Close(ctx, barrierCID, "ack"); !closed {
		t.Fatal("barrier close failed")
	}
	if len(events) != 2 || events[0].Reason != "evicted" || events[0].Cancellation != (service.CancelAttribution{}) {
		t.Fatalf("events: %+v", events)
	}
	for _, ev := range events {
		s.inbox.AskSettled(ev)
	}
	// A later recorded outcome proves the real drainer processed the first event.
	deadline := time.Now().Add(3 * time.Second)
	for {
		b, e := s.store.InboxItem(ctx, barrierID)
		if e != nil {
			t.Fatal(e)
		}
		if b.Resolution == "answered" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("drainer barrier: %+v", b)
		}
		time.Sleep(time.Millisecond)
	}
	item, err := s.store.InboxItem(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("claimed eviction: actual=%s projected=%s by=%s", ask.CloseReason, item.Resolution, item.ResolvedBy)
	if item.Resolution != "expired" {
		t.Fatalf("eviction did not own terminal outcome: %+v", item)
	}
	s.asks.Release(cid)
	if _, exists := s.asks.Get(cid); exists {
		t.Fatal("evicted ID remained after Release")
	}
}

// humanAsk opens an ask from the human to peer (POST /ask: the human's sends
// on POST /conversation are mail) and returns its correlation id and the
// human's own item for it.
func humanAsk(t *testing.T, s *inboxStack, peer, text string) (cid, id string) {
	t.Helper()
	result := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": "prass", "to_peer": peer, "text": text}))
	cid, _ = result["correlation_id"].(string)
	if cid == "" {
		t.Fatalf("ask: %+v", result)
	}
	id, _ = s.h.sentItem(context.Background(), cid)
	if id == "" {
		t.Fatalf("no item for the human's ask %s", cid)
	}
	return cid, id
}
