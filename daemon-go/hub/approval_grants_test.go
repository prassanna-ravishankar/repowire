package hub

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
)

// alphaPane is the pane the registered agent "alpha" runs in. Its hook names
// it by its folder ("alpha"); it registers as "alpha-claude-code".
const alphaPane = "%7"

// registerAlpha registers the agent its approval questions come from, and
// returns its peer id.
func registerAlpha(t *testing.T, s *inboxStack) string {
	t.Helper()
	path, pane := "/work/alpha", alphaPane
	id, _, err := s.h.reg.AllocateAndRegister(context.Background(), peer.AllocateParams{
		Circle: "default", Backend: proto.AgentClaudeCode, Role: proto.RoleAgent, Path: &path, PaneID: &pane,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(id)
}

func grantsOf(t *testing.T, s *inboxStack, peer string) []any {
	t.Helper()
	return decodeBody(t, getURL(t, s.srv.URL+"/peers/"+peer+"/approval-grants"))["grants"].([]any)
}

// askTool opens a blocking tool-permission question from alpha's hook (named
// by its folder, in alpha's pane) for tool in session, offering allow and
// allow_session, and returns its answer.
func askTool(t *testing.T, s *inboxStack, cid, tool, session string) <-chan map[string]any {
	return askToolIn(t, s, cid, tool, session, alphaPane)
}

func askToolIn(t *testing.T, s *inboxStack, cid, tool, session, pane string) <-chan map[string]any {
	t.Helper()
	got := make(chan map[string]any, 1)
	go func() {
		resp := postJSON(t, s.srv.URL+"/questions/ask-blocking", map[string]any{
			"from_peer": "alpha", "prompt": "Allow " + tool + "?", "scope": "tool_permission",
			"correlation_id": cid, "timeout_seconds": 30,
			"options": []map[string]any{
				{"id": "allow", "title": "Allow once"}, {"id": "allow_session", "title": "Allow " + tool + " for this session"},
			},
			"metadata": map[string]any{"tool_name": tool, "session_id": session, "pane_id": pane},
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
	alpha := registerAlpha(t, s)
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

	// Filed under the agent's peer id, not the name its hook gave.
	grants := grantsOf(t, s, alpha)
	if len(grants) != 1 {
		t.Fatalf("grants = %v, want one", grants)
	}
	grant := grants[0].(map[string]any)
	if grant["tool"] != "Bash" || grant["session_id"] != "sess-1" || grant["granted_via"] != "ios" || grant["peer_id"] != alpha {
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
	alpha := registerAlpha(t, s)
	answerers := map[string]func(cid string){
		"another agent": func(cid string) {
			answer(t, s, map[string]any{"correlation_id": cid, "option_id": "allow_session", "from_peer": "oc-beta"})
		},
		"the asker": func(cid string) {
			answer(t, s, map[string]any{"correlation_id": cid, "option_id": "allow_session", "from_peer": alpha})
		},
		"the CLI's own identity": func(cid string) {
			answer(t, s, map[string]any{"correlation_id": cid, "option_id": "allow_session", "from_peer": "repowire-cli"})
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
	if grants := grantsOf(t, s, alpha); len(grants) != 0 {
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
	alpha := registerAlpha(t, s)
	got := askTool(t, s, "perm-1", "Bash", "sess-1")
	waitAsked(t, s, "perm-1")
	answer(t, s, map[string]any{"correlation_id": "perm-1", "option_id": "allow_session"})
	answered(t, got)
	id := grantsOf(t, s, alpha)[0].(map[string]any)["id"].(string)

	req, _ := http.NewRequest(http.MethodDelete, s.srv.URL+"/peers/"+alpha+"/approval-grants/"+id, nil)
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

// A question whose asker can't be proven (no pane or session binding that
// names one registered peer) is never granted: the human's "for this
// session" allows once, and a peer that merely shares the hook's name gets
// nothing.
func TestAnUnprovenAskerIsNeverGranted(t *testing.T) {
	s := newInboxStack(t)
	registerAlpha(t, s)
	got := askToolIn(t, s, "perm-1", "Bash", "sess-1", "%99")
	waitAsked(t, s, "perm-1")
	answer(t, s, map[string]any{"correlation_id": "perm-1", "option_id": "allow_session"})
	if body := answered(t, got); body["option_id"] != "allow" || body["grant"] != nil {
		t.Fatalf("answer = %v, want allow once and no grant", body)
	}
	if grants := grantsOf(t, s, "alpha"); len(grants) != 0 {
		t.Fatalf("grants under the hook's name = %v, want none", grants)
	}
}

// The blocking-question route maps the service's refusals to their statuses:
// a bad question is 422, and an asker mid-switch is 409.
func TestABlockingQuestionsRefusalsKeepTheirStatuses(t *testing.T) {
	s := newInboxStack(t)
	for what, body := range map[string]map[string]any{
		"no prompt":          {"from_peer": "alpha"},
		"permission no opts": {"from_peer": "alpha", "prompt": "Allow Bash?", "scope": "tool_permission"},
	} {
		if resp := postJSON(t, s.srv.URL+"/questions/ask-blocking", body); resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("%s: status %d, want 422", what, resp.StatusCode)
		}
	}
	if err := s.asks.BeginQuiesce(context.Background(), "alpha"); err != nil {
		t.Fatal(err)
	}
	defer s.asks.EndQuiesce(context.Background(), "alpha")
	if resp := postJSON(t, s.srv.URL+"/questions/ask-blocking", map[string]any{"from_peer": "alpha", "prompt": "Ship it?"}); resp.StatusCode != http.StatusConflict {
		t.Fatalf("quiesced: status %d, want 409", resp.StatusCode)
	}
}
