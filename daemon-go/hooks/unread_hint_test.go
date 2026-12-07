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

// A question answered this turn, by the mail verb or an alias, is not
// reminded of at its Stop.
func TestHandledByReplyOrAnswer(t *testing.T) {
	handled := handledCIDs([]toolCall{
		{Name: "mcp__repowire__reply", Input: map[string]any{"message_id": "ask-1"}},
		{Name: "mcp__repowire__answer", Input: map[string]any{"correlation_id": "ask-2", "option_id": "a"}},
	})
	if !handled["ask-1"] || !handled["ask-2"] {
		t.Fatalf("handled = %v", handled)
	}
}
