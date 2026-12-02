package mobile

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestParseTargeted(t *testing.T) {
	tests := []struct {
		text, mode, target, message string
		slash                       bool
	}{
		{"@worker investigate", "ask", "worker", "investigate", false},
	}
	for _, test := range tests {
		mode, target, message, ok := parseTargeted(test.text, test.slash)
		if !ok || mode != test.mode || target != test.target || message != test.message {
			t.Fatalf("parseTargeted(%q) = %q %q %q %v", test.text, mode, target, message, ok)
		}
	}
	// No ask/notify choice where the human types (#762 item 3): notify and
	// fyi are ordinary words now.
	for _, text := range []string{"/notify @worker deploy done", "/fyi status", "notify @worker status"} {
		if _, _, _, ok := parseTargeted(text, true); ok {
			t.Fatalf("parseTargeted(%q) still reads a notify", text)
		}
	}
}

type capturedRequest struct {
	method  string
	path    string
	auth    string
	payload map[string]any
}

func fakeDaemon(t *testing.T) (*httptest.Server, <-chan capturedRequest) {
	t.Helper()
	requests := make(chan capturedRequest, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		requests <- capturedRequest{path: r.URL.Path, auth: r.Header.Get("Authorization"), payload: payload}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/ask":
			_, _ = w.Write([]byte(`{"correlation_id":"cid-1"}`))
		case "/conversation":
			_, _ = w.Write([]byte(`{"ok":true,"id":"inb-1","correlation_id":"cid-1"}`))
		case "/notify", "/ack", "/answer":
			_, _ = w.Write([]byte(`{"status":"sent"}`))
		case "/peers":
			_, _ = w.Write([]byte(`{"peers":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"detail":"not found"}`))
		}
	}))
	t.Cleanup(server.Close)
	return server, requests
}

func TestTelegramRoutesHumanMessageAsAsk(t *testing.T) {
	daemonServer, requests := fakeDaemon(t)
	telegramCalls := make(chan string, 10)
	telegramAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		telegramCalls <- r.URL.Path
		_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
	}))
	t.Cleanup(telegramAPI.Close)
	peer := NewDaemonPeer(daemonServer.URL, "secret", "telegram", "/telegram", "default")
	bot := NewTelegram("token", "42", peer)
	bot.apiBase = telegramAPI.URL
	if err := bot.onText(context.Background(), "@worker investigate"); err != nil {
		t.Fatal(err)
	}
	request := <-requests
	if request.path != "/conversation" || request.auth != "Bearer secret" || request.payload["to"] != "worker" || request.payload["text"] != "investigate" || request.payload["surface"] != "telegram" {
		t.Fatalf("bad daemon request: %+v", request)
	}
	select {
	case call := <-telegramCalls:
		t.Fatalf("successful Telegram ask should be quiet, got API call %s", call)
	default:
	}
}

func TestTelegramAcknowledgesUpdateOnlyAfterSuccessfulReply(t *testing.T) {
	daemonServer, _ := fakeDaemon(t)
	var mu sync.Mutex
	fail := true
	telegramAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		shouldFail := fail
		mu.Unlock()
		if shouldFail {
			_, _ = w.Write([]byte(`{"ok":false,"description":"temporary failure"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
	}))
	t.Cleanup(telegramAPI.Close)
	// Telegram chat IDs are large enough that fmt.Sprint(float64(id)) uses
	// scientific notation. Exercise the real JSON-decoded numeric shape so a
	// valid chat is not silently ignored before command dispatch.
	bot := NewTelegram("token", "347354611", NewDaemonPeer(daemonServer.URL, "secret", "telegram", "/telegram", "default"))
	bot.apiBase = telegramAPI.URL
	update := map[string]any{
		"update_id": float64(41),
		"message":   map[string]any{"message_id": float64(7), "text": "📋 peers", "chat": map[string]any{"id": float64(347354611)}},
	}
	if err := bot.handleUpdate(context.Background(), update); err == nil {
		t.Fatal("failed Telegram reply unexpectedly acknowledged")
	}
	if bot.offset != 0 {
		t.Fatalf("offset advanced after failure: %d", bot.offset)
	}
	mu.Lock()
	fail = false
	mu.Unlock()
	if err := bot.handleUpdate(context.Background(), update); err != nil {
		t.Fatal(err)
	}
	if bot.offset != 42 {
		t.Fatalf("offset after successful retry = %d, want 42", bot.offset)
	}
}

// The keyboard holds what needs you and who is there; addressing is in the
// message (@name), so it never holds a target (#762 item 4).
func TestTelegramReplyKeyboardHoldsNoTargets(t *testing.T) {
	bot := NewTelegram("token", "42", NewDaemonPeer("http://localhost:8377", "", "telegram", "/telegram", "default"))
	encoded, err := json.Marshal(bot.replyKeyboard())
	if err != nil {
		t.Fatal(err)
	}
	keyboard := string(encoded)
	if !strings.Contains(keyboard, keyInbox) || !strings.Contains(keyboard, keyPeers) || strings.Contains(keyboard, "clear") || strings.Contains(keyboard, "✦") {
		t.Fatalf("reply keyboard = %s", keyboard)
	}
}

func TestTelegramSendsAgentAttachmentAsPhoto(t *testing.T) {
	path := filepath.Join(t.TempDir(), "result.png")
	if err := os.WriteFile(path, []byte("fake image"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := make(chan *http.Request, 2)
	telegramAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls <- r.Clone(context.Background())
		_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
	}))
	t.Cleanup(telegramAPI.Close)
	bot := NewTelegram("token", "42", NewDaemonPeer("http://localhost:8377", "", "telegram", "/telegram", "default"))
	bot.apiBase = telegramAPI.URL
	if err := bot.onDaemon(context.Background(), map[string]any{
		"type": "notify", "from_peer": "worker", "text": "done",
		"attachments": []any{map[string]any{"path": path, "filename": "result.png", "content_type": "image/png"}},
	}); err != nil {
		t.Fatal(err)
	}
	message, photo := <-calls, <-calls
	if !strings.HasSuffix(message.URL.Path, "/sendMessage") || !strings.HasSuffix(photo.URL.Path, "/sendPhoto") || !strings.HasPrefix(photo.Header.Get("Content-Type"), "multipart/form-data;") {
		t.Fatalf("Telegram calls = %s then %s (%s)", message.URL.Path, photo.URL.Path, photo.Header.Get("Content-Type"))
	}
}

func TestSlackFiltersChannelAndSendsOnTheConversation(t *testing.T) {
	daemonServer, requests := fakeDaemon(t)
	var mu sync.Mutex
	var posts []map[string]any
	slackAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		posts = append(posts, payload)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(slackAPI.Close)
	peer := NewDaemonPeer(daemonServer.URL, "secret", "slack", "/slack", "default")
	bot := NewSlack("xoxb", "xapp", "C1", peer)
	bot.apiBase = slackAPI.URL
	if err := bot.onEvent(context.Background(), map[string]any{"type": "message", "channel": "other", "text": "ignore"}); err != nil {
		t.Fatal(err)
	}
	for _, event := range []map[string]any{
		{"type": "message", "channel": "C1", "text": "investigate", "ts": "1.000100"},
		{"type": "message", "channel": "C1", "text": "@worker look", "ts": "1.000200"},
	} {
		if err := bot.onEvent(context.Background(), event); err != nil {
			t.Fatal(err)
		}
	}
	// Plain text goes to the orchestrator (no to), @name to that agent; no
	// sticky target carries the first into the second.
	first, second := <-requests, <-requests
	if first.path != "/conversation" || first.payload["to"] != nil || first.payload["text"] != "investigate" ||
		first.payload["surface"] != "slack" || first.payload["idempotency_key"] != "slack:1.000100" || first.payload["ref"] != "1.000100" {
		t.Fatalf("plain text = %+v", first)
	}
	if second.path != "/conversation" || second.payload["to"] != "worker" || second.payload["text"] != "look" {
		t.Fatalf("@name = %+v", second)
	}
	mu.Lock()
	defer mu.Unlock()
	// Each sent message gets a 👍, as on Telegram.
	if len(posts) != 2 || posts[0]["name"] != "+1" || posts[0]["timestamp"] != "1.000100" || posts[1]["timestamp"] != "1.000200" {
		t.Fatalf("Slack confirmations = %v", posts)
	}
}

// Without the optional reactions:write scope, the confirmation is words in
// the message's thread.
func TestSlackConfirmsInWordsWithoutReactions(t *testing.T) {
	daemonServer, _ := fakeDaemon(t)
	var mu sync.Mutex
	var posts []map[string]any
	slackAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/reactions.add") {
			_, _ = w.Write([]byte(`{"ok":false,"error":"missing_scope"}`))
			return
		}
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		posts = append(posts, payload)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(slackAPI.Close)
	bot := NewSlack("xoxb", "xapp", "C1", NewDaemonPeer(daemonServer.URL, "secret", "slack", "/slack", "default"))
	bot.apiBase = slackAPI.URL
	if err := bot.onEvent(context.Background(), map[string]any{"type": "message", "channel": "C1", "text": "@worker look", "ts": "1.000300"}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(posts) != 1 || posts[0]["thread_ts"] != "1.000300" || !strings.Contains(posts[0]["text"].(string), "Sent to *@worker*") {
		t.Fatalf("Slack confirmations = %v", posts)
	}
}

func TestSlackHelp(t *testing.T) {
	daemonServer, requests := fakeDaemon(t)
	slackAPI, sent := recorder(t, "text")
	bot := NewSlack("xoxb", "xapp", "C1", NewDaemonPeer(daemonServer.URL, "secret", "slack", "/slack", "default"))
	bot.apiBase = slackAPI.URL
	if err := bot.onEvent(context.Background(), map[string]any{"type": "message", "channel": "C1", "text": "Help", "ts": "1.1"}); err != nil {
		t.Fatal(err)
	}
	if got := sent(); len(got) != 1 || got[0] != slackHelp {
		t.Fatalf("help = %q", got)
	}
	if len(requests) != 0 {
		t.Fatalf("help was sent as a message: %+v", <-requests)
	}
}

// Slack has no ask/notify choice and no sticky target either (#762 items
// 3, 4, 23): those commands are refused with a word, never sent on.
func TestSlackRefusesRetiredCommands(t *testing.T) {
	daemonServer, requests := fakeDaemon(t)
	slackAPI, sent := recorder(t, "text")
	bot := NewSlack("xoxb", "xapp", "C1", NewDaemonPeer(daemonServer.URL, "secret", "slack", "/slack", "default"))
	bot.apiBase = slackAPI.URL
	texts := []string{"notify @alpha hi", "fyi", "fyi @alpha done", "select @beta", "switch @beta", "clear"}
	for _, text := range texts {
		if err := bot.onEvent(context.Background(), map[string]any{"type": "message", "channel": "C1", "text": text}); err != nil {
			t.Fatal(err)
		}
	}
	if err := bot.onInteraction(context.Background(), map[string]any{"actions": []any{map[string]any{"value": "target:repow-1-x"}}}); err != nil {
		t.Fatal(err)
	}
	select {
	case req := <-requests:
		t.Fatalf("a retired command was sent: %+v", req)
	default:
	}
	if got := sent(); len(got) != len(texts)+1 || got[0] != slackRetired {
		t.Fatalf("answers = %q", got)
	}
}

// Text that merely starts with "fyi" is an ordinary message, not the old
// command.
func TestSlackFYIWordIsAMessage(t *testing.T) {
	if slackRetiredCommand("fyi the deploy is green") || slackRetiredCommand("select the best option and go") || slackRetiredCommand("switch branches") || slackRetiredCommand("to staging") || !slackRetiredCommand("fyi @alpha done") || !slackRetiredCommand("notify") {
		t.Fatal("slackRetiredCommand matches the wrong text")
	}
	if slackAllCommand("all good") || slackAllCommand("all of it") || !slackAllCommand("all") || !slackAllCommand("All 5") {
		t.Fatal("slackAllCommand matches the wrong text")
	}
}
