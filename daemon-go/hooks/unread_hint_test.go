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

// A question answered this turn by reply(message_id) is not reminded of:
// the reminder matches the message id /asks/pending names as well as the
// correlation id.
func TestReminderSkipsAQuestionRepliedByMessageID(t *testing.T) {
	hookTestEnvironment(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"asks": []any{
			map[string]any{"correlation_id": "ask-1", "message_id": "msg-1", "from_peer": "alpha", "text": "which region?"},
			map[string]any{"correlation_id": "ask-2", "message_id": "msg-2", "from_peer": "alpha", "text": "which zone?"},
		}})
	}))
	defer server.Close()
	configureHookTestDaemon(t, server.URL)

	handled := handledCIDs([]toolCall{{Name: "mcp__repowire__reply", Input: map[string]any{"message_id": "msg-1", "option_id": "eu"}}})
	block := reminderBlockFrom("pane_id", "%1", handled)
	if !strings.Contains(block, "1 open question(s)") || strings.Contains(block, "which region") || !strings.Contains(block, "msg-2 from @alpha: which zone?") {
		t.Fatalf("reminder = %q", block)
	}
}

// A question the Stop drains from the queue shows its option_id hint, and is
// not listed again as a reminder in the same Stop.
func TestStopShowsAQueuedQuestionOnce(t *testing.T) {
	hookTestEnvironment(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/deliveries/pending":
			_ = json.NewEncoder(w).Encode(map[string]any{"deliveries": []any{map[string]any{
				"kind": "ask", "correlation_id": "ask-1", "message_id": "msg-1", "from_peer": "alpha", "text": "which region?", "question": true}}})
		case "/asks/pending":
			_ = json.NewEncoder(w).Encode(map[string]any{"asks": []any{
				map[string]any{"correlation_id": "ask-1", "message_id": "msg-1", "from_peer": "alpha", "text": "which region?"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	configureHookTestDaemon(t, server.URL)

	handled := map[string]bool{}
	block := queuedDeliveryBlock("%1", handled)
	if !strings.Contains(block, `reply("msg-1", option_id=...)`) {
		t.Fatalf("drained question = %q", block)
	}
	if reminder := reminderBlock("%1", handled); reminder != "" {
		t.Fatalf("reminded of it again: %q", reminder)
	}
}
