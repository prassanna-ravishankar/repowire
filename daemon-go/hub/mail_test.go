package hub

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// conversationItem is item id as GET /conversation shows it in peer's view.
func (s *inboxStack) conversationItem(t *testing.T, peer, id string) map[string]any {
	t.Helper()
	for _, raw := range anyList(s.conversation(t, "peer="+url.QueryEscape(peer))["items"]) {
		if item := raw.(map[string]any); item["id"] == id {
			return item
		}
	}
	t.Fatalf("item %s is not in %s's conversation", id, peer)
	return nil
}

// waitItemState waits until item id reads want in peer's conversation.
func (s *inboxStack) waitItemState(t *testing.T, peer, id, want string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		item := s.conversationItem(t, peer, id)
		if item["state"] == want {
			return item
		}
		if time.Now().After(deadline) {
			t.Fatalf("item %s state = %v, want %s: %+v", id, item["state"], want, item)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The human's send is mail: it opens nothing, the agent is not reminded of
// it, and it reads sent, then read once the agent has it (a push, or
// read_message for an agent in pull mode).
func TestHumanSendIsMail(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	ctx := context.Background()

	sent := decodeBody(t, postJSON(t, s.srv.URL+"/conversation", map[string]any{"text": "ship it", "to": string(alpha.id), "idempotency_key": "m1"}))
	id, _ := sent["id"].(string)
	if sent["ok"] != true || id == "" || sent["correlation_id"] != nil || sent["message_id"] == nil {
		t.Fatalf("send = %+v", sent)
	}
	if n := s.asks.OpenCount(); n != 0 {
		t.Fatalf("the send opened %d asks", n)
	}
	alpha.waitFrame(func(f map[string]any) bool { return f["message_id"] == sent["message_id"] })
	// Pushed into the agent's context: read.
	item := s.waitItemState(t, string(alpha.id), id, "read")
	if at, _ := item["read_at"].(string); at == "" || item["message_id"] != sent["message_id"] {
		t.Fatalf("read item = %+v", item)
	}
	// Nothing for the Stop hook to remind the agent of.
	if asks := anyList(decodeBody(t, httpGet(t, s.srv.URL+"/asks/pending?peer_id="+url.QueryEscape(string(alpha.id))))["asks"]); len(asks) != 0 {
		t.Fatalf("pending asks = %+v", asks)
	}
	if caps, _ := decodeBody(t, httpGet(t, s.srv.URL+"/conversations"))["capabilities"].(map[string]any); caps["mail"] != true {
		t.Fatalf("capabilities = %+v", caps)
	}
	// The human's own surface marking it read is not the receipt.
	if _, err := s.store.MarkInboxRead(ctx, id, "dashboard"); err != nil {
		t.Fatal(err)
	}

	// Pull mode: a nudge is not a read; read_message is.
	if err := messages.SetMode(ctx, alpha.id, service.MessageDeliveryPull); err != nil {
		t.Fatal(err)
	}
	later := decodeBody(t, postJSON(t, s.srv.URL+"/conversation", map[string]any{"text": "and the notes", "to": string(alpha.id), "idempotency_key": "m2"}))
	laterID, mid := later["id"].(string), later["message_id"].(string)
	alpha.waitFrame(func(f map[string]any) bool { return f["message_id"] == mid })
	time.Sleep(100 * time.Millisecond)
	if st := s.conversationItem(t, string(alpha.id), laterID)["state"]; st != "sent" {
		t.Fatalf("a nudged send reads %v, want sent", st)
	}
	if _, err := s.h.readMessage(ctx, mid, alpha.id, false); err != nil {
		t.Fatalf("read_message: %v", err)
	}
	s.waitItemState(t, string(alpha.id), laterID, "read")
}

// The mail model's one-time step: the human's open asks to agents here
// become mail; the agents' questions to the human are left open. An agent
// still away gets the message when it is back, and an ack with a message
// still reaches the human on the thread.
func TestHumanSendsBecomeMail(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	ctx := context.Background()

	open, openItem := humanAsk(t, s, string(alpha.id), "rebase please")
	question := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "human", "text": "which region?"}))
	questionCID := question["correlation_id"].(string)

	n, err := s.inbox.HumanSendsToMail(ctx)
	if err != nil || n != 1 {
		t.Fatalf("became mail: %d, %v", n, err)
	}
	if ask, _ := s.asks.Get(open); !ask.Closed || ask.CloseReason != service.CloseMail {
		t.Fatalf("the human's ask = %+v", ask)
	}
	if ask, _ := s.asks.Get(questionCID); ask.Closed {
		t.Fatal("the agent's question was closed")
	}
	// It reached alpha as an ask before it became mail: read.
	if st := s.conversationItem(t, string(alpha.id), openItem)["state"]; st != "read" {
		t.Fatalf("the migrated send reads %v, want read", st)
	}
	if n, _ := s.inbox.HumanSendsToMail(ctx); n != 0 {
		t.Fatalf("a second run changed %d", n)
	}

	// An ack with a message, from an agent that read the old ask frame.
	if resp := ackAs(t, s, string(alpha.id), open, "rebased"); resp.StatusCode != 200 {
		t.Fatalf("ack on mail = %d", resp.StatusCode)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		rows, err := s.store.InboxIndex(ctx)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, r := range rows {
			if r.Direction == state.InboxIn && r.CorrelationID == open && r.Kind != "ask" {
				found = true
			}
		}
		if found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the ack's message did not reach the human")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A queued copy of the human's ask survives its migration as a message.
func TestQueuedHumanAskBecomesMail(t *testing.T) {
	s := newInboxStack(t)
	ctx := context.Background()
	gone := s.connect(t, map[string]any{"display_name": "gone", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/gone"}, nil)
	_ = gone.conn.Close(1000, "")
	deadline := time.Now().Add(3 * time.Second)
	for s.h.transport.IsConnected(gone.id) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if resp := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(s.human), "to_peer": string(gone.id), "text": "when you are back"})); resp["correlation_id"] == nil {
		t.Fatalf("ask = %+v", resp)
	}
	if n, err := s.inbox.HumanSendsToMail(ctx); err != nil || n != 1 {
		t.Fatalf("became mail: %d, %v", n, err)
	}
	back := s.connect(t, map[string]any{"display_name": "gone", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/gone", "peer_id": string(gone.id)}, nil)
	f := back.waitFrame(func(f map[string]any) bool { return strings.Contains(fmt.Sprint(f["text"]), "when you are back") })
	if f["type"] != "notify" || f["correlation_id"] != nil {
		t.Fatalf("the replayed copy = %+v", f)
	}
}

// Old clients against a mail send (TestFlight 37, and the web until PR 5):
// they settle a send by its id (the human's own item, which GET /conversation
// shows) and retry under the same idempotency key; neither needs a
// correlation_id. The response keeps both, and a retry sends nothing again.
func TestMailSendKeepsTheOldClientContract(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	body := map[string]any{"text": "deploy when green", "to": string(alpha.id), "idempotency_key": "ios-outgoing-1", "surface": "ios"}
	sent := decodeBody(t, postJSON(t, s.srv.URL+"/conversation", body))
	id, _ := sent["id"].(string)
	if sent["ok"] != true || !strings.HasPrefix(id, "inb-") || sent["peer"] != string(alpha.id) || sent["duplicate"] != false {
		t.Fatalf("send = %+v", sent)
	}
	item := s.conversationItem(t, string(alpha.id), id)
	if from, _ := item["from"].(map[string]any); from["role"] != "human" || item["state"] == "open" {
		t.Fatalf("the send's item = %+v", item)
	}
	again := decodeBody(t, postJSON(t, s.srv.URL+"/conversation", body))
	if again["id"] != id || again["duplicate"] != true {
		t.Fatalf("retry = %+v", again)
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(alpha.framesWhere(func(f map[string]any) bool { return f["text"] == "deploy when green" })); n != 1 {
		t.Fatalf("the agent got the send %d times", n)
	}
}

// A Telegram reply to an agent's mail (a notify to the human) threads onto
// it: a message to the agent, in_reply_to the item, opening nothing.
func TestTelegramReplyToAgentMailThreads(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	note := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": "human", "text": "CI is green on main"}))
	noteID, _ := note["inbox_item_id"].(string)
	if noteID == "" {
		t.Fatalf("notify = %+v", note)
	}
	reply := decodeBody(t, postJSON(t, s.srv.URL+"/inbox/"+noteID+"/reply", map[string]any{"surface": "telegram", "text": "ship it"}))
	mid, _ := reply["message_id"].(string)
	if reply["action"] != "replied" || mid == "" || reply["correlation_id"] != nil || s.asks.OpenCount() != 0 {
		t.Fatalf("reply = %+v", reply)
	}
	f := alpha.waitFrame(func(f map[string]any) bool { return f["message_id"] == mid })
	if f["type"] != "notify" || !strings.Contains(fmt.Sprint(f["text"]), "ship it") {
		t.Fatalf("frame = %+v", f)
	}
	if msg := mustMessage(t, s.store, mid); msg.InReplyTo != noteID || msg.Surface != "telegram" {
		t.Fatalf("the reply = %+v", msg)
	}
}
