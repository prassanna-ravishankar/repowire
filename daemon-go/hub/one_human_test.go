package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// storedSurfaces is where the inbound item matching match was pushed, read
// from its inbox_stored trace: the targets Store chose, in one step, so the
// check does not race the asynchronous pushes.
func (s *inboxStack) storedSurfaces(t *testing.T, match func(state.InboxItem) bool) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		items, _ := s.store.ListInbox(context.Background(), state.InboxFilter{})
		for _, it := range items {
			if !match(it) {
				continue
			}
			rows, _ := s.store.StagesFor(context.Background(), it.TraceID)
			for _, r := range rows {
				if r.Stage == "inbox_stored" && r.Detail["item_id"] == it.ID {
					return fmt.Sprint(r.Detail["surfaces"])
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no matching inbox item was stored")
	return ""
}

func answerTo(cid string) func(state.InboxItem) bool {
	return func(it state.InboxItem) bool { return it.CorrelationID == cid && it.Kind == "answer" }
}

func withText(text string) func(state.InboxItem) bool {
	return func(it state.InboxItem) bool { return it.Text == text }
}

// One human (#740 step 1c): the web sends as "dashboard" and that is the
// human. Its ask is the human's own item (with its surface), agents read it
// as @human, the bridge is unlisted, and its trace names the human.
// Recording is never narrowed; the push is: an answer to the human's ask or
// a reply in its thread goes to the surface it came from while that surface
// is live, else everywhere; a thread an agent started fans out.
func TestOneHumanThroughTheDashboard(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	bridge := s.connect(t, map[string]any{"display_name": "telegram", "circle": "default", "backend": "claude-code",
		"role": "service", "path": "/telegram", "capabilities": []string{proto.CapInboxSurface}}, telegramSurface)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	s.openStream(t, "?surface=dashboard")
	s.dashboardLive(t, true)
	ask := func(from string, origin map[string]any, text string) string {
		t.Helper()
		body := map[string]any{"from_peer": from, "to_peer": string(alpha.id), "text": text}
		if origin != nil {
			body["origin"] = origin
		}
		cid := decodeBody(t, postJSON(t, s.srv.URL+"/ask", body))["correlation_id"].(string)
		alpha.waitFrame(func(f map[string]any) bool { return f["correlation_id"] == cid })
		return cid
	}
	answer := func(cid, text string) {
		t.Helper()
		decodeBody(t, postJSON(t, s.srv.URL+"/ack", map[string]any{"correlation_id": cid, "from_peer": string(alpha.id), "message": text}))
	}

	// The web's ask is the human's.
	web := ask("dashboard", nil, "ship it?")
	frame := alpha.waitFrame(func(f map[string]any) bool { return f["correlation_id"] == web })
	if frame["from_role"] != "human" {
		t.Fatalf("the dashboard's ask reached alpha as %+v", frame)
	}
	items := anyList(s.conversation(t, "peer="+string(alpha.id))["items"])
	if len(items) != 1 {
		t.Fatalf("the human's web ask is not in the conversation: %+v", items)
	}
	webItem := items[0].(map[string]any)
	if webItem["from"].(map[string]any)["role"] != "human" || webItem["surface"] != "web" {
		t.Fatalf("the human's web ask = %+v", webItem)
	}
	if row := s.waitStage(t, web, "created"); row.FromPeerID != string(s.human) {
		t.Fatalf("the ask's trace records %q as its sender, want the human", row.FromPeerID)
	}
	if b, _ := s.h.ask.reg.GetPeerByName("telegram", nil); b == nil || b.PeerID != bridge.id || s.h.listedByDefault(b) {
		t.Fatalf("the Telegram bridge must stay registered and unlisted: %+v", b)
	}

	// Pushes: back to the origin, by thread or by in_reply_to.
	answer(web, "shipped")
	if got := s.storedSurfaces(t, answerTo(web)); got != "[dashboard]" {
		t.Fatalf("the answer to a web ask pushed to %s, want only the dashboard", got)
	}
	tg := ask("telegram", map[string]any{"surface": "telegram"}, "status?")
	answer(tg, "green")
	if got := s.storedSurfaces(t, answerTo(tg)); got != "[telegram]" {
		t.Fatalf("the answer to a Telegram ask pushed to %s, want only Telegram", got)
	}
	decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": "human", "text": "follow-up", "in_reply_to": webItem["id"]}))
	if got := s.storedSurfaces(t, withText("follow-up")); got != "[dashboard]" {
		t.Fatalf("a reply to the web ask pushed to %s, want only the dashboard", got)
	}
	// A thread alpha started fans out, progress on it too.
	own := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "human", "text": "merge?"}))
	if got := s.storedSurfaces(t, withText("merge?")); got != "[dashboard telegram]" {
		t.Fatalf("alpha's own ask pushed to %s, want everywhere", got)
	}
	decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": "human", "text": "still on it", "correlation_id": own["correlation_id"]}))
	if got := s.storedSurfaces(t, withText("still on it")); got != "[dashboard telegram]" {
		t.Fatalf("progress on alpha's ask pushed to %s, want everywhere", got)
	}

	// The origin gone: the answer goes everywhere live rather than stranding.
	tg2 := ask("telegram", map[string]any{"surface": "telegram"}, "and now?")
	_ = bridge.conn.Close(websocket.StatusNormalClosure, "")
	deadline := time.Now().Add(3 * time.Second)
	for s.h.transport.IsConnected(bridge.id) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	answer(tg2, "done")
	if got := s.storedSurfaces(t, answerTo(tg2)); got != "[dashboard]" {
		t.Fatalf("with Telegram gone the answer pushed to %s, want the other surfaces", got)
	}

	// An alias addresses the human; it never names it for a lifecycle change.
	if code, _ := s.h.unregisterPeerImpl(httptest.NewRequest("DELETE", "/peers/slack", nil), "slack", nil, true); code != 404 {
		t.Fatalf("unregistering \"slack\" = %d, want 404", code)
	}
	if _, ok := s.h.ask.reg.GetPeer(s.human); !ok {
		t.Fatal("unregistering an alias removed the human")
	}
	// Nor for a peer's own settings (#743).
	for _, alias := range []string{"dashboard", "slack", "human"} {
		var re *routeError
		if _, err := s.h.setMessageDelivery(context.Background(), alias, "pull"); !errors.As(err, &re) || re.status != 404 {
			t.Fatalf("setting %q's message delivery: %v, want 404", alias, err)
		}
	}
}
