package mobile

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"
)

func earlierReplyReceipt() map[string]any {
	return map[string]any{"ok": true, "action": "acked", "item_id": "inb-A", "correlation_id": "ask-A", "answered_earlier": map[string]any{"item_id": "inb-A", "correlation_id": "ask-A", "excerpt": "ship fixture-A?", "surface_ref": "701"}}
}

func earlierReplyDaemon(t *testing.T, reply func(int) map[string]any) *httptest.Server {
	t.Helper()
	var calls atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/inbox/reply" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(500)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["message_ref"] != "703" || body["surface_ref"] != "702" || body["answer_only"] != true {
			t.Errorf("changed reply identity: %+v", body)
		}
		_ = json.NewEncoder(w).Encode(reply(int(calls.Add(1))))
	}))
	t.Cleanup(s.Close)
	return s
}

func TestTelegramEarlierAnswerConfirmation(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	daemon := earlierReplyDaemon(t, func(int) map[string]any { return earlierReplyReceipt() })
	bot, _ := newSurfaceBot(t, api.URL, daemon.URL)
	handled, err := bot.onPlainAnswer(context.Background(), "go", 703)
	if !handled || err != nil {
		t.Fatalf("reply: %v %v", handled, err)
	}
	sends := api.sent()
	if len(sends) != 1 {
		t.Fatalf("confirmations: %+v", sends)
	}
	p := sends[0].payload
	if p["text"] != "✓ Answered #ask-A: ship fixture-A?" || p["parse_mode"] != nil {
		t.Fatalf("confirmation: %+v", p)
	}
	anchor := p["reply_parameters"].(map[string]any)
	if anchor["message_id"] != float64(701) || anchor["allow_sending_without_reply"] != true {
		t.Fatalf("anchor: %+v", anchor)
	}
	if len(api.calls) != 2 || api.calls[0].method != "setMessageReaction" {
		t.Fatalf("reaction changed: %+v", api.calls)
	}
}

func TestTelegramEarlierAnswerValidation(t *testing.T) {
	cases := map[string]func(map[string]any){
		"ordinary adjacent ask": func(r map[string]any) { delete(r, "answered_earlier") },
		"duplicate":             func(r map[string]any) { r["duplicate"] = true },
		"malformed duplicate":   func(r map[string]any) { r["duplicate"] = "false" },
		"not successful":        func(r map[string]any) { r["ok"] = false },
		"new ask":               func(r map[string]any) { r["action"] = "asked" },
		"read":                  func(r map[string]any) { r["action"] = "read" },
		"mismatched item":       func(r map[string]any) { r["item_id"] = "inb-B" },
		"mismatched CID":        func(r map[string]any) { r["correlation_id"] = "ask-B" },
		"bad context":           func(r map[string]any) { r["answered_earlier"] = "wrong" },
		"bad excerpt":           func(r map[string]any) { r["answered_earlier"].(map[string]any)["excerpt"] = 7 },
		"oversize excerpt":      func(r map[string]any) { r["answered_earlier"].(map[string]any)["excerpt"] = strings.Repeat("é", 201) },
		"bad CID": func(r map[string]any) {
			r["correlation_id"] = "ask-A\nspoof"
			r["answered_earlier"].(map[string]any)["correlation_id"] = r["correlation_id"]
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			api := newFakeTelegramAPI(t, nil)
			daemon := earlierReplyDaemon(t, func(int) map[string]any { r := earlierReplyReceipt(); change(r); return r })
			bot, _ := newSurfaceBot(t, api.URL, daemon.URL)
			handled, err := bot.onPlainAnswer(context.Background(), "go", 703)
			if !handled || err != nil || len(api.sent()) != 0 {
				t.Fatalf("malformed/ordinary reply changed behavior: %v %v %+v", handled, err, api.sent())
			}
			if len(api.calls) != 1 || api.calls[0].method != "setMessageReaction" {
				t.Fatalf("ordinary reaction changed: %+v", api.calls)
			}
		})
	}
}

func TestTelegramEarlierAnswerPreviewAndAnchor(t *testing.T) {
	for _, ref := range []string{"", "-1", "702", "703", "999", "1.1", "not-a-ref"} {
		t.Run("invalid ref "+ref, func(t *testing.T) {
			api := newFakeTelegramAPI(t, nil)
			daemon := earlierReplyDaemon(t, func(int) map[string]any {
				r := earlierReplyReceipt()
				c := r["answered_earlier"].(map[string]any)
				if ref == "" {
					delete(c, "surface_ref")
				} else {
					c["surface_ref"] = ref
				}
				c["excerpt"] = ""
				return r
			})
			bot, _ := newSurfaceBot(t, api.URL, daemon.URL)
			_, err := bot.onPlainAnswer(context.Background(), "go", 703)
			if err != nil {
				t.Fatal(err)
			}
			p := api.sent()[0].payload
			if p["text"] != "✓ Answered #ask-A" || p["reply_parameters"].(map[string]any)["message_id"] != float64(703) {
				t.Fatalf("fabricated context/anchor: %+v", p)
			}
		})
	}
	api := newFakeTelegramAPI(t, nil)
	daemon := earlierReplyDaemon(t, func(int) map[string]any {
		r := earlierReplyReceipt()
		r["answered_earlier"].(map[string]any)["excerpt"] = strings.Repeat("é", 100)
		return r
	})
	bot, _ := newSurfaceBot(t, api.URL, daemon.URL)
	_, err := bot.onPlainAnswer(context.Background(), "go", 703)
	if err != nil {
		t.Fatal(err)
	}
	text := api.sent()[0].payload["text"].(string)
	if !utf8.ValidString(text) || strings.TrimPrefix(text, "✓ Answered #ask-A: ") != strings.Repeat("é", 79)+"…" {
		t.Fatalf("UTF8 preview: %q", text)
	}
}

func TestTelegramEarlierAnswerConcurrentDuplicatesAndArrival(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	api.nextMsg = 703 // the human reply already consumed this message ID
	entered, release, duplicateEntered := make(chan struct{}), make(chan struct{}), make(chan struct{})
	daemon := earlierReplyDaemon(t, func(n int) map[string]any {
		if n == 1 {
			close(entered)
			<-release
		}
		r := earlierReplyReceipt()
		if n > 1 {
			r["duplicate"] = true
			close(duplicateEntered)
		}
		return r
	})
	bot, _ := newSurfaceBot(t, api.URL, daemon.URL)
	var wg sync.WaitGroup
	run := func() {
		defer wg.Done()
		handled, err := bot.onPlainAnswer(context.Background(), "go", 703)
		if !handled || err != nil {
			t.Errorf("reply: %v %v", handled, err)
		}
	}
	wg.Add(1)
	go run()
	<-entered
	// A newer ask arrives while reply-A's response is delayed. No mutable
	// renderer/daemon lookup may replace the captured receipt's question.
	bot.handleInboxItem(context.Background(), inboxFrame("inb-B", "ask", "never substitute fixture-B", "", map[string]any{"correlation_id": "ask-B"}))
	wg.Add(1)
	go run()
	<-duplicateEntered
	close(release)
	wg.Wait()
	confirmations := 0
	for _, c := range api.sent() {
		if strings.HasPrefix(c.payload["text"].(string), "✓ Answered #") {
			confirmations++
			if c.payload["text"] != "✓ Answered #ask-A: ship fixture-A?" || c.payload["reply_parameters"].(map[string]any)["message_id"] != float64(701) {
				t.Fatalf("new arrival changed canonical context: %+v", c.payload)
			}
		}
	}
	if confirmations != 1 {
		t.Fatalf("%d confirmations: %+v", confirmations, api.sent())
	}
}

func TestTelegramEarlierAnswerAmbiguousConfirmationNeverRetriesReply(t *testing.T) {
	var sends atomic.Int64
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sendMessage") {
			sends.Add(1)
			// Consume the accepted request, then lose its response: outcome unknown.
			var p map[string]any
			_ = json.NewDecoder(r.Body).Decode(&p)
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.Close()
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	defer api.Close()
	daemon := earlierReplyDaemon(t, func(n int) map[string]any {
		r := earlierReplyReceipt()
		if n > 1 {
			r["duplicate"] = true
		}
		return r
	})
	bot, _ := newSurfaceBot(t, api.URL, daemon.URL)
	for i := 0; i < 2; i++ {
		handled, err := bot.onPlainAnswer(context.Background(), "go", 703)
		if !handled || err != nil {
			t.Fatalf("confirmation failure replayed routing: %v %v", handled, err)
		}
	}
	if sends.Load() != 1 {
		t.Fatalf("%d ambiguous confirmation attempts", sends.Load())
	}
}

func TestTelegramEarlierAnswerProviderErrorIsBestEffort(t *testing.T) {
	api := newFakeTelegramAPI(t, func(_ int, c telegramCall) string {
		if c.method == "sendMessage" {
			return `{"ok":false,"error_code":429,"description":"rate limited","parameters":{"retry_after":1}}`
		}
		return ""
	})
	daemon := earlierReplyDaemon(t, func(int) map[string]any {
		r := earlierReplyReceipt()
		r["action"] = "answered"
		r["duplicate"] = false
		r["answered_earlier"].(map[string]any)["excerpt"] = "<b>literal</b> **plain**"
		return r
	})
	bot, _ := newSurfaceBot(t, api.URL, daemon.URL)
	handled, err := bot.onPlainAnswer(context.Background(), "go", 703)
	if !handled || err != nil || len(api.sent()) != 1 {
		t.Fatalf("provider error retried/rerouted: %v %v %+v", handled, err, api.sent())
	}
	if p := api.sent()[0].payload; p["parse_mode"] != nil || p["text"] != "✓ Answered #ask-A: <b>literal</b> **plain**" {
		t.Fatalf("markup interpreted: %+v", p)
	}
}

func TestTelegramExplicitReplyDoesNotAddEarlierConfirmation(t *testing.T) {
	api := newFakeTelegramAPI(t, nil)
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _ = json.NewEncoder(w).Encode(earlierReplyReceipt()) }))
	defer daemon.Close()
	bot, _ := newSurfaceBot(t, api.URL, daemon.URL)
	handled, err := bot.replyOn(context.Background(), 702, "go", 703, false, nil)
	if !handled || err != nil || len(api.sent()) != 0 {
		t.Fatalf("explicit reply changed: %v %v %+v", handled, err, api.sent())
	}
}
