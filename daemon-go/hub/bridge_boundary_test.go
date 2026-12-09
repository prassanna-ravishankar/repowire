package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/repowire/repowire/daemon-go/mobile"
	"github.com/repowire/repowire/daemon-go/service"
)

// The bridges at their API boundary (mail PR 6): the real Telegram and Slack
// bridges, run as the daemon runs them, against this daemon and a fake of
// the platform's API that records every call. Nothing talks to Telegram or
// Slack, and no token is real.

// apiCall is one recorded platform call: its method, payload, and for a
// posted message the id the fake gave it.
type apiCall struct {
	method  string
	payload map[string]any
	id      string
}

type fakeAPI struct {
	mu    sync.Mutex
	calls []apiCall
}

func (f *fakeAPI) record(c apiCall) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c)
}

// find returns the first call matching match, waiting up to 5s.
func (f *fakeAPI) find(t *testing.T, what string, match func(apiCall) bool) apiCall {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		for _, c := range f.calls {
			if match(c) {
				f.mu.Unlock()
				return c
			}
		}
		f.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var seen []string
	for _, c := range f.calls {
		raw, _ := json.Marshal(c.payload)
		seen = append(seen, c.method+" "+string(raw))
	}
	t.Fatalf("no %s; calls:\n%s", what, strings.Join(seen, "\n"))
	return apiCall{}
}

func (f *fakeAPI) count(match func(apiCall) bool) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if match(c) {
			n++
		}
	}
	return n
}

// fakeTelegram is the Bot API: getUpdates hands out queued updates, every
// sent message gets the next message id.
type fakeTelegram struct {
	fakeAPI
	*httptest.Server
	updates chan map[string]any
	nextID  int
}

func newFakeTelegram(t *testing.T) *fakeTelegram {
	f := &fakeTelegram{updates: make(chan map[string]any, 16), nextID: 500}
	updateID := 0
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		if method == "getUpdates" {
			select {
			case u := <-f.updates:
				f.mu.Lock()
				updateID++
				u["update_id"] = updateID
				f.mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": []any{u}})
			case <-time.After(50 * time.Millisecond):
				_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
			}
			return
		}
		f.mu.Lock()
		f.nextID++
		id := f.nextID
		f.mu.Unlock()
		f.record(apiCall{method: method, payload: payload, id: fmt.Sprint(id)})
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"message_id": id}})
	}))
	t.Cleanup(f.Close)
	return f
}

// runBridge runs a bridge until the test ends and waits for it to be on the
// mesh as name.
func runBridge(t *testing.T, s *inboxStack, name string, run func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if p, _ := s.h.reg.GetPeerByName(name, nil); p != nil && s.h.transport.IsConnected(p.PeerID) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s never connected", name)
}

func mailStack(t *testing.T) *inboxStack {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	return s
}

func reaction(emoji string, messageID float64) map[string]any {
	return map[string]any{"chat_id": "42", "message_id": messageID, "reaction": []any{map[string]any{"type": "emoji", "emoji": emoji}}}
}

func samePayload(a, b map[string]any) bool {
	ra, _ := json.Marshal(a)
	rb, _ := json.Marshal(b)
	return bytes.Equal(ra, rb)
}

// Telegram: the human's message gets 👍 when it is sent and 👀 once carol
// has read it; ✓ Done on a question closes it with an empty reply and takes
// the buttons off; a choice question shows its options, not Done.
func TestTelegramBridgeAtTheBotAPI(t *testing.T) {
	s := mailStack(t)
	carol := s.connect(t, map[string]any{"display_name": "carol", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/carol"}, nil)
	api := newFakeTelegram(t)
	bot := mobile.NewTelegram("TEST-TOKEN", "42", mobile.NewDaemonPeer(s.srv.URL, "", "telegram", "/telegram", "default")).WithAPIBase(api.URL)
	runBridge(t, s, "telegram", bot.Run)
	chat := map[string]any{"id": 42}

	// The receipt.
	api.updates <- map[string]any{"message": map[string]any{"message_id": 77, "text": "@carol-claude-code ship it", "chat": chat}}
	carol.waitFrame(func(f map[string]any) bool { return strings.Contains(fmt.Sprint(f["text"]), "ship it") })
	api.find(t, "👍 on 77", func(c apiCall) bool {
		return c.method == "setMessageReaction" && samePayload(c.payload, reaction("👍", 77))
	})
	api.find(t, "👀 on 77", func(c apiCall) bool {
		return c.method == "setMessageReaction" && samePayload(c.payload, reaction("👀", 77))
	})
	if n := api.count(func(c apiCall) bool {
		return c.method == "sendMessage" && strings.Contains(fmt.Sprint(c.payload["text"]), "read")
	}); n != 0 {
		t.Fatalf("a read receipt is a reaction, not a message (%d sent)", n)
	}

	// ✓ Done on a free-text question.
	asked := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(carol.id), "to_peer": "human", "text": "deploy now?"}))
	cid, _ := asked["correlation_id"].(string)
	var doneData string
	pushed := api.find(t, "the question with ✓ Done", func(c apiCall) bool {
		if c.method != "sendMessage" || !strings.Contains(fmt.Sprint(c.payload["text"]), "deploy now?") {
			return false
		}
		markup, _ := c.payload["reply_markup"].(map[string]any)
		rows, _ := markup["inline_keyboard"].([]any)
		if len(rows) != 1 {
			return false
		}
		button := rows[0].([]any)[0].(map[string]any)
		doneData, _ = button["callback_data"].(string)
		return button["text"] == "✓ Done"
	})
	if strings.Contains(fmt.Sprint(pushed.payload["text"]), "[ask #") {
		t.Fatalf("the question still carries its ask id: %v", pushed.payload["text"])
	}
	messageID := 0
	_, _ = fmt.Sscan(pushed.id, &messageID)
	api.updates <- map[string]any{"callback_query": map[string]any{"id": "cb-1", "data": doneData, "message": map[string]any{"message_id": messageID, "chat": chat}}}
	api.find(t, "the buttons taken off the question", func(c apiCall) bool {
		return c.method == "editMessageReplyMarkup" && samePayload(c.payload, map[string]any{
			"chat_id": "42", "message_id": float64(messageID), "reply_markup": map[string]any{"inline_keyboard": []any{}}})
	})
	api.find(t, "✓ Done said", func(c apiCall) bool { return c.method == "sendMessage" && c.payload["text"] == "✓ Done" })
	if ask, ok := s.asks.Get(cid); !ok || !ask.Closed {
		t.Fatalf("Done left the question open: %+v", ask)
	}
	item, _ := s.store.InboxItemBySurfaceRef(context.Background(), "telegram", pushed.id)
	if item == nil || item.CorrelationID != cid || item.ReplySurface != "telegram" || item.ReplyText != "" {
		t.Fatalf("Done is an empty reply from Telegram: %+v", item)
	}

	// A choice question keeps its options and has no Done.
	postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(carol.id), "to_peer": "human", "text": "which region?",
		"question": map[string]any{"kind": "choice", "options": []any{map[string]any{"id": "eu", "title": "EU"}, map[string]any{"id": "us", "title": "US"}}}}).Body.Close()
	choice := api.find(t, "the choice question", func(c apiCall) bool {
		return c.method == "sendMessage" && strings.Contains(fmt.Sprint(c.payload["text"]), "which region?")
	})
	raw, _ := json.Marshal(choice.payload["reply_markup"])
	if !strings.Contains(string(raw), `"text":"EU"`) || !strings.Contains(string(raw), `"text":"US"`) || strings.Contains(string(raw), "Done") {
		t.Fatalf("choice buttons = %s", raw)
	}
}

// fakeSlack is the Web API plus Socket Mode: apps.connections.open hands
// out this server's socket, envelopes go to the bridge through it.
type fakeSlack struct {
	fakeAPI
	*httptest.Server
	envelopes chan map[string]any
	// noReactions answers reactions.add with missing_scope.
	noReactions bool
	nextTS      int
}

func newFakeSlack(t *testing.T, noReactions bool) *fakeSlack {
	f := &fakeSlack{envelopes: make(chan map[string]any, 16), noReactions: noReactions, nextTS: 100}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/socket" {
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.CloseNow()
			go func() { // envelope acks
				for {
					var ack map[string]any
					if wsjson.Read(r.Context(), conn, &ack) != nil {
						return
					}
				}
			}()
			for {
				select {
				case e := <-f.envelopes:
					if wsjson.Write(r.Context(), conn, e) != nil {
						return
					}
				case <-r.Context().Done():
					return
				}
			}
		}
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		method := strings.TrimPrefix(r.URL.Path, "/api/")
		f.mu.Lock()
		f.nextTS++
		ts := fmt.Sprintf("1700000000.%06d", f.nextTS)
		f.mu.Unlock()
		f.record(apiCall{method: method, payload: payload, id: ts})
		switch {
		case method == "apps.connections.open":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": "ws" + strings.TrimPrefix(f.URL, "http") + "/socket"})
		case method == "reactions.add" && f.noReactions:
			_, _ = w.Write([]byte(`{"ok":false,"error":"missing_scope","needed":"reactions:write"}`))
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "channel": "C1", "ts": ts})
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func slackMessage(ts, text string) map[string]any {
	return map[string]any{"type": "events_api", "envelope_id": "env-" + ts, "payload": map[string]any{
		"event": map[string]any{"type": "message", "channel": "C1", "user": "U1", "text": text, "ts": ts}}}
}

// Slack: with reactions:write the human's message gets :+1: then :eyes: once
// carol has read it.
func TestSlackBridgeReadReceiptAtTheWebAPI(t *testing.T) {
	s := mailStack(t)
	carol := s.connect(t, map[string]any{"display_name": "carol", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/carol"}, nil)
	api := newFakeSlack(t, false)
	bot := mobile.NewSlack("xoxb-TEST", "xapp-TEST", "C1", mobile.NewDaemonPeer(s.srv.URL, "", "slack", "/slack", "default")).WithAPIBase(api.URL)
	runBridge(t, s, "slack", bot.Run)

	api.envelopes <- slackMessage("1700000001.000100", "@carol-claude-code ship it")
	carol.waitFrame(func(f map[string]any) bool { return strings.Contains(fmt.Sprint(f["text"]), "ship it") })
	for _, name := range []string{"+1", "eyes"} {
		want := map[string]any{"channel": "C1", "timestamp": "1700000001.000100", "name": name}
		api.find(t, ":"+name+": on the message", func(c apiCall) bool { return c.method == "reactions.add" && samePayload(c.payload, want) })
	}
	if n := api.count(func(c apiCall) bool { return c.method == "chat.postMessage" }); n != 0 {
		t.Fatalf("with reactions the bridge posts nothing for a send (%d posts)", n)
	}
}

// Slack without reactions:write: no receipt, one log line however many
// reads, and the bridge goes on (the send is confirmed in words).
func TestSlackBridgeWithoutTheReactionScope(t *testing.T) {
	var logs syncBuffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	s := mailStack(t)
	carol := s.connect(t, map[string]any{"display_name": "carol", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/carol"}, nil)
	api := newFakeSlack(t, true)
	bot := mobile.NewSlack("xoxb-TEST", "xapp-TEST", "C1", mobile.NewDaemonPeer(s.srv.URL, "", "slack", "/slack", "default")).WithAPIBase(api.URL)
	runBridge(t, s, "slack", bot.Run)

	for i, ts := range []string{"1700000001.000100", "1700000002.000100"} {
		text := fmt.Sprintf("note %d", i)
		api.envelopes <- slackMessage(ts, "@carol-claude-code "+text)
		carol.waitFrame(func(f map[string]any) bool { return strings.Contains(fmt.Sprint(f["text"]), text) })
		api.find(t, "the read receipt tried on "+ts, func(c apiCall) bool {
			return c.method == "reactions.add" && c.payload["timestamp"] == ts && c.payload["name"] == "eyes"
		})
		api.find(t, "the send confirmed in words", func(c apiCall) bool {
			return c.method == "chat.postMessage" && c.payload["thread_ts"] == ts && strings.Contains(fmt.Sprint(c.payload["text"]), "Sent to")
		})
	}
	if n := strings.Count(logs.String(), "no read receipts"); n != 1 {
		t.Fatalf("missing scope logged %d times, want once:\n%s", n, logs.String())
	}
	if n := api.count(func(c apiCall) bool {
		return c.method == "chat.postMessage" && strings.Contains(fmt.Sprint(c.payload["text"]), "read")
	}); n != 0 {
		t.Fatalf("a refused receipt became a message (%d)", n)
	}
}

// syncBuffer is a log destination safe for the bridge's goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// #737, at the Bot API against this daemon: plain text typed right under an
// open question does not answer it. It goes to the orchestrator, the bot
// says so and how to answer, and the question stays open until a
// swipe-Reply on it answers it.
func TestTelegramPlainTextUnderAQuestionIsANewMessage(t *testing.T) {
	s := mailStack(t)
	carol := s.connect(t, map[string]any{"display_name": "carol", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/carol"}, nil)
	orch := s.connect(t, map[string]any{"display_name": "orch", "circle": "1", "backend": "claude-code", "role": "orchestrator", "path": "/work/orch"}, nil)
	api := newFakeTelegram(t)
	bot := mobile.NewTelegram("TEST-TOKEN", "42", mobile.NewDaemonPeer(s.srv.URL, "", "telegram", "/telegram", "default")).WithAPIBase(api.URL)
	runBridge(t, s, "telegram", bot.Run)
	chat := map[string]any{"id": 42}

	asked := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(carol.id), "to_peer": "human", "text": "deploy now?"}))
	cid, _ := asked["correlation_id"].(string)
	pushed := api.find(t, "the question", func(c apiCall) bool {
		return c.method == "sendMessage" && strings.Contains(fmt.Sprint(c.payload["text"]), "deploy now?")
	})
	question := 0
	_, _ = fmt.Sscan(pushed.id, &question)

	api.updates <- map[string]any{"message": map[string]any{"message_id": question + 1, "text": "what's the weather", "chat": chat}}
	orch.waitFrame(func(f map[string]any) bool { return strings.Contains(fmt.Sprint(f["text"]), "what's the weather") })
	note := api.find(t, "the not-an-answer note", func(c apiCall) bool {
		return c.method == "sendMessage" && strings.HasPrefix(fmt.Sprint(c.payload["text"]), "Sent to the orchestrator")
	})
	if want := "Sent to the orchestrator as a new message. To answer #" + cid + ", swipe-Reply on it."; note.payload["text"] != want {
		t.Fatalf("note = %q, want %q", note.payload["text"], want)
	}
	if ask, ok := s.asks.Get(cid); !ok || ask.Closed {
		t.Fatalf("plain text closed the question: %+v", ask)
	}

	api.updates <- map[string]any{"message": map[string]any{"message_id": question + 10, "text": "yes, deploy", "chat": chat,
		"reply_to_message": map[string]any{"message_id": question}}}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if ask, ok := s.asks.Get(cid); !ok || ask.Closed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if ask, ok := s.asks.Get(cid); ok && !ask.Closed {
		t.Fatalf("a swipe-Reply on the question did not answer it: %+v", ask)
	}
	carol.waitFrame(func(f map[string]any) bool { return strings.Contains(fmt.Sprint(f["text"]), "yes, deploy") })
}
