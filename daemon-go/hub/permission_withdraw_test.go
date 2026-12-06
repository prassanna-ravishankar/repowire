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
	got := make(chan map[string]any, 1)
	go func() {
		resp := postJSON(t, s.srv.URL+"/questions/ask-blocking", map[string]any{
			"from_peer": "oc-alpha", "prompt": "run rm -rf build?", "scope": "tool_permission",
			"correlation_id": "oc-perm-1", "timeout_seconds": 30,
			"options": []map[string]any{{"id": "once", "title": "Allow once"}},
		})
		got <- decodeBody(t, resp)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok := s.asks.Get("oc-perm-1"); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the blocking question was never registered")
		}
		time.Sleep(5 * time.Millisecond)
	}
	resp := postJSON(t, s.srv.URL+"/answer", map[string]any{
		"correlation_id": "oc-perm-1", "outcome": "cancelled", "message": "answered in OpenCode",
	})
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
	if ask, ok := s.asks.Get("oc-perm-1"); !ok || !ask.Closed {
		t.Fatalf("question = %+v, want closed", ask)
	}
}
