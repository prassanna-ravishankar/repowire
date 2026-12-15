package mobile

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// The first message after a start sets the chat's reply keyboard (the current
// one, or none when it is off) so an old /select-era keyboard never lingers;
// later messages leave it alone.
func TestTheFirstMessageReplacesAStaleKeyboard(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		api := newFakeTelegramAPI(t, nil)
		bot, _ := newSurfaceBot(t, api.URL, "http://127.0.0.1:1")
		bot.setKeyboard(enabled)
		bot.handleInboxItem(context.Background(), inboxFrame("inb-1", "notify", "one", "", nil))
		bot.handleInboxItem(context.Background(), inboxFrame("inb-2", "notify", "two", "", nil))
		sent := api.sent()
		if len(sent) != 2 {
			t.Fatalf("sent = %d", len(sent))
		}
		first, _ := sent[0].payload["reply_markup"].(map[string]any)
		if enabled && first["keyboard"] == nil || !enabled && first["remove_keyboard"] != true {
			t.Fatalf("enabled=%v: first message markup = %v", enabled, sent[0].payload["reply_markup"])
		}
		if _, has := sent[1].payload["reply_markup"]; has {
			t.Fatalf("enabled=%v: the second message set the keyboard again", enabled)
		}
	}
}

// echoDaemon serves what the echo reads: the item around an id, its pushes,
// and the rendered record.
type echoDaemon struct {
	mu       sync.Mutex
	state    string
	surface  string
	rendered string
	warning  string
}

func (d *echoDaemon) serve(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		switch {
		case strings.HasPrefix(r.URL.Path, "/conversation"):
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{map[string]any{
				"id": "inb-9", "text": "ship **it**", "state": d.state, "surface": d.surface, "delivery_warning": d.warning,
				"to": map[string]any{"name": "orchestrator-claude-code", "label": "Orchestrator"},
			}}})
		case r.URL.Path == "/inbox/inb-9/rendered":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			d.rendered = textField(body, "surface_ref")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case r.URL.Path == "/inbox/inb-9":
			pushes := []any{}
			if d.rendered != "" {
				pushes = append(pushes, map[string]any{"surface": "telegram", "surface_ref": d.rendered})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "inb-9", "pushes": pushes})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

// A send of the human's from the app is echoed once, muted, recorded as its
// rendering here (so a swipe-reply continues the thread), and its state line
// is edited only when the state changes. A send written here is not echoed.
func TestHumanSendsFromElsewhereAreEchoed(t *testing.T) {
	d := &echoDaemon{state: "open", surface: "app"}
	daemonSrv := d.serve(t)
	defer daemonSrv.Close()
	api := newFakeTelegramAPI(t, nil)
	bot, _ := newSurfaceBot(t, api.URL, daemonSrv.URL)
	bot.setKeyboard(false)
	event := map[string]any{"type": "conversation_item", "item_id": "inb-9", "peer": "repow-o", "from_role": "human", "surface": "app", "op": "added"}
	ctx := context.Background()

	bot.echo(ctx, event)
	sent := api.sent()
	if len(sent) != 1 || sent[0].method != "sendMessage" || sent[0].payload["disable_notification"] != true {
		t.Fatalf("echo = %+v", sent)
	}
	if text := sent[0].payload["text"].(string); text != "You (from the app) → Orchestrator · waiting for a reply\nship <b>it</b>" {
		t.Fatalf("echo text = %q", text)
	}
	if d.rendered == "" {
		t.Fatal("the echo was not recorded as the item's rendering")
	}

	bot.echo(ctx, event) // the same state again: nothing
	if n := len(api.allCalls()); n != 1 {
		t.Fatalf("an unchanged state edited the echo (%d calls)", n)
	}
	d.mu.Lock()
	d.state = "answered"
	d.mu.Unlock()
	event["op"] = "updated"
	bot.echo(ctx, event)
	all := api.allCalls()
	if len(all) != 2 || all[1].method != "editMessageText" || !strings.Contains(all[1].payload["text"].(string), "· answered") || all[1].payload["message_id"] != float64(301) {
		t.Fatalf("state change = %+v", all[len(all)-1])
	}

	own := map[string]any{"type": "conversation_item", "item_id": "inb-9", "peer": "repow-o", "from_role": "human", "surface": "telegram", "op": "added"}
	bot.echo(ctx, own)
	agent := map[string]any{"type": "conversation_item", "item_id": "inb-9", "peer": "repow-o", "from_role": "agent", "surface": "app", "op": "added"}
	bot.echo(ctx, agent)
	if n := len(api.allCalls()); n != 2 {
		t.Fatalf("echoed a send written here, or an agent's item (%d calls)", n)
	}
}

// allCalls is every Bot API call, edits included (sent is sendMessage only).
func (a *fakeTelegramAPI) allCalls() []telegramCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]telegramCall(nil), a.calls...)
}

// A failed send reads "not delivered", as in the app; a recipient with no
// name reads "an agent" (on its machine), never a bare "@".
func TestEchoWordsAndNamelessRecipient(t *testing.T) {
	if got := sendStateWords("failed"); got != "not delivered" {
		t.Fatalf("failed = %q", got)
	}
	if got := echoHeader(echoSend{Surface: "app", Label: senderLabel("", "", map[string]any{"machine": "desk"}), State: "open"}); got != "You (from the app) → an agent on desk · waiting for a reply" {
		t.Fatalf("header = %q", got)
	}
	if got := echoHeader(echoSend{Surface: "cli", Label: senderLabel("", "", nil)}); got != "You (from the CLI) → an agent" {
		t.Fatalf("header = %q", got)
	}
}

// The human's mail reads sent, then read, in the echo: never "waiting for a
// reply", which only an ask to another machine still shows.
func TestEchoOfMailReadsSentThenRead(t *testing.T) {
	for state, want := range map[string]string{"sent": "You (from the app) → alpha · sent", "read": "You (from the app) → alpha · read"} {
		if got := echoHeader(echoSend{Surface: "app", Label: "alpha", State: state}); got != want {
			t.Fatalf("%s: header = %q, want %q", state, got, want)
		}
	}
}

// An uncertain delivery shows on the echo as a note under it, posted once
// when the caveat appears, though the send's state is still "sent"; the
// echo itself is not edited, so its split into messages never moves (#1435
// review).
func TestAnEchoShowsAnUncertainDelivery(t *testing.T) {
	d := &echoDaemon{state: "sent", surface: "app"}
	daemonSrv := d.serve(t)
	defer daemonSrv.Close()
	api := newFakeTelegramAPI(t, nil)
	bot, _ := newSurfaceBot(t, api.URL, daemonSrv.URL)
	bot.setKeyboard(false)
	event := map[string]any{"type": "conversation_item", "item_id": "inb-9", "peer": "repow-o", "from_role": "human", "surface": "app", "op": "added"}
	ctx := context.Background()
	bot.echo(ctx, event)
	d.mu.Lock()
	d.warning = "delivery to bob is uncertain; do not resend"
	d.mu.Unlock()
	event["op"] = "updated"
	bot.echo(ctx, event)
	all := api.allCalls()
	if len(all) != 2 || all[1].method != "sendMessage" || all[1].payload["text"] != "⚠️ delivery to bob is uncertain; do not resend" {
		t.Fatalf("calls %+v, want a note under the echo", all)
	}
	reply, _ := all[1].payload["reply_parameters"].(map[string]any)
	if reply["message_id"] != float64(301) {
		t.Fatalf("note replies to %v, want the echo (301)", reply["message_id"])
	}
	// The echo's own text never moved: it was not edited.
	bot.echo(ctx, event)
	if n := len(api.allCalls()); n != 2 {
		t.Fatalf("an unchanged caveat posted again (%d calls)", n)
	}
}
