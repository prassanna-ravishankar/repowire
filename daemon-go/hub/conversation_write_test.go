package hub

import (
	"net/http"
	"testing"

	"github.com/repowire/repowire/daemon-go/service"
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
