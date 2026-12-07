package hooks

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The unread count is for a pull peer only: a push peer has its mail in
// context already.
func TestUnreadHintIsForPullPeers(t *testing.T) {
	hookTestEnvironment(t)
	answer := map[string]any{}
	var query string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/messages" {
			http.NotFound(w, r)
			return
		}
		query = r.URL.RawQuery
		_ = json.NewEncoder(w).Encode(answer)
	}))
	defer server.Close()
	configureHookTestDaemon(t, server.URL)

	two := []any{map[string]any{"message_id": "msg-1"}, map[string]any{"message_id": "msg-2"}}
	answer = map[string]any{"delivery": "pull", "messages": two}
	if got := unreadHint("repow-1"); !strings.HasPrefix(got, "[repowire] 2 unread message(s): inbox(unread=true)") || !strings.Contains(query, "unread=1") || !strings.Contains(query, "peer=repow-1") {
		t.Fatalf("pull hint = %q (query %q)", got, query)
	}
	answer = map[string]any{"delivery": "pull", "messages": two, "next_cursor": "c"}
	if got := unreadHint("repow-1"); !strings.HasPrefix(got, "[repowire] 2+ unread") {
		t.Fatalf("paged hint = %q", got)
	}
	answer = map[string]any{"delivery": "push", "messages": two}
	if got := unreadHint("repow-1"); got != "" {
		t.Fatalf("push hint = %q", got)
	}
	answer = map[string]any{"delivery": "pull", "messages": []any{}}
	if got := unreadHint("repow-1"); got != "" {
		t.Fatalf("nothing unread = %q", got)
	}
}

// A question the Stop drains from the queue (hooks-only Codex) shows its
// option_id hint.
func TestStopShowsAQueuedQuestion(t *testing.T) {
	hookTestEnvironment(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/deliveries/pending":
			_ = json.NewEncoder(w).Encode(map[string]any{"deliveries": []any{map[string]any{
				"kind": "ask", "correlation_id": "ask-1", "message_id": "msg-1", "from_peer": "alpha", "text": "which region?", "question": true}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	configureHookTestDaemon(t, server.URL)

	block := queuedDeliveryBlock("%1")
	if !strings.Contains(block, `reply("msg-1", option_id=...)`) {
		t.Fatalf("drained question = %q", block)
	}
}

// Stop drains the queue exactly for a session without a native inbox: its
// ws-hook refuses frames, so its mail arrives only here (finding 1).
func TestStopDrainsOnlyWithoutANativeInbox(t *testing.T) {
	t.Setenv(claudeMessagingSocketEnv, "")
	if !stopDrainsQueue("claude-code") || !stopDrainsQueue("codex") {
		t.Fatal("a session without a native inbox must drain at Stop")
	}
	t.Setenv(claudeMessagingSocketEnv, "uds:/tmp/claude.sock")
	if stopDrainsQueue("claude-code") {
		t.Fatal("a Claude session with its inbox must not block at Stop")
	}
}
