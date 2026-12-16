package mobile

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// replayDaemon answers /inbox/reply with a warning. A repeat of a
// message_ref is the daemon's replay (duplicate). dropFirst cuts the first
// attempt's connection after the daemon recorded it, as a timeout would, so
// its result is never seen.
func replayDaemon(t *testing.T, dropFirst bool) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	seen := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/inbox/reply" {
			_, _ = w.Write([]byte(`{"items":[]}`))
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		ref := textField(body, "message_ref")
		mu.Lock()
		dup := seen[ref]
		seen[ref] = true
		mu.Unlock()
		if !dup && dropFirst {
			conn, _, _ := w.(http.Hijacker).Hijack()
			_ = conn.Close()
			return
		}
		out := `{"ok":true,"action":"replied","sent_item":"inb-5","warning":"delivery to bob@beta is uncertain; do not resend"`
		if dup {
			out += `,"duplicate":true`
		}
		_, _ = w.Write([]byte(out + "}"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func warnings(texts []string) int {
	n := 0
	for _, text := range texts {
		if strings.Contains(text, "uncertain") {
			n++
		}
	}
	return n
}

// A reply's warning is posted once: a replay of the reply (a redelivered
// update) posts it only if this bridge has not shown it, as when the first
// attempt's result was lost (#1445). A restarted bridge may post it again:
// a repeat, never a loss.
func TestTelegramPostsAReplysWarningOnce(t *testing.T) {
	for _, dropFirst := range []bool{false, true} {
		srv := replayDaemon(t, dropFirst)
		bot, sent := commandBot(t, srv.URL)
		update := map[string]any{"update_id": float64(9), "message": map[string]any{
			"message_id": float64(620), "text": "thanks, ship it", "chat": map[string]any{"id": float64(42)},
			"reply_to_message": map[string]any{"message_id": float64(600)},
		}}
		first := bot.onUpdate(context.Background(), update)
		if dropFirst != (first != nil) {
			t.Fatalf("dropFirst=%v: first attempt err %v", dropFirst, first)
		}
		if err := bot.onUpdate(context.Background(), update); err != nil {
			t.Fatalf("dropFirst=%v: replay: %v", dropFirst, err)
		}
		if n := warnings(sent()); n != 1 {
			t.Fatalf("dropFirst=%v: warning posted %d times (%q)", dropFirst, n, sent())
		}
		// A restarted bridge does not know it was shown: it shows it.
		fresh, freshSent := commandBot(t, srv.URL)
		if err := fresh.onUpdate(context.Background(), update); err != nil {
			t.Fatal(err)
		}
		if n := warnings(freshSent()); n != 1 {
			t.Fatalf("dropFirst=%v: a restarted bridge posted the warning %d times", dropFirst, n)
		}
	}
}

// Slack's redelivered thread reply is the same case; a warning that failed
// to post is posted by the next replay.
func TestSlackPostsAReplysWarningOnce(t *testing.T) {
	for _, dropFirst := range []bool{false, true} {
		srv := replayDaemon(t, dropFirst)
		api := newFakeSlackAPI(t, nil)
		slack, _ := newSlackSurface(t, api.URL, srv.URL)
		_, first := slack.onThreadReply(context.Background(), "1.000100", "1.000200", "thanks, ship it")
		if dropFirst != (first != nil) {
			t.Fatalf("dropFirst=%v: first attempt err %v", dropFirst, first)
		}
		if _, err := slack.onThreadReply(context.Background(), "1.000100", "1.000200", "thanks, ship it"); err != nil {
			t.Fatalf("dropFirst=%v: replay: %v", dropFirst, err)
		}
		var texts []string
		for _, p := range api.posts() {
			texts = append(texts, p.payload["text"].(string))
			if strings.Contains(texts[len(texts)-1], "uncertain") && p.payload["thread_ts"] != "1.000100" {
				t.Fatalf("the warning went to %v, not the reply's thread", p.payload["thread_ts"])
			}
		}
		if n := warnings(texts); n != 1 {
			t.Fatalf("dropFirst=%v: warning posted %d times (%q)", dropFirst, n, texts)
		}
	}
	srv := replayDaemon(t, false)
	failing := true
	api := newFakeSlackAPI(t, func(_ int, call slackCall, w http.ResponseWriter) bool {
		if call.method == "chat.postMessage" && failing {
			_, _ = w.Write([]byte(`{"ok":false,"error":"ratelimited"}`))
			return true
		}
		return false
	})
	slack, _ := newSlackSurface(t, api.URL, srv.URL)
	if handled, err := slack.onThreadReply(context.Background(), "1.000100", "1.000200", "thanks, ship it"); !handled || err != nil {
		t.Fatalf("a failed warning failed the reply: %v %v", handled, err)
	}
	failing = false
	for range 2 { // the replay posts it; a later one does not
		_, _ = slack.onThreadReply(context.Background(), "1.000100", "1.000200", "thanks, ship it")
	}
	tries := 0
	for _, p := range api.posts() {
		if strings.Contains(p.payload["text"].(string), "uncertain") {
			tries++
		}
	}
	if tries != 2 {
		t.Fatalf("warning tried %d times; want the failed post, then the replay's, and no more", tries)
	}
}

// Past the daemon's replay window a shown outcome is forgotten, one entry
// at a time.
func TestAShownWarningIsForgottenAfterTheReplayWindow(t *testing.T) {
	var r replyWarnings
	r.shown = map[string]time.Time{"inb-1": time.Now().Add(-replayWindow - time.Minute), "inb-2": time.Now()}
	posts := 0
	for _, item := range []string{"inb-1", "inb-2"} {
		r.post(map[string]any{"warning": "uncertain", "sent_item": item, "duplicate": true}, "telegram", func(string) error { posts++; return nil })
	}
	if posts != 1 {
		t.Fatalf("posted %d, want only the expired outcome's", posts)
	}
}

// Only a replay of a shown outcome is skipped: a fresh outcome, a replay of
// another outcome (the daemon sent the reply anew, then replayed that), and
// an outcome with no sent_item are shown.
func TestOnlyAShownOutcomesReplayIsSkipped(t *testing.T) {
	var r replyWarnings
	posts := 0
	send := func(string) error { posts++; return nil }
	for _, result := range []map[string]any{
		{"warning": "uncertain", "sent_item": "inb-5"},                    // shown
		{"warning": "uncertain", "sent_item": "inb-5", "duplicate": true}, // skipped
		{"warning": "uncertain", "sent_item": "inb-6", "duplicate": true}, // shown: never seen
		{"warning": "uncertain", "sent_item": "inb-5"},                    // shown: fresh
		{"warning": "uncertain", "duplicate": true},                       // shown: unknown outcome
	} {
		r.post(result, "telegram", send)
	}
	if posts != 4 {
		t.Fatalf("posted %d, want 4", posts)
	}
}
