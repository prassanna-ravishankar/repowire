package hooks

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// runPreToolUseWith feeds the hook one tool call and returns what it printed.
func runPreToolUseWith(t *testing.T, tool string) string {
	t.Helper()
	in, err := os.CreateTemp(t.TempDir(), "in")
	if err != nil {
		t.Fatal(err)
	}
	_ = json.NewEncoder(in).Encode(map[string]any{"tool_name": tool, "tool_input": map[string]any{"command": "go test"}, "session_id": "s1"})
	_, _ = in.Seek(0, 0)
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, stdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = in, write
	runPreToolUse("claude-code")
	os.Stdin, os.Stdout = stdin, stdout
	_ = write.Close()
	out, _ := io.ReadAll(read)
	_ = read.Close()
	_ = in.Close()
	return string(out)
}

// approvals.tools decides what the hook holds: a listed tool waits for the
// person's answer, any other tool runs without asking.
func TestPreToolUseHoldsOnlyApprovalTools(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	t.Setenv("REPOWIRE_EXPERIMENTS__REMOTE_TOOL_APPROVAL__ENABLED", "")
	t.Setenv("REPOWIRE_APPROVALS__TOOLS", "Bash")
	asked := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/questions/ask-blocking" {
			http.NotFound(w, r)
			return
		}
		asked++
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["scope"] != "tool_permission" {
			t.Errorf("scope = %v", body["scope"])
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"outcome": "answered", "option_id": "allow"})
	}))
	defer server.Close()
	configureHookTestDaemon(t, server.URL)

	if out := runPreToolUseWith(t, "Bash"); !strings.Contains(out, `"permissionDecision":"allow"`) || asked != 1 {
		t.Fatalf("Bash: asked %d, out %s; want one question and allow", asked, out)
	}
	if out := runPreToolUseWith(t, "Read"); out != "" || asked != 1 {
		t.Fatalf("Read: asked %d, out %q; want no question and no decision", asked, out)
	}
	t.Setenv("REPOWIRE_APPROVALS__TOOLS", "")
	if out := runPreToolUseWith(t, "Bash"); out != "" || asked != 1 {
		t.Fatalf("no tools: asked %d, out %q; want nothing held", asked, out)
	}
}

// The reason the agent reads says who decided (#1278): a timeout or an
// unreachable daemon never reads as the person's denial, and a person's
// denial keeps their message.
func TestPreToolUseDenialSaysWhoDecided(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	t.Setenv("REPOWIRE_EXPERIMENTS__REMOTE_TOOL_APPROVAL__ENABLED", "")
	t.Setenv("REPOWIRE_APPROVALS__TOOLS", "Bash")
	t.Setenv("REPOWIRE_APPROVALS__TIMEOUT_SECONDS", "7")
	var answer map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(answer)
	}))
	defer server.Close()
	configureHookTestDaemon(t, server.URL)
	for _, c := range []struct {
		answer map[string]any
		want   string
	}{
		{map[string]any{"outcome": "timed_out", "message": "blocking question timed out"}, `"permissionDecisionReason":"approval timed out: no answer within 7s"`},
		{map[string]any{"outcome": "denied", "message": "not on main"}, `"permissionDecisionReason":"denied by operator: not on main"`},
		{map[string]any{"outcome": "cancelled"}, `"permissionDecisionReason":"approval cancelled"`},
	} {
		answer = c.answer
		out := runPreToolUseWith(t, "Bash")
		if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, c.want) {
			t.Errorf("%v: %s, want deny with %s", c.answer, out, c.want)
		}
	}
}
