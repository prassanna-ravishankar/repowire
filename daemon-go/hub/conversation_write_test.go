package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// POST /conversation (#740 step 2): a message to the viewed peer is a notify
// and the human's item; a retry with the same key sends nothing and returns
// the first result; a reply to the peer's open ask answers it; with no peer
// named it goes to the orchestrator. Each change is announced as a
// conversation_item (the human's items) or activity_item (peer messages).
func TestConversationPost(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)
	boss := s.connect(t, map[string]any{"display_name": "boss", "circle": "1", "backend": "claude-code", "role": "orchestrator", "path": "/work/boss"}, nil)
	stream := s.openStream(t, "")
	post := func(body map[string]any) map[string]any {
		t.Helper()
		return decodeBody(t, postJSON(t, s.srv.URL+"/conversation", body))
	}

	sent := post(map[string]any{"text": "deploy when green", "to": string(alpha.id), "idempotency_key": "k1", "surface": "ios"})
	id, _ := sent["id"].(string)
	if sent["ok"] != true || sent["peer"] != string(alpha.id) || sent["duplicate"] != false || len(id) < 4 || id[:4] != "inb-" {
		t.Fatalf("send = %+v", sent)
	}
	frame := alpha.waitFrame(func(f map[string]any) bool { return f["from_role"] == "human" })
	if again := post(map[string]any{"text": "deploy when green", "to": string(alpha.id), "idempotency_key": "k1"}); again["duplicate"] != true || again["id"] != id {
		t.Fatalf("retry = %+v", again)
	}
	if n := len(alpha.framesWhere(func(f map[string]any) bool { return f["from_role"] == "human" })); n != 1 {
		t.Fatalf("a retry delivered again: %d frames (%+v)", n, frame)
	}
	if items := anyList(s.conversation(t, "peer="+string(alpha.id))["items"]); len(items) != 1 || items[0].(map[string]any)["surface"] != "app" {
		t.Fatalf("the human's message = %+v", items)
	}
	ev := stream.waitEvent(t, func(e map[string]any) bool { return e["type"] == "conversation_item" && e["item_id"] == id })
	if ev["peer"] != string(alpha.id) || ev["op"] != "added" || ev["kind"] != "message" {
		t.Fatalf("conversation_item = %+v", ev)
	}

	// alpha asks the human; a reply to it (no peer named) answers it.
	asked := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "human", "text": "merge?"}))
	cid := asked["correlation_id"].(string)
	askItem := s.itemFor(t, cid)
	answered := post(map[string]any{"text": "yes", "in_reply_to": askItem.ID, "idempotency_key": "k2"})
	if answered["answered"] != "acked" || answered["correlation_id"] != cid || answered["id"] != askItem.ID || answered["peer"] != string(alpha.id) {
		t.Fatalf("answer = %+v", answered)
	}
	stream.waitEvent(t, func(e map[string]any) bool {
		return e["type"] == "conversation_item" && e["item_id"] == askItem.ID && e["op"] == "updated" && e["state"] == "answered"
	})

	// No peer named and nothing replied to: the orchestrator.
	if toBoss := post(map[string]any{"text": "status?", "idempotency_key": "k3"}); toBoss["peer"] != string(boss.id) {
		t.Fatalf("Every agent send = %+v", toBoss)
	}

	// A peer-to-peer message is activity.
	decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": string(beta.id), "text": "fyi"}))
	stream.waitEvent(t, func(e map[string]any) bool {
		return e["type"] == "activity_item" && e["item_type"] == "message" && e["peer"] == string(alpha.id)
	})

	for _, body := range []map[string]any{{"text": "x"}, {"idempotency_key": "k9"}} {
		if resp := postJSON(t, s.srv.URL+"/conversation", body); resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%+v = %d, want 400", body, resp.StatusCode)
		}
	}
}

// framesWhere is the frames received so far that match.
func (c *wsClient) framesWhere(match func(map[string]any) bool) []map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []map[string]any
	for _, f := range c.frames {
		if match(f) {
			out = append(out, f)
		}
	}
	return out
}

// Who a message goes to, and the review's edges (#744): the Every agent view
// ("*") names no peer, so a reply there answers the ask; a peer named
// explicitly wins over the replied-to item's peer; the human cannot message
// themselves; with no orchestrator the Every agent view is a 409;
// concurrent sends with one key send once; a failed send frees the key; the
// signals are live-only and an answer is announced once.
func TestConversationPostTargets(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)
	stream := s.openStream(t, "")
	post := func(body map[string]any) (int, map[string]any) {
		t.Helper()
		resp := postJSON(t, s.srv.URL+"/conversation", body)
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	ask := func(text string) (string, string) {
		t.Helper()
		cid := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "human", "text": text}))["correlation_id"].(string)
		return cid, s.itemFor(t, cid).ID
	}

	cid, item := ask("ship?")
	if code, got := post(map[string]any{"text": "yes", "to": "*", "in_reply_to": item, "idempotency_key": "a"}); code != 200 || got["answered"] != "acked" || got["correlation_id"] != cid {
		t.Fatalf("a reply from the Every agent view = %d %+v", code, got)
	}
	answered := 0
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		answered = 0
		for _, e := range stream.snapshot() {
			if e["type"] == "conversation_item" && e["item_id"] == item && e["state"] == "answered" {
				answered++
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if answered != 1 {
		t.Fatalf("the answer was announced %d times", answered)
	}

	_, item2 := ask("and this?")
	// It goes to beta, and it sits in alpha's conversation: it replies there.
	if code, got := post(map[string]any{"text": "over to you", "to": string(beta.id), "in_reply_to": item2, "idempotency_key": "b"}); code != 200 || got["peer"] != string(alpha.id) || got["answered"] != nil {
		t.Fatalf("a reply addressed to beta = %d %+v", code, got)
	}
	beta.waitFrame(func(f map[string]any) bool { return f["from_role"] == "human" })

	// A photo alone answers too (#745).
	cid3, item3 := ask("a picture?")
	if code, got := post(map[string]any{"in_reply_to": item3, "attachments": []map[string]any{{"name": "a.png"}}, "idempotency_key": "photo"}); code != 200 || got["answered"] != "acked" || got["correlation_id"] != cid3 {
		t.Fatalf("an attachment-only reply = %d %+v", code, got)
	}

	for _, to := range []string{"human", "prass"} {
		if code, _ := post(map[string]any{"text": "me", "to": to, "idempotency_key": "self-" + to}); code != http.StatusUnprocessableEntity {
			t.Fatalf("to %q = %d, want 422", to, code)
		}
	}
	if code, got := post(map[string]any{"text": "anyone?", "idempotency_key": "c"}); code != http.StatusConflict {
		t.Fatalf("no orchestrator = %d %+v", code, got)
	}

	// Eight at once with one key: one send.
	var wg sync.WaitGroup
	dup := make(chan bool, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, got := post(map[string]any{"text": "once", "to": string(beta.id), "idempotency_key": "d"})
			dup <- got["duplicate"] == true
		}()
	}
	wg.Wait()
	close(dup)
	duplicates := 0
	for d := range dup {
		if d {
			duplicates++
		}
	}
	if duplicates != 7 {
		t.Fatalf("%d of 8 were duplicates, want 7", duplicates)
	}

	// A failed send frees its key.
	if code, _ := post(map[string]any{"text": "lost", "to": "nobody", "idempotency_key": "e"}); code != http.StatusNotFound {
		t.Fatalf("to nobody = %d", code)
	}
	if code, got := post(map[string]any{"text": "found", "to": string(beta.id), "idempotency_key": "e"}); code != 200 || got["duplicate"] != false {
		t.Fatalf("retry after a failure = %d %+v", code, got)
	}

	// Live-only: never in the durable journal.
	rows, err := s.store.LoadRecentEvents(context.Background(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if typ := row["type"]; typ == "conversation_item" || typ == "activity_item" {
			t.Fatalf("a conversation signal was journaled: %+v", row)
		}
	}
}

// A human send the durable queue could not store is a retryable 503, as on
// /notify, never a 422 that blames the message (#1616). One whose receipt was
// lost may have landed, so it is not answered with a status clients resend on.
func TestConversationPostQueueUnavailable(t *testing.T) {
	lost := fmt.Errorf("%w: %w", service.ErrNotConnected, service.ErrReceiptLost)
	for _, tc := range []struct {
		name   string
		status proto.PeerStatus
		ackErr error
		want   int
	}{
		{"unreachable", proto.StatusOnline, service.ErrNotConnected, http.StatusServiceUnavailable},
		{"busy", proto.StatusBusy, nil, http.StatusServiceUnavailable},
		{"receipt lost", proto.StatusOnline, lost, http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newInboxStack(t)
			beta := inPane(peerWith("repow-default-bbbb", "beta", "default", proto.StatusOnline))
			beta.Status = tc.status
			ft := &fakeTransport{ackErr: tc.ackErr}
			failing := &fakeQueue{enqueueErr: errors.New("disk I/O error")}
			s.h.messaging = NewMessagingRoutes(service.NewPeerDelivery(&fakeRegistry{peers: []*proto.Peer{beta}}, newRouterWithFake(ft), ft, nil, failing), noopRepairer{}, nil)

			_, err := s.h.humanSend(context.Background(), s.human, string(beta.PeerID), "hi", nil, "", "ios", "")
			w := httptest.NewRecorder()
			writeRouteError(w, err)
			if w.Code != tc.want || !strings.Contains(w.Body.String(), "disk I/O error") {
				t.Fatalf("answer = %d %s, want %d", w.Code, w.Body, tc.want)
			}
		})
	}
}

// snapshot is the events received so far.
func (c *sseClient) snapshot() []map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]map[string]any{}, c.events...)
}

// Send, Reply, Forward (Prass, ask-69a8c432): a human send is tracked as an
// ask; forwarding an open ask the human holds delegates it, its answer goes
// to the asker and the human keeps a copy; anything else is sent on, quoted.
func TestConversationSendForward(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)
	post := func(body map[string]any) (int, map[string]any) {
		t.Helper()
		resp := postJSON(t, s.srv.URL+"/conversation", body)
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	// Send: mail. It opens nothing.
	code, sent := post(map[string]any{"text": "status?", "to": string(alpha.id), "idempotency_key": "s1"})
	mid, _ := sent["message_id"].(string)
	if code != 200 || !strings.HasPrefix(mid, "msg-") || sent["correlation_id"] != nil || sent["peer"] != string(alpha.id) {
		t.Fatalf("send = %d %+v", code, sent)
	}
	if f := alpha.waitFrame(func(f map[string]any) bool { return f["message_id"] == mid }); f["type"] != "notify" || f["from_role"] != "human" {
		t.Fatalf("the send's frame = %+v", f)
	}
	if n := s.asks.OpenCount(); n != 0 {
		t.Fatalf("the send opened %d asks", n)
	}

	// Forward an open ask the human holds: delegated, answered, copied.
	asked := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "human", "text": "which region?"}))
	askCID := asked["correlation_id"].(string)
	held := s.itemFor(t, askCID)
	code, fwd := post(map[string]any{"forward": held.ID, "to": string(beta.id), "text": "you know this one", "idempotency_key": "f1"})
	if code != 200 || fwd["forwarded"] != "delegated" || fwd["correlation_id"] != askCID || fwd["id"] != held.ID {
		t.Fatalf("forward of an open ask = %d %+v", code, fwd)
	}
	beta.waitFrame(func(f map[string]any) bool { return f["correlation_id"] == askCID })
	decodeBody(t, postJSON(t, s.srv.URL+"/ack", map[string]any{"correlation_id": askCID, "from_peer": string(beta.id), "message": "eu-west-2"}))
	// The answer goes to the asker, as an ack naming the ask.
	alpha.waitFrame(func(f map[string]any) bool {
		text := fmt.Sprint(f["text"])
		return strings.Contains(text, askCID) && strings.Contains(text, "eu-west-2")
	})
	var cc *state.InboxItem
	deadline := time.Now().Add(3 * time.Second)
	for cc == nil && time.Now().Before(deadline) {
		items, _ := s.store.ListInbox(context.Background(), state.InboxFilter{})
		for i := range items {
			// Linked under the forwarded item; the ask has closed, so it is
			// a note there, never an ask.
			if items[i].InReplyTo == held.ID && items[i].Direction == state.InboxIn && items[i].Kind != "ask" {
				cc = &items[i]
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if cc == nil || cc.Text != "eu-west-2" || cc.FromPeerID != string(beta.id) {
		t.Fatalf("the human's copy of the answer = %+v", cc)
	}
	if open := anyList(s.conversation(t, "peer=*")["open_asks"]); len(open) != 0 {
		t.Fatalf("the copy counts as needing the human: %+v", open)
	}

	// Forward anything else: a new send quoting it, linked back to it.
	note := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": "human", "text": "build is red\non main"}))
	noteID := note["inbox_item_id"].(string)
	code, quoted := post(map[string]any{"forward": noteID, "to": string(beta.id), "idempotency_key": "f2"})
	if code != 200 || quoted["forwarded"] != "sent" {
		t.Fatalf("forward of a note = %d %+v", code, quoted)
	}
	if quoted["peer"] != string(beta.id) {
		t.Fatalf("a forward starts a thread with its recipient, got peer %v", quoted["peer"])
	}
	frame := beta.waitFrame(func(f map[string]any) bool { return f["message_id"] == quoted["message_id"] })
	if text := fmt.Sprint(frame["text"]); !strings.Contains(text, "Forwarded from @alpha") || !strings.Contains(text, "> build is red\n> on main") {
		t.Fatalf("the forwarded text = %q", text)
	}

	for _, bad := range []map[string]any{
		{"forward": noteID, "idempotency_key": "b1"},
		{"forward": noteID, "to": "*", "idempotency_key": "b2"},
		{"forward": noteID, "to": string(beta.id), "in_reply_to": noteID, "idempotency_key": "b3"},
	} {
		if code, _ := post(bad); code != 400 {
			t.Fatalf("%+v = %d, want 400", bad, code)
		}
	}
	if code, _ := post(map[string]any{"forward": "inb-nope", "to": string(beta.id), "idempotency_key": "b4"}); code != 404 {
		t.Fatalf("forward of an unknown item = %d, want 404", code)
	}
}

// Review of #753: a send to an agent with no connection waits for it; a
// reassign is no forward (no copy); forwarding the asker's note back to the
// asker never answers the asker's ask.
func TestConversationSendForwardEdges(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)
	gone := s.connect(t, map[string]any{"display_name": "gone", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/gone"}, nil)
	post := func(body map[string]any) (int, map[string]any) {
		t.Helper()
		resp := postJSON(t, s.srv.URL+"/conversation", body)
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	ctx := context.Background()

	// No connection: accepted, queued, and nothing failed.
	_ = gone.conn.Close(websocket.StatusNormalClosure, "")
	deadline := time.Now().Add(3 * time.Second)
	for s.h.transport.IsConnected(gone.id) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	code, sent := post(map[string]any{"text": "when you are back: rebase", "to": string(gone.id), "idempotency_key": "g1"})
	mid, _ := sent["message_id"].(string)
	if code != 200 || mid == "" || sent["correlation_id"] != nil {
		t.Fatalf("a send to an agent with no connection = %d %+v", code, sent)
	}
	if state := s.conversationItem(t, string(gone.id), sent["id"].(string))["state"]; state != "sent" {
		t.Fatalf("the queued send reads %v, want sent", state)
	}
	// Back: the send is replayed in full, and is then read.
	back := s.connect(t, map[string]any{"display_name": "gone", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/gone", "peer_id": string(gone.id)}, nil)
	replayed := back.waitFrame(func(f map[string]any) bool { return f["message_id"] == mid })
	if replayed["text"] != "when you are back: rebase" || replayed["from_role"] != "human" {
		t.Fatalf("the replayed send = %+v", replayed)
	}
	// Its runtime takes it, as Claude's ws-hook confirms each message it takes.
	if err := wsjson.Write(ctx, back.conn, map[string]any{"type": "delivery_ack", "delivery_id": replayed["delivery_id"], "message_type": replayed["type"], "status": "accepted"}); err != nil {
		t.Fatal(err)
	}
	s.waitItemState(t, string(gone.id), sent["id"].(string), "read")

	// A reassign (operator) is no forward: no copy for the human.
	asked := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "human", "text": "port?"}))
	rcid := asked["correlation_id"].(string)
	held := s.itemFor(t, rcid)
	if _, err := s.asks.Claim(rcid); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.asks.Reassign(ctx, rcid, service.ReassignParams{By: "operator", To: beta.id, ToName: "beta-claude-code", Reason: "x"}); err != nil {
		t.Fatal(err)
	}
	s.asks.Release(rcid)
	decodeBody(t, postJSON(t, s.srv.URL+"/ack", map[string]any{"correlation_id": rcid, "from_peer": string(beta.id), "message": "8080"}))
	s.waitStage(t, rcid, "inbox_resolved")
	items, _ := s.store.ListInbox(ctx, state.InboxFilter{})
	for _, it := range items {
		if it.InReplyTo == held.ID && it.Direction == state.InboxIn {
			t.Fatalf("a reassign copied its answer to the human: %+v", it)
		}
	}

	// The asker's note about its ask, forwarded back to the asker: a new
	// send, never the answer.
	open := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "human", "text": "ship?"}))
	ocid := open["correlation_id"].(string)
	note := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": "human", "text": "still waiting on ship?", "correlation_id": ocid}))
	code, fwd := post(map[string]any{"forward": note["inbox_item_id"], "to": string(alpha.id), "idempotency_key": "f9"})
	if code != 200 || fwd["forwarded"] != "sent" || fwd["answered"] != nil {
		t.Fatalf("forwarding the asker's note back = %d %+v", code, fwd)
	}
	if ask, ok := s.asks.Get(ocid); !ok || ask.Closed {
		t.Fatalf("forwarding the note answered the ask: %+v", ask)
	}
}

// #762 item 2: a human send waits for an agent with no live connection on
// every path, not only POST /conversation: /ask from any human surface name
// and a reply on an inbox item (mail since #994, so it waits as a notify). An agent's ask to an offline agent still
// fails loud.
func TestEveryHumanSendWaitsForAnOfflineAgent(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	gone := s.connect(t, map[string]any{"display_name": "gone", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/gone"}, nil)

	// An ask from gone to the human, so the human can reply on its item.
	asked := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(gone.id), "to_peer": "prass", "text": "which branch?"}))
	held := s.itemFor(t, asked["correlation_id"].(string))
	if _, ok := s.asks.Close(context.Background(), asked["correlation_id"].(string), "expired"); !ok {
		t.Fatal("could not close the seed ask")
	}

	_ = gone.conn.Close(websocket.StatusNormalClosure, "")
	deadline := time.Now().Add(3 * time.Second)
	for s.h.transport.IsConnected(gone.id) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	open := func(how string, resp *http.Response) string {
		t.Helper()
		body := decodeBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s to an offline agent = %d %+v", how, resp.StatusCode, body)
		}
		cid, _ := body["correlation_id"].(string)
		if ask, ok := s.asks.Get(cid); !ok || ask.Closed {
			t.Fatalf("%s: the send is not open: %+v", how, ask)
		}
		if strings.HasPrefix(how, "/ask") && body["deferred"] != true {
			t.Fatalf("%s: the response does not say it waits: %+v", how, body)
		}
		return cid
	}
	// A live Telegram bridge (inbox_surface) sending as itself: the
	// production path, which resolves to the human through the bridge peer.
	s.connect(t, map[string]any{"display_name": "telegram", "circle": "default", "backend": "claude-code",
		"role": "service", "path": "/telegram", "capabilities": []string{proto.CapInboxSurface}}, nil)
	var cids []string
	for _, from := range []string{"prass", "dashboard", "telegram"} {
		cids = append(cids, open("/ask from "+from, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": from, "to_peer": string(gone.id), "text": "from " + from})))
	}
	// A reply on a closed item is mail on its thread (#994): it opens
	// nothing, and it waits for the agent as a notify does.
	replied := decodeBody(t, postJSON(t, s.srv.URL+"/inbox/"+held.ID+"/reply", map[string]any{"surface": "telegram", "text": "main, when you are back"}))
	if replied["action"] != "replied" || replied["correlation_id"] != nil {
		t.Fatalf("/inbox/{id}/reply to an offline agent = %+v", replied)
	}
	// A schedule the human set fires while the agent is away: it waits too.
	scheduled, _, err := s.mcpDel.OpenScheduledAsk(context.Background(), "prass", string(gone.id), "scheduled: rebase", nil, "push")
	if err != nil {
		t.Fatalf("the human's scheduled ask to an offline agent failed: %v", err)
	}
	cids = append(cids, scheduled)
	// The human forwards an open ask they hold to the offline agent: the
	// delegation waits too (#762 item 18).
	held2 := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "who owns the port?"}))
	heldCID := held2["correlation_id"].(string)
	fwd := decodeBody(t, postJSON(t, s.srv.URL+"/conversation", map[string]any{"forward": s.itemFor(t, heldCID).ID, "to": string(gone.id), "text": "yours", "idempotency_key": "fwd-offline"}))
	if fwd["forwarded"] != "delegated" {
		t.Fatalf("forwarding an open ask to an offline agent = %+v", fwd)
	}
	if ask, ok := s.asks.Get(heldCID); !ok || ask.Closed || ask.ToPeerID != gone.id {
		t.Fatalf("the forwarded ask is not open with gone: %+v", ask)
	}
	cids = append(cids, heldCID)

	// An agent's ask still fails loud.
	if resp := postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": string(gone.id), "text": "you there?"}); resp.StatusCode == http.StatusOK {
		body := decodeBody(t, resp)
		if ask, ok := s.asks.Get(body["correlation_id"].(string)); ok && !ask.Closed {
			t.Fatalf("an agent's ask to an offline agent was deferred: %+v", body)
		}
	}

	// Back: every human send arrives.
	back := s.connect(t, map[string]any{"display_name": "gone", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/gone", "peer_id": string(gone.id)}, nil)
	for _, cid := range cids {
		back.waitFrame(func(f map[string]any) bool { return f["correlation_id"] == cid })
	}
	back.waitFrame(func(f map[string]any) bool { return strings.Contains(fmt.Sprint(f["text"]), "main, when you are back") })
}

// #762 item 1: a surface forwards by its own message id (forward_ref with
// surface), as Telegram's swipe-reply /fwd does.
func TestConversationForwardBySurfaceRef(t *testing.T) {
	s := newInboxStack(t)
	var pushed atomic.Int32
	s.connect(t, map[string]any{"display_name": "telegram", "circle": "default", "backend": "claude-code",
		"role": "service", "path": "/telegram", "capabilities": []string{proto.CapInboxSurface}},
		func(map[string]any, int) map[string]any {
			n := strconv.Itoa(500 + int(pushed.Add(1)) - 1) // 500, 501, ...
			return map[string]any{"status": "pushed", "surface_ref": n, "surface_refs": []string{n}}
		})
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)
	asked := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "port?"}))
	cid := asked["correlation_id"].(string)
	s.waitStage(t, cid, "surface_pushed")

	// A note from alpha filed under its open ask, pushed as 501: forwarding
	// it by its own message forwards the note and leaves the ask where it is.
	note := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "still working on the port", "correlation_id": cid}))
	s.waitStage(t, note["delivery_id"].(string), "surface_pushed")
	post := func(body map[string]any) (int, map[string]any) {
		resp := postJSON(t, s.srv.URL+"/conversation", body)
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	if code, sent := post(map[string]any{"forward_ref": "501", "surface": "telegram", "to": string(beta.id), "idempotency_key": "f0"}); code != 200 || sent["forwarded"] != "sent" {
		t.Fatalf("forwarding the note = %d %+v, want it sent on, quoted", code, sent)
	}
	if ask, _ := s.asks.Get(cid); ask.ToPeerID == beta.id {
		t.Fatal("forwarding the note moved the ask")
	}
	code, fwd := post(map[string]any{"forward_ref": "500", "surface": "telegram", "to": string(beta.id), "text": "yours", "idempotency_key": "f1"})
	if code != 200 || fwd["forwarded"] != "delegated" || fwd["correlation_id"] != cid {
		t.Fatalf("forward by ref = %d %+v", code, fwd)
	}
	if ask, _ := s.asks.Get(cid); ask.ToPeerID != beta.id {
		t.Fatalf("the ask did not move to beta: %+v", ask)
	}
	if code, _ := post(map[string]any{"forward_ref": "999", "surface": "telegram", "to": string(beta.id), "idempotency_key": "f2"}); code != 404 {
		t.Fatalf("an unknown ref = %d, want 404", code)
	}
	if code, _ := post(map[string]any{"forward_ref": "500", "to": string(beta.id), "idempotency_key": "f3"}); code != 400 {
		t.Fatalf("forward_ref without surface = %d, want 400", code)
	}
}

// #762 item 22: a human send that ends with no answer is announced to the
// surface it was written on, under the human's message; an answered one is
// not (the answer arrives itself).
func TestUnansweredSendIsAnnouncedToItsSurface(t *testing.T) {
	s := newInboxStack(t)
	tg := s.connect(t, map[string]any{"display_name": "telegram", "circle": "default", "backend": "claude-code",
		"role": "service", "path": "/telegram", "capabilities": []string{proto.CapInboxSurface}}, nil)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	gone := s.connect(t, map[string]any{"display_name": "gone", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/gone"}, nil)
	_ = gone.conn.Close(websocket.StatusNormalClosure, "")
	deadline := time.Now().Add(3 * time.Second)
	for s.h.transport.IsConnected(gone.id) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	// The human's explicit asks, written on Telegram (a send is mail, which
	// never expires).
	send := func(to proto.PeerID, ref string) string {
		t.Helper()
		body := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(s.human), "to_peer": string(to), "text": "status?", "origin": map[string]any{"surface": "telegram", "ref": ref}}))
		cid, _ := body["correlation_id"].(string)
		if cid == "" {
			t.Fatalf("ask = %+v", body)
		}
		return cid
	}
	answered := send(alpha.id, "700")
	decodeBody(t, postJSON(t, s.srv.URL+"/ack", map[string]any{"correlation_id": answered, "from_peer": string(alpha.id), "message": "green"}))
	expired := send(gone.id, "701")
	if _, closed := s.asks.Close(context.Background(), expired, "expired"); !closed {
		t.Fatal("could not expire the send")
	}
	frame := tg.waitFrame(func(f map[string]any) bool { return f["type"] == "inbox_resolved" })
	refs, _ := frame["refs"].([]any)
	if frame["sent_to"] != "gone-claude-code" || frame["resolution"] != "expired" || len(refs) != 1 || refs[0] != "701" {
		t.Fatalf("the announcement = %+v", frame)
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(tg.framesWhere(func(f map[string]any) bool { return f["type"] == "inbox_resolved" })); n != 1 {
		t.Fatalf("%d inbox_resolved frames, want only the expired send's", n)
	}

	// #1090: a send given up undelivered (#1009) is announced too, as lost:
	// an ask closed undelivered, and mail never taken.
	undelivered := send(gone.id, "702")
	if _, closed := s.asks.Close(context.Background(), undelivered, service.CloseUndelivered); !closed {
		t.Fatal("could not close the send undelivered")
	}
	lost := func(ref string) map[string]any {
		t.Helper()
		return tg.waitFrame(func(f map[string]any) bool {
			refs, _ := f["refs"].([]any)
			return f["type"] == "inbox_resolved" && len(refs) == 1 && refs[0] == ref
		})
	}
	if frame := lost("702"); frame["resolution"] != "lost" || frame["sent_to"] != "gone-claude-code" {
		t.Fatalf("the undelivered ask's announcement = %+v", frame)
	}
	mail, err := s.h.humanSend(context.Background(), s.human, string(gone.id), "deploy?", nil, "", "telegram", "703")
	if err != nil {
		t.Fatal(err)
	}
	item, err := s.store.InboxItem(context.Background(), mail.ID)
	if err != nil || item == nil || item.TraceID == "" {
		t.Fatalf("the mail's item = %+v, %v", item, err)
	}
	s.h.inbox.MarkSentLost(context.Background(), item.TraceID, "not taken after 5 tries")
	if frame := lost("703"); frame["resolution"] != "lost" || frame["reason"] != "not taken after 5 tries" {
		t.Fatalf("the lost mail's announcement = %+v", frame)
	}
}

// A hub wired without messaging refuses the human's send loudly: there is
// no ask to fall back to, since a send is mail (#798).
func TestHumanSendWithoutMessagingIsRefused(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	s.h.messaging = nil
	_, err := s.h.humanSend(context.Background(), s.human, string(alpha.id), "hi", nil, "", "dashboard", "")
	var re *routeError
	if !errors.As(err, &re) || re.status != http.StatusServiceUnavailable {
		t.Fatalf("send without messaging = %v, want 503", err)
	}
	if open := s.asks.OpenCount(); open != 0 {
		t.Fatalf("%d asks opened", open)
	}
}
