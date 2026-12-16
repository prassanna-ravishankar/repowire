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

// commandDaemon answers the reads the Telegram commands make and records
// every request.
func commandDaemon(t *testing.T, conversationStatus int, conversationBody string) (*httptest.Server, func() []capturedRequest) {
	t.Helper()
	var mu sync.Mutex
	var seen []capturedRequest
	now := time.Now().UTC().Add(-5 * time.Minute).Format(time.RFC3339Nano)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		seen = append(seen, capturedRequest{method: r.Method, path: r.URL.RequestURI(), payload: payload})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/inbox" && r.URL.Query().Get("needs_reply") == "1":
			_, _ = w.Write([]byte(`{"items":[{"id":"inb-2","from":"beta","text":"merge #12?","created_at":"` + now + `"},{"id":"inb-1","from":"alpha","text":"which branch?","created_at":"` + now + `"}]}`))
		case r.URL.Path == "/inbox":
			_, _ = w.Write([]byte(`{"items":[{"id":"inb-1","from":"alpha","text":"which branch?","created_at":"` + now + `"},{"id":"inb-3","from":"gamma","text":"deployed","created_at":"` + now + `"}]}`))
		case r.URL.Path == "/conversation" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"items":[{"id":"inb-9","from":{"name":"alpha"},"excerpt":"tests green","created_at":"` + now + `"},{"id":"inb-10","from":{"name":"human","role":"human"},"excerpt":"ship it","delivery":"uncertain","delivery_warning":"delivery to bob@beta is uncertain; do not resend","created_at":"` + now + `"}]}`))
		case r.URL.Path == "/conversation":
			w.WriteHeader(conversationStatus)
			_, _ = w.Write([]byte(conversationBody))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server, func() []capturedRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]capturedRequest(nil), seen...)
	}
}

func commandBot(t *testing.T, daemonURL string) (*Telegram, func() []string) {
	t.Helper()
	api, sent := recorder(t, "text")
	bot := NewTelegram("token", "42", NewDaemonPeer(daemonURL, "", "telegram", "/telegram", "default"))
	bot.apiBase = api.URL
	return bot, sent
}

func TestTelegramForwardsTheItemItReplies(t *testing.T) {
	daemon, seen := commandDaemon(t, http.StatusOK, `{"ok":true,"forwarded":"delegated"}`)
	bot, _ := commandBot(t, daemon.URL)
	update := map[string]any{"update_id": float64(3), "message": map[string]any{
		"message_id": float64(610), "text": "/fwd @beta can you take this?", "chat": map[string]any{"id": float64(42)},
		"reply_to_message": map[string]any{"message_id": float64(600)},
	}}
	if err := bot.onUpdate(context.Background(), update); err != nil {
		t.Fatal(err)
	}
	var forward *capturedRequest
	for _, req := range seen() {
		if req.path == "/conversation" {
			forward = &req
		}
		if req.path == "/inbox/reply" {
			t.Fatalf("a forward must not also reply: %+v", req)
		}
	}
	if forward == nil || forward.payload["forward_ref"] != "600" || forward.payload["to"] != "beta" || forward.payload["text"] != "can you take this?" ||
		forward.payload["surface"] != "telegram" || forward.payload["idempotency_key"] != "telegram:610" {
		t.Fatalf("forward = %+v", forward)
	}
}

// A forward the daemon accepted with a warning (an uncertain delivery to
// another machine) says so in the chat: do not forward again (#1369 review).
func TestTelegramShowsAForwardsWarning(t *testing.T) {
	daemon, _ := commandDaemon(t, http.StatusOK, `{"ok":true,"forwarded":"delegated","warning":"delivery to bob@beta is uncertain; do not delegate again"}`)
	bot, sent := commandBot(t, daemon.URL)
	update := map[string]any{"update_id": float64(4), "message": map[string]any{
		"message_id": float64(611), "text": "/fwd @bob@beta yours", "chat": map[string]any{"id": float64(42)},
		"reply_to_message": map[string]any{"message_id": float64(600)},
	}}
	if err := bot.onUpdate(context.Background(), update); err != nil {
		t.Fatal(err)
	}
	if got := sent(); len(got) != 1 || got[0] != "⚠️ delivery to bob@beta is uncertain; do not delegate again" {
		t.Fatalf("telegram said %q", got)
	}
}

// A warning that fails to post does not fail the update: the forward is in,
// so the update is handled and later ones are not held up (#1369 review).
func TestTelegramFinishesAnUpdateWhoseWarningFailsToPost(t *testing.T) {
	daemon, _ := commandDaemon(t, http.StatusOK, `{"ok":true,"forwarded":"delegated","warning":"delivery to bob@beta is uncertain; do not delegate again"}`)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sendMessage") {
			http.Error(w, `{"ok":false,"description":"down"}`, http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	t.Cleanup(api.Close)
	bot := NewTelegram("token", "42", NewDaemonPeer(daemon.URL, "", "telegram", "/telegram", "default"))
	bot.apiBase = api.URL
	update := map[string]any{"update_id": float64(5), "message": map[string]any{
		"message_id": float64(612), "text": "/fwd @bob@beta yours", "chat": map[string]any{"id": float64(42)},
		"reply_to_message": map[string]any{"message_id": float64(600)},
	}}
	if err := bot.onUpdate(context.Background(), update); err != nil {
		t.Fatalf("an accepted forward whose warning failed to post: %v", err)
	}
}

func TestTelegramRetiredCommandsExplainAndSendNothing(t *testing.T) {
	for _, text := range []string{"/select beta", "/switch beta", "/clear", "/notify @beta done", "/fyi done", "/to beta"} {
		daemon, seen := commandDaemon(t, http.StatusOK, `{}`)
		bot, sent := commandBot(t, daemon.URL)
		if err := bot.onText(context.Background(), text, 700); err != nil {
			t.Fatal(err)
		}
		for _, req := range seen() {
			if req.path == "/conversation" || req.path == "/ask" || req.path == "/notify" {
				t.Fatalf("%q sent %+v", text, req)
			}
		}
		if got := sent(); len(got) != 1 || got[0] != retiredCommand {
			t.Fatalf("%q answered %q", text, got)
		}
	}
}

func TestTelegramInboxListsWhatNeedsYouFirst(t *testing.T) {
	daemon, _ := commandDaemon(t, http.StatusOK, `{}`)
	bot, sent := commandBot(t, daemon.URL)
	if err := bot.onText(context.Background(), "/inbox"); err != nil {
		t.Fatal(err)
	}
	got := sent()
	if len(got) != 1 {
		t.Fatalf("sent %q", got)
	}
	text := got[0]
	// Open asks oldest first, then unread that is not already listed.
	need, alpha, beta, unread, gamma := strings.Index(text, "2 need you"), strings.Index(text, "@alpha"), strings.Index(text, "@beta"), strings.Index(text, "Unread:"), strings.Index(text, "@gamma")
	if need < 0 || alpha < need || beta < alpha || unread < beta || gamma < unread || strings.Count(text, "@alpha") != 1 {
		t.Fatalf("/inbox = %q", text)
	}
}

func TestTelegramAllIsADigest(t *testing.T) {
	daemon, seen := commandDaemon(t, http.StatusOK, `{}`)
	bot, sent := commandBot(t, daemon.URL)
	if err := bot.onText(context.Background(), "/all 5"); err != nil {
		t.Fatal(err)
	}
	reqs := seen()
	if len(reqs) != 1 || reqs[0].path != "/conversation?peer=%2A&zoom=all&limit=5" {
		t.Fatalf("requests = %+v", reqs)
	}
	if got := sent(); len(got) != 1 || !strings.Contains(got[0], "@alpha: tests green") {
		t.Fatalf("/all = %q", got)
	}
	// An uncertain send keeps its caveat in the digest, with no retry (#1435).
	if got := sent(); !strings.Contains(got[0], "ship it\n  ⚠️ delivery to bob@beta is uncertain; do not resend") {
		t.Fatalf("/all lost the caveat: %q", got)
	}
	if err := bot.onText(context.Background(), "/all lots"); err != nil {
		t.Fatal(err)
	}
	if got := sent(); !strings.Contains(got[len(got)-1], "Usage: /all") {
		t.Fatalf("/all lots = %q", got)
	}
}

func TestTelegramSaysWhenNoOrchestratorTakesPlainText(t *testing.T) {
	// The daemon's real shape: routeErr nests the map under detail.
	daemon, _ := commandDaemon(t, http.StatusConflict, `{"detail":{"error":"no_orchestrator","hint":"No orchestrator is registered: name a peer with to."}}`)
	bot, sent := commandBot(t, daemon.URL)
	if err := bot.onText(context.Background(), "what's up?", 701); err != nil {
		t.Fatal(err)
	}
	if got := sent(); len(got) != 1 || !strings.Contains(got[0], "No orchestrator is running") || !strings.Contains(got[0], "@name") {
		t.Fatalf("sent %q", got)
	}
}

func TestTelegramMalformedForwardIsNeverAnAnswer(t *testing.T) {
	daemon, seen := commandDaemon(t, http.StatusOK, `{}`)
	bot, sent := commandBot(t, daemon.URL)
	for _, text := range []string{"/fwd", "/fwd beta", "/forward"} {
		update := map[string]any{"update_id": float64(4), "message": map[string]any{
			"message_id": float64(620), "text": text, "chat": map[string]any{"id": float64(42)},
			"reply_to_message": map[string]any{"message_id": float64(600)},
		}}
		if err := bot.onUpdate(context.Background(), update); err != nil {
			t.Fatal(err)
		}
	}
	for _, req := range seen() {
		if req.method == http.MethodPost {
			t.Fatalf("a malformed /fwd was sent: %+v", req)
		}
	}
	if got := sent(); len(got) != 3 || !strings.Contains(got[0], "Usage") {
		t.Fatalf("sent %q", got)
	}
}

func TestTelegramLongCommandRepliesAreSplit(t *testing.T) {
	daemon, _ := commandDaemon(t, http.StatusOK, `{}`)
	bot, sent := commandBot(t, daemon.URL)
	long := strings.Repeat("a line of text\n", 600) // about 9000 characters
	if err := bot.sendReply(context.Background(), long); err != nil {
		t.Fatal(err)
	}
	got := sent()
	if len(got) < 3 {
		t.Fatalf("a 9000-character reply went as %d message(s)", len(got))
	}
	for _, part := range got {
		if n := len([]rune(part)); n > telegramMessageLimit {
			t.Fatalf("a part is %d characters", n)
		}
	}
}

// A photo swipe-replied onto a message answers it with the photo; one onto a
// message the bot did not render goes on as a new message.
func TestTelegramPhotoReplies(t *testing.T) {
	for _, tc := range []struct {
		name        string
		replyStatus int
		wantPaths   []string
	}{
		{"answers the item", http.StatusOK, []string{"/attachments", "/inbox/reply"}},
		{"unknown message: a new message", http.StatusNotFound, []string{"/attachments", "/inbox/reply", "/conversation"}},
		{"inbox not ready: a new message", http.StatusServiceUnavailable, []string{"/attachments", "/inbox/reply", "/conversation"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var paths []string
			var replyBody map[string]any
			daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/inbox" { // the read sweep every message makes
					mu.Lock()
					paths = append(paths, r.URL.Path)
					mu.Unlock()
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/attachments":
					_, _ = w.Write([]byte(`{"id":"att-1","filename":"shot.jpg"}`))
				case "/inbox/reply":
					_ = json.NewDecoder(r.Body).Decode(&replyBody)
					w.WriteHeader(tc.replyStatus)
					_, _ = w.Write([]byte(`{"ok":true,"action":"acked"}`))
				default:
					_, _ = w.Write([]byte(`{"ok":true,"id":"inb-1"}`))
				}
			}))
			t.Cleanup(daemon.Close)
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/getFile") {
					_, _ = w.Write([]byte(`{"ok":true,"result":{"file_path":"photos/shot.jpg"}}`))
					return
				}
				if strings.Contains(r.URL.Path, "/file/") {
					_, _ = w.Write([]byte("jpeg bytes"))
					return
				}
				_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
			}))
			t.Cleanup(api.Close)
			bot := NewTelegram("token", "42", NewDaemonPeer(daemon.URL, "", "telegram", "/telegram", "default"))
			bot.apiBase = api.URL
			update := map[string]any{"update_id": float64(5), "message": map[string]any{
				"message_id": float64(630), "caption": "here", "chat": map[string]any{"id": float64(42)},
				"photo":            []any{map[string]any{"file_id": "f1"}},
				"reply_to_message": map[string]any{"message_id": float64(600)},
			}}
			if err := bot.onUpdate(context.Background(), update); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if strings.Join(paths, ",") != strings.Join(tc.wantPaths, ",") {
				t.Fatalf("daemon calls = %v, want %v", paths, tc.wantPaths)
			}
			if atts, _ := replyBody["attachments"].([]any); replyBody["surface_ref"] != "600" || len(atts) != 1 || replyBody["text"] != "here" {
				t.Fatalf("reply = %+v", replyBody)
			}
		})
	}
}

// "Forward ..." without a slash and @name is ordinary text: as a swipe-reply
// it answers the item, never a usage hint (review of #782).
func TestForwardWordIsNotACommand(t *testing.T) {
	for text, want := range map[string]bool{"/fwd": true, "/forward x": true, "fwd @beta": true, "Forward @beta note": true,
		"Forward port 8080 through the tunnel": false, "fwd": false, "forwarded it": false} {
		if isForwardCommand(text) != want {
			t.Fatalf("isForwardCommand(%q) = %v", text, !want)
		}
	}
	if fwd, ok := forwardCommand("fwd @beta take it"); !ok || fwd.to != "beta" || fwd.note != "take it" {
		t.Fatalf("forwardCommand = %+v %v", fwd, ok)
	}
}

// The human's own send reads "No answer" when it went unanswered and "Not
// delivered" when its agent never took it (#1090).
func TestResolvedNoteForTheHumansSend(t *testing.T) {
	for _, c := range []struct{ resolution, reason, want string }{
		{"expired", "no answer before it expired", "⚠️ No answer from @gone: no answer before it expired."},
		{"lost", "not taken after 5 tries", "⚠️ Not delivered to @gone: not taken after 5 tries."},
	} {
		got := resolvedNote(map[string]any{"sent_to": "gone", "resolution": c.resolution, "reason": c.reason})
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.resolution, got, c.want)
		}
	}
}

// An All page cut short by the daemon's activity scan budget carries a
// cursor (#1443): the digest follows it until it has the n items asked for,
// oldest first, or history ends, so "/all 3" never stops at an empty page.
func TestTheAllDigestFollowsACutPage(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.RequestURI())
		item := func(id, text string) map[string]any {
			return map[string]any{"id": id, "excerpt": text, "from": map[string]any{"name": "alpha"}}
		}
		var page map[string]any
		switch r.URL.Query().Get("before") {
		case "":
			page = map[string]any{"items": []any{}, "older": "c1"}
		case "c1":
			page = map[string]any{"items": []any{item("tr-2", "second")}, "older": "c2"}
		default:
			page = map[string]any{"items": []any{item("tr-0", "zeroth"), item("tr-1", "first")}, "older": "c3"}
		}
		_ = json.NewEncoder(w).Encode(page)
	}))
	defer srv.Close()
	lines, ok := allDigest(context.Background(), NewDaemonPeer(srv.URL, "", "telegram", "", ""), "3", "/all")
	if !ok || len(lines) != 4 || lines[0] != "Last 3, every agent:" {
		t.Fatalf("digest = %q", lines)
	}
	if !strings.Contains(lines[1], "zeroth") || !strings.Contains(lines[2], "first") || !strings.Contains(lines[3], "second") {
		t.Fatalf("digest out of order: %q", lines)
	}
	want := []string{"/conversation?peer=%2A&zoom=all&limit=3", "/conversation?peer=%2A&zoom=all&limit=3&before=c1", "/conversation?peer=%2A&zoom=all&limit=2&before=c2"}
	if fmt.Sprint(paths) != fmt.Sprint(want) {
		t.Fatalf("requests = %q\nwant %q", paths, want)
	}
}

// A digest that stops at its page cap with history still older says so,
// rather than passing a short or empty digest off as everything.
func TestTheAllDigestSaysWhenItStoppedEarly(t *testing.T) {
	pages := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages++
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "older": fmt.Sprint("c", pages)})
	}))
	defer srv.Close()
	lines, ok := allDigest(context.Background(), NewDaemonPeer(srv.URL, "", "telegram", "", ""), "3", "/all")
	if !ok || len(lines) != 1 || !strings.Contains(lines[0], "older history goes on") || pages != allPages {
		t.Fatalf("digest = %q after %d pages", lines, pages)
	}
}

// The digest's pages share one deadline: when a slow daemon runs it out
// after the first page, the digest shows what came and says it stopped early.
func TestTheAllDigestKeepsToOneDeadline(t *testing.T) {
	defer func(d time.Duration) { allDeadline = d }(allDeadline)
	allDeadline = 150 * time.Millisecond
	release := make(chan struct{})
	defer close(release)
	pages := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages++
		if pages > 1 {
			select { // slower than the deadline
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{map[string]any{"id": "tr-1", "excerpt": "first", "from": map[string]any{"name": "alpha"}}}, "older": "c1"})
	}))
	defer srv.Close()
	start := time.Now()
	lines, ok := allDigest(context.Background(), NewDaemonPeer(srv.URL, "", "telegram", "", ""), "3", "/all")
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("the digest took %v past its deadline", took)
	}
	if !ok || len(lines) != 3 || !strings.Contains(lines[1], "first") || !strings.Contains(lines[2], "Stopped early") {
		t.Fatalf("digest = %q", lines)
	}
}
