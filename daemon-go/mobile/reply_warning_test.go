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

// replayDaemon answers /inbox/reply with a warning. The first reply per
// message_ref is the original; a repeat is the daemon's replay (duplicate).
// dropFirst cuts the first attempt's connection, as a timeout would, after
// the daemon recorded it, so its result is never seen.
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

// A replayed reply (a redelivered update, or one after a restart) posts its
// warning only if no earlier attempt here saw the result: once per reply
// (#1445).
func TestTelegramPostsAReplysWarningOnce(t *testing.T) {
	for _, dropFirst := range []bool{false, true} {
		bot, sent := commandBot(t, replayDaemon(t, dropFirst).URL)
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
		// A new process knows of no attempt: its replay owes nothing.
		fresh, freshSent := commandBot(t, bot.daemon.baseURL)
		if err := fresh.onUpdate(context.Background(), update); err != nil {
			t.Fatal(err)
		}
		if n := warnings(freshSent()); n != 0 {
			t.Fatalf("dropFirst=%v: a restarted bridge posted the warning again", dropFirst)
		}
	}
}

// Slack's redelivered thread reply is the same case.
func TestSlackPostsAReplysWarningOnce(t *testing.T) {
	for _, dropFirst := range []bool{false, true} {
		daemon := replayDaemon(t, dropFirst)
		api := newFakeSlackAPI(t, nil)
		slack, _ := newSlackSurface(t, api.URL, daemon.URL)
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
		}
		if n := warnings(texts); n != 1 {
			t.Fatalf("dropFirst=%v: warning posted %d times (%q)", dropFirst, n, texts)
		}
	}
}
