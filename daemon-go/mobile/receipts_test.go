package mobile

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// readEvent is the daemon's event for the human's send item, read by its
// agent, as written on surface.
func readEvent(item, surface string) map[string]any {
	return map[string]any{"type": "conversation_item", "op": "updated", "item_id": item, "from_role": "human", "surface": surface, "state": "read"}
}

// fakeConversation is a daemon whose POST /conversation accepts every send
// as item.
func fakeConversation(t *testing.T, item string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "id": item, "peer": "carol"})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The receipt pairs a send with its read in either order, once, and only
// for a read of the human's own send from this surface.
func TestReadReceiptsPairOnceInEitherOrder(t *testing.T) {
	var r readReceipts
	if r.sent("inb-1", "501") != "" || r.readNow("inb-1") != "501" || r.readNow("inb-1") != "" {
		t.Fatal("sent then read: the read should mark 501 once")
	}
	if r.readNow("inb-2") != "" || r.sent("inb-2", "502") != "502" || r.readNow("inb-2") != "" {
		t.Fatal("read then sent: the send should mark 502 at once, and nothing after")
	}
	for name, event := range map[string]map[string]any{
		"another surface": readEvent("inb-3", "slack"),
		"still sent":      {"type": "conversation_item", "item_id": "inb-3", "from_role": "human", "surface": "telegram", "state": "sent"},
		"an agent's item": {"type": "conversation_item", "item_id": "inb-3", "from_role": "agent", "surface": "telegram", "state": "read"},
	} {
		if got := readItem(event, "telegram"); got != "" {
			t.Errorf("%s: readItem = %q, want none", name, got)
		}
	}
	if readItem(readEvent("inb-3", "telegram"), "telegram") != "inb-3" {
		t.Fatal("a read of a Telegram send is not recognised")
	}
}

// Telegram: 👍 when the human's message is sent, replaced by 👀 when its
// agent reads it; a read that beats the send's response still lands.
func TestTelegramMarksTheHumansMessageReadWithEyes(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	bot, _ := newSurfaceBot(t, api.URL, fakeConversation(t, "inb-9").URL)
	ctx := context.Background()
	if err := bot.sendConversation(ctx, map[string]any{"text": "ship it", "to": "carol"}, 77); err != nil {
		t.Fatal(err)
	}
	bot.markRead(ctx, readEvent("inb-other", "telegram")) // not this bridge's send
	bot.markRead(ctx, readEvent("inb-9", "telegram"))
	bot.markRead(ctx, readEvent("inb-9", "telegram")) // a repeat marks nothing
	// Read before the response: the event comes first, the send marks it.
	bot.markRead(ctx, readEvent("inb-10", "telegram"))
	bot.noteSent(ctx, "inb-10", 78)

	var got []string
	for _, c := range api.calls {
		if c.method == "setMessageReaction" {
			emoji := c.payload["reaction"].([]any)[0].(map[string]any)["emoji"]
			got = append(got, jsonInt(int64(c.payload["message_id"].(float64)))+emoji.(string))
		}
	}
	if want := "77👍,77👀,78👀"; strings.Join(got, ",") != want {
		t.Fatalf("reactions = %v, want %s", got, want)
	}
	if len(api.sent()) != 0 {
		t.Fatalf("a read receipt is a reaction, not a message: %v", api.sent())
	}
}

// Slack: :eyes: joins the 👍 on the human's message when its agent reads
// it, with no message in the thread.
func TestSlackMarksTheHumansMessageReadWithEyes(t *testing.T) {
	api := newFakeSlackAPI(t, nil)
	bot, _ := newSlackSurface(t, api.URL, fakeConversation(t, "inb-9").URL)
	ctx := context.Background()
	if err := bot.sendConversation(ctx, map[string]any{"text": "ship it", "to": "carol"}, "1.000100", "1.000100"); err != nil {
		t.Fatal(err)
	}
	bot.markRead(ctx, readEvent("inb-9", "telegram")) // another surface's send
	bot.markRead(ctx, readEvent("inb-9", "slack"))

	var got []string
	for _, c := range api.calls {
		if c.method == "reactions.add" {
			got = append(got, c.payload["timestamp"].(string)+":"+c.payload["name"].(string))
		}
	}
	if want := "1.000100:+1,1.000100:eyes"; strings.Join(got, ",") != want {
		t.Fatalf("reactions = %v, want %s", got, want)
	}
	if len(api.posts()) != 0 {
		t.Fatalf("a read receipt is a reaction, not a message: %v", api.posts())
	}
}

// Slack: an uncertain send's caveat is its confirmation. Without the
// reactions scope it is posted in place of "✓ Sent", never beside it; a
// failure to post it still finishes the send (#1369 review).
func TestSlackConfirmsAnUncertainSendWithItsWarning(t *testing.T) {
	const warning = "delivery to carol@beta is uncertain; do not send it again"
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "id": "inb-9", "peer": "carol", "warning": warning})
	}))
	t.Cleanup(daemon.Close)
	for _, postFails := range []bool{false, true} {
		api := newFakeSlackAPI(t, func(_ int, call slackCall, w http.ResponseWriter) bool {
			switch {
			case call.method == "reactions.add":
				_, _ = w.Write([]byte(`{"ok":false,"error":"missing_scope"}`))
				return true
			case call.method == "chat.postMessage" && postFails:
				_, _ = w.Write([]byte(`{"ok":false,"error":"channel_not_found"}`))
				return true
			}
			return false
		})
		bot, _ := newSlackSurface(t, api.URL, daemon.URL)
		if err := bot.sendConversation(context.Background(), map[string]any{"text": "ship it", "to": "carol"}, "1.000100", "1.000100"); err != nil {
			t.Fatalf("postFails=%v: %v", postFails, err)
		}
		var texts []string
		for _, p := range api.posts() {
			texts = append(texts, p.payload["text"].(string))
		}
		if len(texts) == 0 || !strings.Contains(texts[0], "uncertain") {
			t.Fatalf("postFails=%v: posts = %q, want the warning", postFails, texts)
		}
		for _, text := range texts {
			if strings.Contains(text, "Sent to") || strings.Contains(text, "Passed on") {
				t.Fatalf("postFails=%v: an unqualified confirmation was posted: %q", postFails, texts)
			}
		}
	}
}

// An inbox reply the daemon accepted with a warning (an uncertain delivery to
// another machine) says so on the surface it came from, and a failed post
// of the warning never fails the reply (#1435 review).
func TestInboxRepliesShowTheirWarning(t *testing.T) {
	const warning = "delivery to bob@beta is uncertain; do not resend"
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/inbox/reply" {
			_, _ = w.Write([]byte(`{"ok":true,"action":"replied","sent_item":"inb-5","warning":"` + warning + `"}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	t.Cleanup(daemon.Close)

	bot, sent := commandBot(t, daemon.URL)
	update := map[string]any{"update_id": float64(9), "message": map[string]any{
		"message_id": float64(620), "text": "thanks, ship it", "chat": map[string]any{"id": float64(42)},
		"reply_to_message": map[string]any{"message_id": float64(600)},
	}}
	if err := bot.onUpdate(context.Background(), update); err != nil {
		t.Fatal(err)
	}
	if got := sent(); len(got) != 1 || got[0] != "⚠️ "+warning {
		t.Fatalf("telegram said %q", got)
	}

	for _, postFails := range []bool{false, true} {
		api := newFakeSlackAPI(t, func(_ int, call slackCall, w http.ResponseWriter) bool {
			if call.method == "chat.postMessage" && postFails {
				_, _ = w.Write([]byte(`{"ok":false,"error":"channel_not_found"}`))
				return true
			}
			return false
		})
		slack, _ := newSlackSurface(t, api.URL, daemon.URL)
		handled, err := slack.onThreadReply(context.Background(), "1.000100", "1.000200", "thanks, ship it")
		if !handled || err != nil {
			t.Fatalf("postFails=%v: handled %v, %v", postFails, handled, err)
		}
		var texts []string
		for _, p := range api.posts() {
			texts = append(texts, p.payload["text"].(string))
		}
		if len(texts) != 1 || !strings.Contains(texts[0], "uncertain") {
			t.Fatalf("postFails=%v: slack posted %q, want the warning", postFails, texts)
		}
	}
}
