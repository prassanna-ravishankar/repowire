package hub

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// askTool opens a blocking tool-permission question from oc-alpha for tool
// in session, offering allow and allow_session, and returns its answer.
func askTool(t *testing.T, s *inboxStack, cid, tool, session string) <-chan map[string]any {
	t.Helper()
	got := make(chan map[string]any, 1)
	go func() {
		resp := postJSON(t, s.srv.URL+"/questions/ask-blocking", map[string]any{
			"from_peer": "oc-alpha", "prompt": "Allow " + tool + "?", "scope": "tool_permission",
			"correlation_id": cid, "timeout_seconds": 30,
			"options": []map[string]any{
				{"id": "allow", "title": "Allow once"}, {"id": "allow_session", "title": "Allow " + tool + " for this session"},
			},
			"metadata": map[string]any{"tool_name": tool, "session_id": session},
		})
		got <- decodeBody(t, resp)
	}()
	return got
}

func waitAsked(t *testing.T, s *inboxStack, cid string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok := s.asks.Get(cid); ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s was never asked", cid)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func answered(t *testing.T, got <-chan map[string]any) map[string]any {
	t.Helper()
	select {
	case body := <-got:
		return body
	case <-time.After(5 * time.Second):
		t.Fatal("the blocked caller never returned")
		return nil
	}
}

func getURL(t *testing.T, url string) *http.Response {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func answer(t *testing.T, s *inboxStack, body map[string]any) {
	t.Helper()
	if resp := postJSON(t, s.srv.URL+"/answer", body); resp.StatusCode != http.StatusOK {
		t.Fatalf("answer %v: %d %v", body, resp.StatusCode, decodeBody(t, resp))
	}
}

// The human's "for this session" allows now, and the session's next approval
// for that tool at once, without asking; another tool or session still asks.
func TestAHumansSessionAllowGrantsTheRestOfTheSession(t *testing.T) {
	s := newInboxStack(t)
	got := askTool(t, s, "perm-1", "Bash", "sess-1")
	waitAsked(t, s, "perm-1")
	answer(t, s, map[string]any{"correlation_id": "perm-1", "option_id": "allow_session", "surface": "ios"})
	if body := answered(t, got); body["option_id"] != "allow" || body["grant"] != "session" {
		t.Fatalf("first answer = %v, want allow with a session grant", body)
	}

	again := answered(t, askTool(t, s, "perm-2", "Bash", "sess-1"))
	if again["option_id"] != "allow" || again["grant"] != "session" {
		t.Fatalf("second approval = %v, want allowed by the grant", again)
	}
	if _, ok := s.asks.Get("perm-2"); ok {
		t.Fatal("a granted approval still asked the human")
	}

	grants := decodeBody(t, getURL(t, s.srv.URL+"/peers/oc-alpha/approval-grants"))["grants"].([]any)
	if len(grants) != 1 {
		t.Fatalf("grants = %v, want one", grants)
	}
	grant := grants[0].(map[string]any)
	if grant["tool"] != "Bash" || grant["session_id"] != "sess-1" || grant["granted_via"] != "ios" {
		t.Fatalf("grant = %v", grant)
	}

	for cid, scope := range map[string][2]string{"perm-3": {"Edit", "sess-1"}, "perm-4": {"Bash", "sess-2"}} {
		other := askTool(t, s, cid, scope[0], scope[1])
		waitAsked(t, s, cid)
		answer(t, s, map[string]any{"correlation_id": cid, "outcome": "denied"})
		if body := answered(t, other); body["outcome"] != "denied" {
			t.Fatalf("%v = %v, want it asked and denied", scope, body)
		}
	}
}

// Only the human grants a session. An agent's allow_session, through the HTTP
// answer or the path MCP and mail replies take, and the asker's own, allow
// once and leave no grant: an agent cannot grant itself or another.
func TestOnlyTheHumanGrantsASession(t *testing.T) {
	s := newInboxStack(t)
	answerers := map[string]func(cid string){
		"another agent": func(cid string) {
			answer(t, s, map[string]any{"correlation_id": cid, "option_id": "allow_session", "from_peer": "oc-beta"})
		},
		"the asker": func(cid string) {
			answer(t, s, map[string]any{"correlation_id": cid, "option_id": "allow_session", "from_peer": "oc-alpha"})
		},
		"an agent over MCP": func(cid string) {
			caller, option := "oc-beta", "allow_session"
			if _, err := s.h.answerDirect(context.Background(), AnswerRequest{CorrelationID: cid, FromPeer: &caller, OptionID: &option}); err != nil {
				t.Fatalf("answerDirect: %v", err)
			}
		},
	}
	for who, give := range answerers {
		cid := "perm-" + who
		got := askTool(t, s, cid, "Bash", "sess-1")
		waitAsked(t, s, cid)
		give(cid)
		if body := answered(t, got); body["option_id"] != "allow" || body["grant"] != nil {
			t.Fatalf("%s: answer = %v, want allow once and no grant", who, body)
		}
	}
	if grants := decodeBody(t, getURL(t, s.srv.URL+"/peers/oc-alpha/approval-grants"))["grants"].([]any); len(grants) != 0 {
		t.Fatalf("grants = %v, want none", grants)
	}
	// Still asks: nothing was granted.
	got := askTool(t, s, "perm-after", "Bash", "sess-1")
	waitAsked(t, s, "perm-after")
	answer(t, s, map[string]any{"correlation_id": "perm-after", "outcome": "denied"})
	if body := answered(t, got); body["outcome"] != "denied" {
		t.Fatalf("after refusals = %v, want asked", body)
	}
}

// A revoked grant asks again.
func TestARevokedGrantAsksAgain(t *testing.T) {
	s := newInboxStack(t)
	got := askTool(t, s, "perm-1", "Bash", "sess-1")
	waitAsked(t, s, "perm-1")
	answer(t, s, map[string]any{"correlation_id": "perm-1", "option_id": "allow_session"})
	answered(t, got)
	grants := decodeBody(t, getURL(t, s.srv.URL+"/peers/oc-alpha/approval-grants"))["grants"].([]any)
	id := grants[0].(map[string]any)["id"].(string)

	req, _ := http.NewRequest(http.MethodDelete, s.srv.URL+"/peers/oc-alpha/approval-grants/"+id, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("revoke: %v %v", resp, err)
	}
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("revoking twice: %d, want 404", resp.StatusCode)
	}
	again := askTool(t, s, "perm-2", "Bash", "sess-1")
	waitAsked(t, s, "perm-2")
	answer(t, s, map[string]any{"correlation_id": "perm-2", "outcome": "denied"})
	if body := answered(t, again); body["outcome"] != "denied" {
		t.Fatalf("after revoke = %v, want asked", body)
	}
}
