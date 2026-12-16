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

// replayDaemon answers /inbox/reply with a warning, sent_item inb-5. A
// repeat of a message_ref is the daemon's replay (duplicate). dropFirst cuts
// the first attempt's connection after the daemon recorded it, as a timeout
// would, so its result is never seen. It keeps inb-5's renderings.
type replayDaemon struct {
	mu       sync.Mutex
	seen     map[string]bool
	rendered map[string]string // surface → ref
}

func newReplayDaemon(t *testing.T, dropFirst bool) (*replayDaemon, *httptest.Server) {
	t.Helper()
	d := &replayDaemon{seen: map[string]bool{}, rendered: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		d.mu.Lock()
		defer d.mu.Unlock()
		switch r.URL.Path {
		case "/inbox/reply":
			ref := textField(body, "message_ref")
			dup := d.seen[ref]
			d.seen[ref] = true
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
		case "/inbox/inb-5/rendered":
			d.rendered[textField(body, "surface")] = textField(body, "surface_ref")
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/inbox/inb-5":
			pushes := []any{}
			for surface, ref := range d.rendered {
				pushes = append(pushes, map[string]any{"surface": surface, "surface_ref": ref})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "inb-5", "pushes": pushes})
		default:
			_, _ = w.Write([]byte(`{"items":[]}`))
		}
	}))
	t.Cleanup(srv.Close)
	return d, srv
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
// update, or one after a restart) posts it only if no earlier attempt did,
// which the warning's rendering of the reply's item records (#1445).
func TestTelegramPostsAReplysWarningOnce(t *testing.T) {
	for _, dropFirst := range []bool{false, true} {
		d, srv := newReplayDaemon(t, dropFirst)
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
		d.mu.Lock()
		ref := d.rendered["telegram"]
		d.mu.Unlock()
		if ref == "" {
			t.Fatalf("dropFirst=%v: the warning was not recorded as the reply's rendering", dropFirst)
		}
		// A restarted bridge knows from the daemon that it was shown.
		fresh, freshSent := commandBot(t, srv.URL)
		if err := fresh.onUpdate(context.Background(), update); err != nil {
			t.Fatal(err)
		}
		if n := warnings(freshSent()); n != 0 {
			t.Fatalf("dropFirst=%v: a restarted bridge posted the warning again", dropFirst)
		}
	}
}

// Slack's redelivered thread reply is the same case; a warning that failed
// to post is posted by the next replay.
func TestSlackPostsAReplysWarningOnce(t *testing.T) {
	for _, dropFirst := range []bool{false, true} {
		d, srv := newReplayDaemon(t, dropFirst)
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
		d.mu.Lock()
		ref := d.rendered["slack"]
		d.mu.Unlock()
		if n := warnings(texts); n != 1 || ref == "" {
			t.Fatalf("dropFirst=%v: warning posted %d times (%q), recorded as %q", dropFirst, n, texts, ref)
		}
	}
	d, srv := newReplayDaemon(t, false)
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
	_, _ = slack.onThreadReply(context.Background(), "1.000100", "1.000200", "thanks, ship it")
	tries := 0
	for _, p := range api.posts() {
		if strings.Contains(p.payload["text"].(string), "uncertain") {
			tries++
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if tries != 2 || d.rendered["slack"] == "" {
		t.Fatalf("warning tried %d times, recorded %q; want the failed post, then the replay's", tries, d.rendered["slack"])
	}
}
