package hub

import (
	"net/http"
	"testing"
	"time"
)

// A runtime whose tool permission was answered at its own prompt withdraws
// the question from the human's surfaces (the OpenCode plugin does, on
// permission.replied) by answering it cancelled through POST /answer: the
// blocked caller returns cancelled and the question closes.
func TestWithdrawnToolPermissionReturnsCancelled(t *testing.T) {
	s := newInboxStack(t)
	withdrawToolPermission(t, s, "oc-perm-1", func() *http.Response {
		return postJSON(t, s.srv.URL+"/answer", map[string]any{
			"correlation_id": "oc-perm-1", "outcome": "cancelled", "message": "answered in OpenCode",
		})
	})
}

// withdrawToolPermission opens a blocking tool-permission question cid,
// withdraws it with withdraw, and checks the blocked caller got cancelled.
func withdrawToolPermission(t *testing.T, s *inboxStack, cid string, withdraw func() *http.Response) {
	t.Helper()
	got := make(chan map[string]any, 1)
	go func() {
		resp := postJSON(t, s.srv.URL+"/questions/ask-blocking", map[string]any{
			"from_peer": "oc-alpha", "prompt": "run rm -rf build?", "scope": "tool_permission",
			"correlation_id": cid, "timeout_seconds": 30,
			"options": []map[string]any{{"id": "once", "title": "Allow once"}},
		})
		got <- decodeBody(t, resp)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok := s.asks.Get(cid); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the blocking question was never registered")
		}
		time.Sleep(5 * time.Millisecond)
	}
	resp := withdraw()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("withdraw: %d %v", resp.StatusCode, decodeBody(t, resp))
	}
	select {
	case body := <-got:
		if body["outcome"] != "cancelled" || body["message"] != "answered in OpenCode" {
			t.Fatalf("blocked caller got %v, want cancelled", body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the blocked caller never returned")
	}
	if ask, ok := s.asks.Get(cid); !ok || !ask.Closed {
		t.Fatalf("question = %+v, want closed", ask)
	}
}
