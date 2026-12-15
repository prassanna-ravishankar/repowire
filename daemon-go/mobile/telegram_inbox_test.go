package mobile

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeTelegramAPI records every Bot API call and answers from script, called
// with the 1-based call number. The default answer is a sent message.
type fakeTelegramAPI struct {
	mu      sync.Mutex
	calls   []telegramCall
	script  func(n int, call telegramCall) string
	nextMsg int64
	*httptest.Server
}

type telegramCall struct {
	method  string
	payload map[string]any
}

func newFakeTelegramAPI(t *testing.T, script func(int, telegramCall) string) *fakeTelegramAPI {
	t.Helper()
	api := &fakeTelegramAPI{script: script, nextMsg: 300}
	api.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		call := telegramCall{method: r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:], payload: payload}
		api.mu.Lock()
		api.calls = append(api.calls, call)
		n := len(api.calls)
		api.nextMsg++
		msg := api.nextMsg
		api.mu.Unlock()
		if api.script != nil {
			if body := api.script(n, call); body != "" {
				_, _ = w.Write([]byte(body))
				return
			}
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":` + jsonInt(msg) + `}}`))
	}))
	t.Cleanup(api.Close)
	return api
}

func jsonInt(n int64) string { b, _ := json.Marshal(n); return string(b) }

func (a *fakeTelegramAPI) sent() []telegramCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []telegramCall
	for _, c := range a.calls {
		if c.method == "sendMessage" {
			out = append(out, c)
		}
	}
	return out
}

// newSurfaceBot is a Telegram bridge whose receipts are captured instead of
// written to a daemon socket.
func newSurfaceBot(t *testing.T, apiURL, daemonURL string) (*Telegram, *[]map[string]any) {
	t.Helper()
	bot := NewTelegram("SECRET-TOKEN-123", "42", NewDaemonPeer(daemonURL, "", "telegram", "/telegram", "default"))
	bot.apiBase = apiURL
	bot.retryDelay = time.Millisecond
	var mu sync.Mutex
	receipts := &[]map[string]any{}
	bot.writeFrame = func(_ context.Context, frame any) error {
		mu.Lock()
		*receipts = append(*receipts, frame.(map[string]any))
		mu.Unlock()
		return nil
	}
	return bot, receipts
}

func inboxFrame(id, kind, text, replyRef string, extra map[string]any) map[string]any {
	item := map[string]any{"id": id, "kind": kind, "from": "orchestrator", "text": text}
	for k, v := range extra {
		item[k] = v
	}
	return map[string]any{"type": "inbox_item", "delivery_id": id, "item": item, "reply_to_ref": replyRef}
}

func TestTelegramSurfaceThreadsAskAndReceiptsMessageID(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	bot, receipts := newSurfaceBot(t, api.URL, "http://127.0.0.1:1")
	question := map[string]any{"kind": "choice", "options": []any{map[string]any{"id": "yes", "title": "Yes"}, map[string]any{"id": "no", "title": "No"}}}
	bot.handleInboxItem(context.Background(), inboxFrame("inb-1", "ask", "merge #12?", "77", map[string]any{"question": question, "correlation_id": "ask-1"}))

	sent := api.sent()
	if len(sent) != 1 {
		t.Fatalf("sendMessage calls = %+v", sent)
	}
	payload := sent[0].payload
	if !strings.HasPrefix(payload["text"].(string), "❓ @orchestrator\nmerge #12?") {
		t.Fatalf("text = %q", payload["text"])
	}
	if reply, _ := payload["reply_parameters"].(map[string]any); reply["message_id"] != float64(77) || reply["allow_sending_without_reply"] != true {
		t.Fatalf("reply_parameters = %+v", payload["reply_parameters"])
	}
	markup, _ := json.Marshal(payload["reply_markup"])
	if !strings.Contains(string(markup), `"ix:o:inb-1:0"`) || !strings.Contains(string(markup), `"ix:o:inb-1:1"`) {
		t.Fatalf("markup = %s", markup)
	}
	if len(*receipts) != 1 || (*receipts)[0]["status"] != "pushed" || (*receipts)[0]["surface_ref"] != "301" || (*receipts)[0]["delivery_id"] != "inb-1" {
		t.Fatalf("receipts = %+v", *receipts)
	}
}

func TestTelegramSurfaceSplitsLongItemsAndReceiptsEveryChunk(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	bot, receipts := newSurfaceBot(t, api.URL, "http://127.0.0.1:1")
	bot.handleInboxItem(context.Background(), inboxFrame("inb-2", "notify", strings.Repeat("x", 9000), "", nil))
	sent := api.sent()
	if len(sent) != 3 {
		t.Fatalf("chunks = %d", len(sent))
	}
	for i, call := range sent {
		if n := len([]rune(call.payload["text"].(string))); n > 4096 {
			t.Fatalf("chunk %d has %d runes", i, n)
		}
		if markup, _ := call.payload["reply_markup"].(map[string]any); markup["inline_keyboard"] != nil {
			t.Fatalf("a plain notify carries no buttons, chunk %d has %v", i, markup)
		}
	}
	receipt := (*receipts)[0]
	if receipt["surface_ref"] != "301" {
		t.Fatalf("anchor must name the first chunk: %+v", receipt)
	}
	if refs, _ := receipt["surface_refs"].([]string); strings.Join(refs, ",") != "301,302,303" {
		t.Fatalf("every chunk must be receipted: %+v", receipt)
	}
}

func TestTelegramSurfacePartialRenderReceiptsSentChunks(t *testing.T) {
	api := newFakeTelegramAPI(t, func(n int, _ telegramCall) string {
		if n == 2 {
			return `{"ok":false,"error_code":400,"description":"Bad Request: message is too long"}`
		}
		return ""
	})
	bot, receipts := newSurfaceBot(t, api.URL, "http://127.0.0.1:1")
	bot.handleInboxItem(context.Background(), inboxFrame("inb-5", "notify", strings.Repeat("y", 9000), "", nil))
	receipt := (*receipts)[0]
	if receipt["status"] != "failed" || receipt["surface_ref"] != "301" {
		t.Fatalf("partial render must fail and keep the sent chunk: %+v", receipt)
	}
	if refs, _ := receipt["surface_refs"].([]string); strings.Join(refs, ",") != "301" {
		t.Fatalf("surface_refs = %+v", receipt["surface_refs"])
	}
}

func TestTelegramSurfaceRetriesRateLimitAndClassifiesRejection(t *testing.T) {
	limited := newFakeTelegramAPI(t, func(n int, _ telegramCall) string {
		if n < 3 {
			return `{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":0}}`
		}
		return ""
	})
	bot, receipts := newSurfaceBot(t, limited.URL, "http://127.0.0.1:1")
	bot.handleInboxItem(context.Background(), inboxFrame("inb-3", "notify", "hi", "", nil))
	if len(limited.sent()) != 3 || (*receipts)[0]["status"] != "pushed" {
		t.Fatalf("rate limit not retried: calls=%d receipts=%+v", len(limited.sent()), *receipts)
	}

	rejected := newFakeTelegramAPI(t, func(int, telegramCall) string {
		return `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`
	})
	bot, receipts = newSurfaceBot(t, rejected.URL, "http://127.0.0.1:1")
	bot.handleInboxItem(context.Background(), inboxFrame("inb-4", "notify", "hi", "", nil))
	if len(rejected.sent()) != 1 {
		t.Fatalf("a rejection must not be retried: %d calls", len(rejected.sent()))
	}
	if r := (*receipts)[0]; r["status"] != "failed" || r["error_class"] != "rejected" {
		t.Fatalf("receipt = %+v", r)
	}
}

func TestTelegramNetworkErrorsNeverCarryTheToken(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	dead.Close()
	bot, receipts := newSurfaceBot(t, dead.URL, "http://127.0.0.1:1")
	err := bot.call(context.Background(), "sendMessage", map[string]any{}, nil)
	if err == nil || strings.Contains(err.Error(), "SECRET-TOKEN-123") || errorClass(err) != "network" {
		t.Fatalf("err = %v (class %s)", err, errorClass(err))
	}
	bot.handleInboxItem(context.Background(), inboxFrame("inb-5", "notify", "hi", "", nil))
	raw, _ := json.Marshal(*receipts)
	if (*receipts)[0]["error_class"] != "network" || strings.Contains(string(raw), "SECRET") {
		t.Fatalf("receipt = %s", raw)
	}
}

func TestTelegramFullQueueReportsOverloadedInsteadOfBlocking(t *testing.T) {
	bot, receipts := newSurfaceBot(t, "http://127.0.0.1:1", "http://127.0.0.1:1")
	bot.inbox = make(chan map[string]any) // no worker, no buffer
	if err := bot.onDaemon(context.Background(), inboxFrame("inb-6", "notify", "hi", "", nil)); err != nil {
		t.Fatal(err)
	}
	if r := (*receipts)[0]; r["status"] != "failed" || r["error_class"] != "overloaded" {
		t.Fatalf("receipt = %+v", r)
	}
}

// fakeInboxDaemon answers /inbox/reply with status for reply-to lookups,
// GET /inbox with unread (no items when empty), and records every request.
func fakeInboxDaemon(t *testing.T, replyStatus int, unread ...string) (*httptest.Server, <-chan capturedRequest) {
	t.Helper()
	requests := make(chan capturedRequest, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		requests <- capturedRequest{method: r.Method, path: r.URL.RequestURI(), payload: payload}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/inbox":
			if len(unread) == 0 {
				_, _ = w.Write([]byte(`{"items":[]}`))
				return
			}
			_, _ = w.Write([]byte(unread[0]))
		case r.URL.Path == "/inbox/reply":
			w.WriteHeader(replyStatus)
			_, _ = w.Write([]byte(`{"ok":true,"action":"acked"}`))
		case strings.HasPrefix(r.URL.Path, "/inbox/"):
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.URL.Path == "/ask":
			_, _ = w.Write([]byte(`{"correlation_id":"ask-9"}`))
		default:
			_, _ = w.Write([]byte(`{"peers":[]}`))
		}
	}))
	t.Cleanup(server.Close)
	return server, requests
}

// nextAction skips the read sweep that precedes every inbound update.
func nextAction(requests <-chan capturedRequest) capturedRequest {
	for {
		if req := <-requests; req.method != http.MethodGet {
			return req
		}
	}
}

func replyUpdate(replyTo int64) map[string]any {
	return map[string]any{"update_id": float64(1), "message": map[string]any{
		"message_id": float64(500), "text": "yes, merge", "chat": map[string]any{"id": float64(42)},
		"reply_to_message": map[string]any{"message_id": float64(replyTo)},
	}}
}

func TestTelegramReplyToAnInboxMessageRepliesThroughTheInbox(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	daemon, requests := fakeInboxDaemon(t, http.StatusOK)
	bot, _ := newSurfaceBot(t, api.URL, daemon.URL)
	if err := bot.onUpdate(context.Background(), replyUpdate(301)); err != nil {
		t.Fatal(err)
	}
	req := nextAction(requests)
	if req.path != "/inbox/reply" || req.payload["surface_ref"] != "301" || req.payload["ref"] != "500" || req.payload["message_ref"] != "500" || req.payload["text"] != "yes, merge" {
		t.Fatalf("reply request = %+v", req)
	}
	for len(requests) > 0 {
		if extra := <-requests; extra.path == "/ask" {
			t.Fatalf("a handled reply must not also send an ask: %+v", extra)
		}
	}
}

func TestTelegramReplyToAnythingElseIsANewMessage(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	daemon, requests := fakeInboxDaemon(t, http.StatusNotFound)
	bot, _ := newSurfaceBot(t, api.URL, daemon.URL)
	if err := bot.onUpdate(context.Background(), replyUpdate(9)); err != nil {
		t.Fatal(err)
	}
	if req := nextAction(requests); req.path != "/inbox/reply" {
		t.Fatalf("first request = %+v", req)
	}
	// Nothing to reply to: a new message through the front door, to the
	// orchestrator, carrying its own Telegram id so an answer threads under it.
	send := <-requests
	if send.path != "/conversation" || send.payload["to"] != nil || send.payload["surface"] != "telegram" || send.payload["ref"] != "500" || send.payload["idempotency_key"] != "telegram:500" {
		t.Fatalf("fallback send = %+v", send)
	}
}

func TestTelegramInboxButtonsReplyAndMarkRead(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	daemon, requests := fakeInboxDaemon(t, http.StatusOK)
	bot, _ := newSurfaceBot(t, api.URL, daemon.URL)
	bot.rememberOptions("inb-7", []string{"yes", "no"})

	for data, want := range map[string]capturedRequest{
		"ix:a:inb-7":   {path: "/inbox/inb-7/reply", payload: map[string]any{"surface": "telegram", "text": ""}},
		"ix:o:inb-7:1": {path: "/inbox/inb-7/reply", payload: map[string]any{"surface": "telegram", "option_id": "no"}},
		"ix:s:inb-7":   {path: "/inbox/inb-7/read", payload: map[string]any{"surface": "telegram"}},
	} {
		if err := bot.onCallback(context.Background(), data, 0); err != nil {
			t.Fatal(err)
		}
		got := <-requests
		gotJSON, _ := json.Marshal(got.payload)
		wantJSON, _ := json.Marshal(want.payload)
		if got.path != want.path || string(gotJSON) != string(wantJSON) {
			t.Fatalf("%s -> %s %s, want %s %s", data, got.path, gotJSON, want.path, wantJSON)
		}
	}
}

// A choice question shows its options, and any other question one Done,
// which closes it without words (mail PR 6, as on the web).
func TestTelegramRendersChoicesAndDone(t *testing.T) {
	bot, _ := newSurfaceBot(t, "http://127.0.0.1:1", "http://127.0.0.1:1")
	choice := map[string]any{"kind": "choice", "options": []any{map[string]any{"id": "yes", "title": "Yes"}}}
	permission := map[string]any{"kind": "choice", "scope": "tool_permission", "options": []any{map[string]any{"id": "allow", "title": "Allow"}}}
	for name, tc := range map[string]struct {
		item map[string]any
		want []string // callback data of every button, in order
	}{
		"notify":          {map[string]any{"kind": "notify"}, nil},
		"answer":          {map[string]any{"kind": "answer"}, nil},
		"broadcast":       {map[string]any{"kind": "broadcast"}, nil},
		"free-text ask":   {map[string]any{"kind": "ask", "correlation_id": "c1"}, []string{"ix:a:inb-1"}},
		"choice ask":      {map[string]any{"kind": "ask", "question": choice}, []string{"ix:o:inb-1:0"}},
		"permission ask":  {map[string]any{"kind": "ask", "correlation_id": "c2", "question": permission}, []string{"ix:o:inb-1:0", "deny:c2"}},
		"optionless ask":  {map[string]any{"kind": "ask", "question": map[string]any{"kind": "choice"}}, nil},
		"structured text": {map[string]any{"kind": "ask", "question": map[string]any{"kind": "text"}}, []string{"ix:a:inb-1"}},
		"acknowledge ask": {map[string]any{"kind": "ask", "question": map[string]any{"kind": "acknowledge"}}, []string{"ix:a:inb-1"}},
	} {
		markup := bot.inboxMarkup("inb-1", tc.item)
		var got []string
		if markup != nil {
			for _, row := range markup.(map[string]any)["inline_keyboard"].([]any) {
				got = append(got, row.([]any)[0].(map[string]string)["callback_data"])
			}
		}
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s: buttons %v, want %v", name, got, tc.want)
		}
	}
}

func TestTelegramPlainNotifyIsSentWithoutKeyboard(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	bot, receipts := newSurfaceBot(t, api.URL, "http://127.0.0.1:1")
	bot.handleInboxItem(context.Background(), inboxFrame("inb-8", "notify", "deployed", "", nil))
	sent := api.sent()
	if len(sent) != 1 || sent[0].payload["text"] != "@orchestrator\ndeployed" {
		t.Fatalf("sent = %+v", sent)
	}
	if markup, _ := sent[0].payload["reply_markup"].(map[string]any); markup["inline_keyboard"] != nil {
		t.Fatalf("a plain notify carries no buttons: %v", markup)
	}
	if (*receipts)[0]["status"] != "pushed" {
		t.Fatalf("receipt = %+v", *receipts)
	}
}

func TestTelegramInboundMessageMarksPushedItemsRead(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	unread := `{"items":[
		{"id":"inb-a","pushes":[{"surface":"telegram","status":"pushed","surface_ref":"300"}]},
		{"id":"inb-b","pushes":[{"surface":"dashboard","status":"pushed"}]},
		{"id":"inb-c","pushes":[{"surface":"telegram","status":"failed","surface_ref":"301"}]},
		{"id":"inb-d","pushes":[{"surface":"dashboard","status":"pushed"},{"surface":"telegram","status":"pushed","surface_ref":"302"}]},
		{"id":"inb-e","pushes":[{"surface":"telegram","status":"pushed","surface_ref":"900"}]}]}`
	daemon, requests := fakeInboxDaemon(t, http.StatusOK, unread)
	bot, _ := newSurfaceBot(t, api.URL, daemon.URL)
	update := map[string]any{"update_id": float64(2), "message": map[string]any{
		"message_id": float64(501), "text": "on it", "chat": map[string]any{"id": float64(42)},
	}}
	if err := bot.onUpdate(context.Background(), update); err != nil {
		t.Fatal(err)
	}
	var reads []string
	first := <-requests
	if first.method != http.MethodGet || first.path != "/inbox?unread=1&surface=telegram&through_ref=501&limit=100" {
		t.Fatalf("the sweep must come first, bounded by the message's own id: %+v", first)
	}
	for len(requests) > 0 {
		req := <-requests
		if strings.HasSuffix(req.path, "/read") {
			if req.payload["surface"] != "telegram" {
				t.Fatalf("read surface = %+v", req)
			}
			reads = append(reads, req.path)
		}
	}
	if strings.Join(reads, ",") != "/inbox/inb-a/read,/inbox/inb-d/read" {
		t.Fatalf("reads = %v: only items Telegram showed before the message are marked read", reads)
	}

	// A message from another chat is not the human and marks nothing.
	update["message"].(map[string]any)["chat"] = map[string]any{"id": float64(7)}
	if err := bot.onUpdate(context.Background(), update); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 0 {
		t.Fatalf("a foreign chat touched the inbox: %+v", <-requests)
	}
}

// TestTelegramChoiceTapDoesNotReadALaterPush (review of #478): answering a
// choice can wake an agent whose next push lands before the bridge finishes.
// The sweep runs before the answer, bounded by what the bridge had pushed
// when the tap arrived (300), so that push (400) stays unread.
func TestTelegramChoiceTapDoesNotReadALaterPush(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	var mu sync.Mutex
	answered, readLate := false, false
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/inbox/inb-choice/reply":
			answered = true
			_, _ = w.Write([]byte(`{"action":"answered"}`))
		case "/inbox":
			// The later push is offered even before the answer, as a daemon
			// that ignored through_ref would: its ref is past the tap.
			_, _ = w.Write([]byte(`{"items":[{"id":"inb-later","pushes":[{"surface":"telegram","status":"pushed","surface_ref":"400"}]}]}`))
		case "/inbox/inb-later/read":
			readLate = true
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(daemon.Close)
	bot, _ := newSurfaceBot(t, api.URL, daemon.URL)
	bot.rememberOptions("inb-choice", []string{"yes"})
	bot.noteShown(300)
	tap := map[string]any{"callback_query": map[string]any{"id": "tap", "data": "ix:o:inb-choice:0",
		"message": map[string]any{"message_id": float64(250), "chat": map[string]any{"id": float64(42)}}}}
	if err := bot.onUpdate(context.Background(), tap); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !answered || readLate {
		t.Fatalf("answered=%v readLate=%v: a push after the tapped message must stay unread", answered, readLate)
	}
}

// TestTelegramSweepReachesOlderShownItems (review of #478): newer unread
// items Telegram never showed must not hide an older one it did.
func TestTelegramSweepReachesOlderShownItems(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	var mu sync.Mutex
	var reads []string
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/inbox" {
			q := r.URL.Query()
			if q.Get("surface") != "telegram" || q.Get("through_ref") != "999" {
				t.Errorf("the sweep must filter by surface and horizon on the daemon: %s", r.URL.RawQuery)
			}
			items := []map[string]any{}
			for n := 0; n < 200; n++ {
				items = append(items, map[string]any{"id": fmt.Sprintf("dash-%d", n), "pushes": []any{map[string]any{"surface": "dashboard", "status": "pushed"}}})
			}
			items = append(items, map[string]any{"id": "old", "pushes": []any{map[string]any{"surface": "telegram", "status": "pushed", "surface_ref": "10"}}})
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/read") {
			mu.Lock()
			reads = append(reads, r.URL.Path)
			mu.Unlock()
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(daemon.Close)
	bot, _ := newSurfaceBot(t, api.URL, daemon.URL)
	bot.markShownRead(context.Background(), 999)
	if strings.Join(reads, ",") != "/inbox/old/read" {
		t.Fatalf("reads = %v", reads)
	}
}

// tapUpdate is a tap on a button of message id in the human's chat.
func tapUpdate(id int64, data string) map[string]any {
	return map[string]any{"callback_query": map[string]any{"id": "tap", "data": data,
		"message": map[string]any{"message_id": float64(id), "chat": map[string]any{"id": float64(42)}}}}
}

// TestTelegramTapReadsEverythingAlreadyInTheChat (re-review of #478): a tap
// on an older message's button means everything already in the chat was
// seen. Choice 100 then notify 101 are pushed; tapping 100 reads 101 too.
func TestTelegramTapReadsEverythingAlreadyInTheChat(t *testing.T) {
	api := newFakeTelegramAPI(t, func(n int, _ telegramCall) string {
		return fmt.Sprintf(`{"ok":true,"result":{"message_id":%d}}`, 99+n)
	})
	daemon, requests := fakeInboxDaemon(t, http.StatusOK)
	bot, _ := newSurfaceBot(t, api.URL, daemon.URL)
	choice := map[string]any{"kind": "choice", "options": []any{map[string]any{"id": "yes", "title": "Yes"}}}
	bot.handleInboxItem(context.Background(), inboxFrame("inb-choice", "ask", "ship?", "", map[string]any{"question": choice}))
	bot.handleInboxItem(context.Background(), inboxFrame("inb-notify", "notify", "fyi", "", nil))

	if err := bot.onUpdate(context.Background(), tapUpdate(100, "ix:o:inb-choice:0")); err != nil {
		t.Fatal(err)
	}
	if sweep := <-requests; sweep.path != "/inbox?unread=1&surface=telegram&through_ref=101&limit=100" {
		t.Fatalf("a tap must read through the newest pushed message (101): %+v", sweep)
	}
}

// TestTelegramTapAfterRestartLearnsTheHorizon: a bridge that has pushed
// nothing since it started learns the newest receipted message from the
// daemon, once.
func TestTelegramTapAfterRestartLearnsTheHorizon(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	var mu sync.Mutex
	var seeds int
	var readShown bool
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		q := r.URL.Query()
		switch {
		case r.URL.Path == "/inbox" && q.Get("unread") == "":
			seeds++
			_, _ = w.Write([]byte(`{"items":[{"id":"inb-already-shown","pushes":[{"surface":"telegram","status":"pushed","surface_ref":"101"}]}]}`))
		case r.URL.Path == "/inbox" && q.Get("through_ref") == "101":
			_, _ = w.Write([]byte(`{"items":[{"id":"inb-already-shown","pushes":[{"surface":"telegram","status":"pushed","surface_ref":"101"}]}]}`))
		case r.URL.Path == "/inbox":
			_, _ = w.Write([]byte(`{"items":[]}`))
		case r.URL.Path == "/inbox/inb-already-shown/read":
			readShown = true
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{"action":"answered"}`))
		}
	}))
	t.Cleanup(daemon.Close)
	bot, _ := newSurfaceBot(t, api.URL, daemon.URL)
	bot.rememberOptions("inb-choice", []string{"yes"})
	for range 2 {
		if err := bot.onUpdate(context.Background(), tapUpdate(100, "ix:o:inb-choice:0")); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !readShown || seeds != 1 {
		t.Fatalf("readShown=%v seeds=%d: the tap must read 101, learning the horizon once", readShown, seeds)
	}
}

func plainUpdate(messageID int64, text string) map[string]any {
	return map[string]any{"update_id": float64(1), "message": map[string]any{
		"message_id": float64(messageID), "text": text, "chat": map[string]any{"id": float64(42)},
	}}
}

// aboveDaemon is a daemon whose inbox has item rendered as Telegram message
// 500 when item is not nil; it records every request.
func aboveDaemon(t *testing.T, item string) (*httptest.Server, <-chan capturedRequest) {
	t.Helper()
	requests := make(chan capturedRequest, 20)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		requests <- capturedRequest{method: r.Method, path: r.URL.RequestURI(), payload: payload}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/inbox" && r.URL.Query().Get("through_ref") == "500" && item != "":
			_, _ = w.Write([]byte(`{"items":[` + item + `]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/inbox":
			_, _ = w.Write([]byte(`{"items":[]}`))
		case r.URL.Path == "/conversation":
			_, _ = w.Write([]byte(`{"id":"inb-sent"}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	t.Cleanup(server.Close)
	return server, requests
}

const openAskAt500 = `{"id":"inb-q","kind":"ask","correlation_id":"ask-7","text":"merge it?","replied":false,"answerable":true,"pushes":[{"surface":"telegram","status":"pushed","surface_ref":"500"}]}`

// drain returns every request the daemon saw.
func drain(requests <-chan capturedRequest) []capturedRequest {
	var out []capturedRequest
	for len(requests) > 0 {
		out = append(out, <-requests)
	}
	return out
}

// #737: plain text right under an open ask does not answer it, as on iOS.
// It goes to the orchestrator as a new message, and the bot says so and how
// to answer.
func TestTelegramPlainTextUnderAnAskIsANewMessageAndSaysSo(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	daemon, requests := aboveDaemon(t, openAskAt500)
	bot, _ := newSurfaceBot(t, api.URL, daemon.URL)
	if err := bot.onUpdate(context.Background(), plainUpdate(501, "go")); err != nil {
		t.Fatal(err)
	}
	var sends int
	for _, req := range drain(requests) {
		if req.path == "/inbox/reply" || req.payload["answer_only"] != nil {
			t.Fatalf("plain text tried to answer: %+v", req)
		}
		if req.path == "/conversation" {
			sends++
			if req.payload["text"] != "go" || req.payload["to"] != nil {
				t.Fatalf("send = %+v", req.payload)
			}
		}
	}
	if sends != 1 {
		t.Fatalf("sends = %d, want 1", sends)
	}
	sent := api.sent()
	if len(sent) != 1 {
		t.Fatalf("bot messages = %+v", sent)
	}
	reply, _ := sent[0].payload["reply_parameters"].(map[string]any)
	if text, _ := sent[0].payload["text"].(string); text != "Sent to the orchestrator as a new message. To answer #ask-7, swipe-Reply on it." || reply["message_id"] != float64(501) {
		t.Fatalf("note = %+v", sent[0].payload)
	}
}

// A choice question is answered by its options, so the note says that.
func TestTelegramPlainTextUnderAChoiceNamesItsOptions(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	choice := strings.Replace(openAskAt500, `"replied":false,`, `"replied":false,"question":{"kind":"choice"},`, 1)
	daemon, _ := aboveDaemon(t, choice)
	bot, _ := newSurfaceBot(t, api.URL, daemon.URL)
	if err := bot.onUpdate(context.Background(), plainUpdate(501, "go")); err != nil {
		t.Fatal(err)
	}
	if sent := api.sent(); len(sent) != 1 || !strings.HasSuffix(sent[0].payload["text"].(string), "To answer #ask-7, tap one of its options.") {
		t.Fatalf("note = %+v", sent)
	}
}

// Anything else right above (nothing the inbox rendered, an answered ask, a
// note, an item whose own message is further up) leaves the send quiet: the
// 👍 only.
func TestTelegramPlainTextWithNoOpenAskAboveStaysQuiet(t *testing.T) {
	for name, item := range map[string]string{
		"nothing":   "",
		"answered":  strings.Replace(openAskAt500, `"replied":false,"answerable":true`, `"replied":true,"answerable":false`, 1),
		"withdrawn": strings.Replace(openAskAt500, `"answerable":true`, `"answerable":false,"resolution":"withdrawn"`, 1),
		"note":      strings.Replace(openAskAt500, `"kind":"ask"`, `"kind":"notify"`, 1),
		"older":     strings.Replace(openAskAt500, `"surface_ref":"500"`, `"surface_ref":"498"`, 1),
	} {
		api := newFakeTelegramAPI(t, nil)
		daemon, requests := aboveDaemon(t, item)
		bot, _ := newSurfaceBot(t, api.URL, daemon.URL)
		if err := bot.onUpdate(context.Background(), plainUpdate(501, "new topic")); err != nil {
			t.Fatal(err)
		}
		var sends int
		for _, req := range drain(requests) {
			if req.path == "/conversation" {
				sends++
			}
		}
		if sends != 1 || len(api.sent()) != 0 {
			t.Fatalf("%s: sends=%d bot messages=%+v", name, sends, api.sent())
		}
	}
}

// A send the daemon refused gets its failure, never the not-an-answer note.
func TestTelegramRefusedPlainSendGetsNoNote(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Query().Get("through_ref") == "500":
			_, _ = w.Write([]byte(`{"items":[` + openAskAt500 + `]}`))
		case r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"items":[]}`))
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"no_orchestrator"}`))
		}
	}))
	t.Cleanup(daemon.Close)
	bot, _ := newSurfaceBot(t, api.URL, daemon.URL)
	if err := bot.onUpdate(context.Background(), plainUpdate(501, "go")); err != nil {
		t.Fatal(err)
	}
	if sent := api.sent(); len(sent) != 1 || !strings.Contains(sent[0].payload["text"].(string), "No orchestrator") {
		t.Fatalf("bot messages = %+v", sent)
	}
}

// A swipe-Reply on the ask's own message still answers it.
func TestTelegramSwipeReplyStillAnswersTheAsk(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	daemon, requests := fakeInboxDaemon(t, http.StatusOK)
	bot, _ := newSurfaceBot(t, api.URL, daemon.URL)
	if err := bot.onUpdate(context.Background(), replyUpdate(499)); err != nil {
		t.Fatal(err)
	}
	req := nextAction(requests)
	if req.path != "/inbox/reply" || req.payload["surface_ref"] != "499" || req.payload["answer_only"] != nil {
		t.Fatalf("reply = %+v", req)
	}
}

// An item its sender closed (#732): the bridge clears the buttons on every
// message that rendered it and threads one note under the first.
func TestTelegramMarksAWithdrawnItem(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	bot, _ := newSurfaceBot(t, api.URL, "http://127.0.0.1:1")
	frame := map[string]any{"type": "inbox_resolved", "item_id": "inb-1", "resolution": "withdrawn", "by": "@alpha", "reason": "found it", "refs": []any{"501", "502"}}
	if err := bot.onInboxResolved(context.Background(), frame); err != nil {
		t.Fatal(err)
	}
	api.mu.Lock()
	calls := append([]telegramCall(nil), api.calls...)
	api.mu.Unlock()
	if len(calls) != 3 {
		t.Fatalf("calls = %+v", calls)
	}
	for i, ref := range []float64{501, 502} {
		if c := calls[i]; c.method != "editMessageReplyMarkup" || c.payload["message_id"] != ref {
			t.Fatalf("call %d = %+v", i, c)
		}
	}
	note := calls[2]
	reply, _ := note.payload["reply_parameters"].(map[string]any)
	if note.method != "sendMessage" || reply["message_id"] != float64(501) || !strings.Contains(note.payload["text"].(string), "Withdrawn by @alpha: found it") {
		t.Fatalf("note = %+v", note)
	}
}

// A daemon close names no one: "Expired: why", no "by".
func TestTelegramMarksAnExpiredItemWithoutABy(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	bot, _ := newSurfaceBot(t, api.URL, "http://127.0.0.1:1")
	frame := map[string]any{"type": "inbox_resolved", "item_id": "inb-1", "resolution": "expired", "by": "", "reason": "no answer before it expired", "refs": []any{"501"}}
	if err := bot.onInboxResolved(context.Background(), frame); err != nil {
		t.Fatal(err)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	note := api.calls[len(api.calls)-1]
	if text := note.payload["text"].(string); !strings.Contains(text, "Expired: no answer before it expired") || strings.Contains(text, " by ") {
		t.Fatalf("note = %q", text)
	}
}

// The human's own send that ended unanswered reads as such, not as an item
// with "nothing to answer".
func TestTelegramSaysWhenTheHumansSendWentUnanswered(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	bot, _ := newSurfaceBot(t, api.URL, "http://127.0.0.1:1")
	frame := map[string]any{"type": "inbox_resolved", "item_id": "inb-1", "resolution": "expired", "reason": "no answer before it expired", "refs": []any{"701"}, "sent_to": "gone"}
	if err := bot.onInboxResolved(context.Background(), frame); err != nil {
		t.Fatal(err)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	note := api.calls[len(api.calls)-1]
	reply, _ := note.payload["reply_parameters"].(map[string]any)
	if text := note.payload["text"].(string); !strings.Contains(text, "No answer from @gone: no answer before it expired") || strings.Contains(text, "Nothing to answer") || reply["message_id"] == nil {
		t.Fatalf("note = %+v", note.payload)
	}
}

// Replayed replies (#1445) carry duplicate:true alongside the cached warning;
// the bridge must not repost the caveat.
func TestTelegramSkipsWarningOnReplayedReply(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	var calls int
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/inbox/reply" {
			http.NotFound(w, r)
			return
		}
		calls++
		if calls == 1 {
			_, _ = w.Write([]byte(`{"action":"replied","warning":"delivery to bob is uncertain; do not resend"}`))
			return
		}
		_, _ = w.Write([]byte(`{"action":"replied","warning":"delivery to bob is uncertain; do not resend","duplicate":true}`))
	}))
	t.Cleanup(daemon.Close)

	bot, _ := newSurfaceBot(t, api.URL, daemon.URL)
	if handled, err := bot.replyOn(context.Background(), 499, "ship it", 601, nil); !handled || err != nil {
		t.Fatalf("first replyOn = (%v, %v)", handled, err)
	}
	if handled, err := bot.replyOn(context.Background(), 499, "ship it", 601, nil); !handled || err != nil {
		t.Fatalf("replay replyOn = (%v, %v)", handled, err)
	}

	sent := api.sent()
	if len(sent) != 1 {
		t.Fatalf("expected 1 warning message across initial + replay, got %d: %+v", len(sent), sent)
	}
	if text, _ := sent[0].payload["text"].(string); !strings.Contains(text, "delivery to bob is uncertain") {
		t.Fatalf("unexpected warning text = %q", text)
	}
}
