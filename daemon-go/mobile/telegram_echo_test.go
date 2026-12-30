package mobile

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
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
	refs     []string // secondary refs recorded: a reply to any finds the item
	warning  string
	text     string
	failOne  int // refuse this many /rendered calls
}

func (d *echoDaemon) echoText() string {
	if d.text != "" {
		return d.text
	}
	return "ship **it**"
}

func (d *echoDaemon) serve(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		switch {
		case strings.HasPrefix(r.URL.Path, "/conversation"):
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{map[string]any{
				"id": "inb-9", "text": d.echoText(), "state": d.state, "surface": d.surface, "delivery_warning": d.warning,
				"to": map[string]any{"name": "orchestrator-claude-code", "label": "Orchestrator"},
			}}})
		case r.URL.Path == "/inbox/inb-9/rendered" && d.failOne > 0:
			d.failOne--
			w.WriteHeader(http.StatusServiceUnavailable)
		case r.URL.Path == "/inbox/inb-9/rendered":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			d.rendered = textField(body, "surface_ref")
			extra, _ := body["surface_refs"].([]any)
			for _, ref := range extra { // a set, as the daemon's refs are
				if !slices.Contains(d.refs, ref.(string)) {
					d.refs = append(d.refs, ref.(string))
				}
			}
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

// An uncertain delivery shows in the echo's state line, though the send's
// state is still "sent": the first message is edited, nothing is posted under
// it, and clearing the caveat removes only the marker (#1440).
func TestAnEchoShowsAnUncertainDeliveryInItsStateLine(t *testing.T) {
	d := &echoDaemon{state: "sent", surface: "app"}
	daemonSrv := d.serve(t)
	defer daemonSrv.Close()
	api := newFakeTelegramAPI(t, nil)
	bot, _ := newSurfaceBot(t, api.URL, daemonSrv.URL)
	bot.setKeyboard(false)
	event := map[string]any{"type": "conversation_item", "item_id": "inb-9", "peer": "repow-o", "from_role": "human", "surface": "app", "op": "added"}
	ctx := context.Background()
	bot.echo(ctx, event)
	plain := "You (from the app) → Orchestrator · sent\nship <b>it</b>"
	if all := api.allCalls(); len(all) != 1 || all[0].payload["text"] != plain {
		t.Fatalf("echo = %+v", all)
	}
	d.mu.Lock()
	d.warning = "delivery to bob is uncertain; do not resend"
	d.mu.Unlock()
	event["op"] = "updated"
	bot.echo(ctx, event)
	all := api.allCalls()
	want := "You (from the app) → Orchestrator · sent · ⚠️ may not have arrived, don't resend\nship <b>it</b>"
	if len(all) != 2 || all[1].method != "editMessageText" || all[1].payload["message_id"] != float64(301) || all[1].payload["text"] != want {
		t.Fatalf("caveat = %+v, want the echo edited to %q", all[len(all)-1], want)
	}
	bot.echo(ctx, event) // the same caveat again: nothing
	if n := len(api.allCalls()); n != 2 {
		t.Fatalf("an unchanged caveat touched the echo (%d calls)", n)
	}
	d.mu.Lock()
	d.warning = ""
	d.mu.Unlock()
	bot.echo(ctx, event)
	all = api.allCalls()
	if len(all) != 3 || all[2].method != "editMessageText" || all[2].payload["text"] != plain {
		t.Fatalf("cleared caveat = %+v, want the echo back to %q", all[len(all)-1], plain)
	}
}

// A long echo splits the same whatever its state line says, so editing the
// first message as the send goes sent, then uncertain, then read never moves
// a boundary (#1440). Bodies of short paragraphs, offset a little each, are
// the ones a moving header would repack.
func TestAnEchoKeepsItsSplitAsItsStateChanges(t *testing.T) {
	para := "a paragraph of some thirty-odd runes"
	for pad := 0; pad < 48; pad += 4 {
		body := strings.Repeat("x", pad+1) + strings.Repeat("\n\n"+para, 220)
		var want []mdChunk
		for _, send := range []echoSend{
			{Surface: "app", Label: "alpha", State: "sent", Text: body},
			{Surface: "app", Label: "alpha", State: "sent", Warning: "uncertain", Text: body},
			{Surface: "app", Label: "alpha", State: "read", Text: body},
			{Surface: "app", Label: "alpha", State: "open", Warning: "uncertain", Text: body},
		} {
			chunks := echoChunks(send)
			if len(chunks) < 3 {
				t.Fatalf("pad %d: not split: %d messages", pad, len(chunks))
			}
			header := echoHeader(send)
			if !strings.HasPrefix(chunks[0].rich, htmlEscape(header)+"\n") || !strings.HasPrefix(chunks[0].plain, header+"\n") {
				t.Fatalf("pad %d: first message does not start with %q", pad, header)
			}
			for _, c := range chunks {
				if n := utf8.RuneCountInString(c.rich); n > telegramMessageLimit {
					t.Fatalf("pad %d: a message of %d runes", pad, n)
				}
			}
			chunks[0].rich = strings.TrimPrefix(chunks[0].rich, htmlEscape(header))
			chunks[0].plain = strings.TrimPrefix(chunks[0].plain, header)
			if want == nil {
				want = chunks
			} else if !slices.Equal(chunks, want) {
				t.Fatalf("pad %d: %q split differently from the first state", pad, header)
			}
		}
	}
}

// After a restart the bridge has forgotten what it showed, so it edits a
// known echo once; replaying the state it already shows changes nothing:
// the edit is the first message exactly as sent (#1440).
func TestARestartReplaysAnEchoUnchanged(t *testing.T) {
	d := &echoDaemon{state: "sent", surface: "app", warning: "uncertain", text: strings.Repeat("a paragraph of some thirty-odd runes\n\n", 220)}
	daemonSrv := d.serve(t)
	defer daemonSrv.Close()
	api := newFakeTelegramAPI(t, nil)
	event := map[string]any{"type": "conversation_item", "item_id": "inb-9", "peer": "repow-o", "from_role": "human", "surface": "app", "op": "added"}
	before, _ := newSurfaceBot(t, api.URL, daemonSrv.URL)
	before.setKeyboard(false)
	before.echo(context.Background(), event)
	first := api.allCalls()
	if len(first) < 2 {
		t.Fatalf("the echo was not split: %d messages", len(first))
	}
	after, _ := newSurfaceBot(t, api.URL, daemonSrv.URL)
	after.setKeyboard(false)
	after.echo(context.Background(), event)
	all := api.allCalls()
	if len(all) != len(first)+1 || all[len(first)].method != "editMessageText" || all[len(first)].payload["text"] != first[0].payload["text"] {
		t.Fatalf("replay = %+v, want the first message as sent", all[len(first):])
	}
}

// A long send's echo is split, and every part is recorded as the item's, so
// a swipe-reply to a later part continues the thread too (#1444).
func TestEveryPartOfAnEchoFindsTheSend(t *testing.T) {
	d := &echoDaemon{state: "sent", surface: "app", text: strings.Repeat("word ", 1700)}
	daemonSrv := d.serve(t)
	defer daemonSrv.Close()
	api := newFakeTelegramAPI(t, nil)
	bot, _ := newSurfaceBot(t, api.URL, daemonSrv.URL)
	bot.setKeyboard(false)
	bot.echo(context.Background(), map[string]any{"type": "conversation_item", "item_id": "inb-9", "peer": "repow-o", "from_role": "human", "surface": "app", "op": "added"})
	sent := api.allCalls()
	if len(sent) < 3 {
		t.Fatalf("the echo was not split: %d messages", len(sent))
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.rendered != "301" || len(d.refs) != len(sent)-1 || d.refs[0] != "302" || d.refs[len(d.refs)-1] != jsonInt(int64(300+len(sent))) {
		t.Fatalf("rendered %q refs %v for %d messages", d.rendered, d.refs, len(sent))
	}
}

// An echo whose record fails is tried once more at once, and if that fails
// too, recorded, every message of it, on the next event for the send, not
// posted again (#1440 review).
func TestAnUnrecordedEchoIsRecordedNotRepeated(t *testing.T) {
	once := &echoDaemon{state: "sent", surface: "app", text: strings.Repeat("word ", 1700), failOne: 1}
	onceSrv := once.serve(t)
	defer onceSrv.Close()
	onceAPI := newFakeTelegramAPI(t, nil)
	onceBot, _ := newSurfaceBot(t, onceAPI.URL, onceSrv.URL)
	onceBot.setKeyboard(false)
	onceBot.echo(context.Background(), map[string]any{"type": "conversation_item", "item_id": "inb-9", "peer": "repow-o", "from_role": "human", "surface": "app", "op": "added"})
	once.mu.Lock()
	if once.rendered != "301" || len(once.refs) != len(onceAPI.allCalls())-1 {
		t.Fatalf("one failed record was not retried: rendered %q refs %d", once.rendered, len(once.refs))
	}
	once.mu.Unlock()

	d := &echoDaemon{state: "sent", surface: "app", text: strings.Repeat("word ", 1700), failOne: 2}
	daemonSrv := d.serve(t)
	defer daemonSrv.Close()
	api := newFakeTelegramAPI(t, nil)
	bot, _ := newSurfaceBot(t, api.URL, daemonSrv.URL)
	bot.setKeyboard(false)
	event := map[string]any{"type": "conversation_item", "item_id": "inb-9", "peer": "repow-o", "from_role": "human", "surface": "app", "op": "added"}
	bot.echo(context.Background(), event)
	sent := len(api.allCalls())
	if d.rendered != "" || sent < 3 {
		t.Fatalf("setup: rendered %q after %d messages", d.rendered, sent)
	}
	event["op"] = "updated"
	bot.echo(context.Background(), event)
	if n := len(api.allCalls()); n != sent {
		t.Fatalf("the echo was posted again (%d calls, was %d)", n, sent)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.rendered != "301" || len(d.refs) != sent-1 {
		t.Fatalf("rendered %q refs %v for %d messages", d.rendered, d.refs, sent)
	}
}

// The reply keyboard owed after a start never goes on an echo's first
// message, whose state line is edited (Telegram refuses to edit a message
// sent with a reply keyboard); the next message carries it (#1440 review).
func TestAnEchoLeavesTheOwedKeyboardToTheNextMessage(t *testing.T) {
	d := &echoDaemon{state: "sent", surface: "app"}
	daemonSrv := d.serve(t)
	defer daemonSrv.Close()
	api := newFakeTelegramAPI(t, nil)
	bot, _ := newSurfaceBot(t, api.URL, daemonSrv.URL)
	bot.setKeyboard(true)
	bot.echo(context.Background(), map[string]any{"type": "conversation_item", "item_id": "inb-9", "peer": "repow-o", "from_role": "human", "surface": "app", "op": "added"})
	bot.handleInboxItem(context.Background(), inboxFrame("inb-1", "notify", "one", "", nil))
	sent := api.sent()
	if len(sent) != 2 {
		t.Fatalf("sent = %d", len(sent))
	}
	if _, has := sent[0].payload["reply_markup"]; has {
		t.Fatalf("the echo carried the keyboard: %v", sent[0].payload["reply_markup"])
	}
	if markup, _ := sent[1].payload["reply_markup"].(map[string]any); markup["keyboard"] == nil {
		t.Fatalf("the next message's markup = %v", sent[1].payload["reply_markup"])
	}
}
