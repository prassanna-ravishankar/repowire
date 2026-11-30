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

const tooLongDetail = "message text is 90000 bytes; the limit is 64000. Split it, or attach the rest as a file."

// refusingDaemon answers every send with the daemon's text-limit refusal.
func refusingDaemon(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_ = json.NewEncoder(w).Encode(map[string]any{"detail": tooLongDetail, "limit": 64000, "size": 90000})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// recorder is a fake chat API that keeps every message the bridge posts.
func recorder(t *testing.T, field string) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var texts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		if text, _ := payload[field].(string); text != "" {
			mu.Lock()
			texts = append(texts, text)
			mu.Unlock()
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), texts...) }
}

// A message the daemon refuses for its length reaches the human as a short,
// readable reply that says to split it, not as silence and not as an offer
// to retry the same text.
func TestBridgesTellTheHumanAMessageIsTooLong(t *testing.T) {
	tgAPI, tgSent := recorder(t, "text")
	tg := NewTelegram("token", "42", NewDaemonPeer(refusingDaemon(t).URL, "", "telegram", "/telegram", "default"))
	tg.apiBase = tgAPI.URL
	if err := tg.onText(context.Background(), "@worker "+strings.Repeat("长", 30000)); err != nil {
		t.Fatal(err)
	}
	sent := tgSent()
	if len(sent) != 1 || !strings.Contains(sent[0], "Too long to send to @worker") || !strings.Contains(sent[0], "Split it") || strings.Contains(sent[0], "retry") {
		t.Fatalf("Telegram replies = %q", sent)
	}
	if p := tg.takePending(); p != nil {
		t.Fatalf("a too-long message must not be kept for a retry: %+v", p)
	}

	slackAPI, slackSent := recorder(t, "text")
	sl := NewSlack("xoxb", "xapp", "C1", NewDaemonPeer(refusingDaemon(t).URL, "", "slack", "/slack", "default"))
	sl.apiBase = slackAPI.URL
	sl.setTarget("worker")
	if err := sl.onEvent(context.Background(), map[string]any{"type": "message", "channel": "C1", "text": strings.Repeat("长", 30000)}); err != nil {
		t.Fatal(err)
	}
	if sent := slackSent(); len(sent) != 1 || !strings.Contains(sent[0], "Too long to send") || !strings.Contains(sent[0], "Split it") {
		t.Fatalf("Slack replies = %q", sent)
	}
}
