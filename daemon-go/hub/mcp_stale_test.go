package hub

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/internal/statetest"
	"github.com/repowire/repowire/daemon-go/mcpstdio"
)

// staleCall POSTs a tools/call the way a runtime's request reaches /mcp and
// returns the body's messages, one per line, as the stdio proxy hands them on.
func staleCall(t *testing.T, url, tool string, meta map[string]any, headers map[string]string) []map[string]any {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 7, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": map[string]any{}, "_meta": meta},
	})
	req, _ := http.NewRequest(http.MethodPost, url+"/mcp", bytes.NewReader(body))
	// What the stdio proxy sends, and no more.
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var msg map[string]any
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			t.Fatalf("line %q of %q: %v", line, raw, err)
		}
		out = append(out, msg)
	}
	return out
}

func staleText(t *testing.T, msg map[string]any) string {
	t.Helper()
	result, _ := msg["result"].(map[string]any)
	content, _ := result["content"].([]any)
	if result["isError"] != true || len(content) != 1 {
		t.Fatalf("not a tool error: %v", msg)
	}
	text, _ := content[0].(map[string]any)["text"].(string)
	return text
}

func staleServer(t *testing.T) string {
	t.Helper()
	h, _ := newMCPTestHub(t, config.MCPHTTPConfig{Enabled: true, RequireAuth: false, AllowUnauthenticatedLocalhost: true})
	mux := http.NewServeMux()
	h.Routes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

var (
	claudeMeta = map[string]any{"claudecode/toolUseId": "toolu_1", "progressToken": 1}
	codexMeta  = map[string]any{"threadId": "019a", "callId": "call_1", "progressToken": 1}
)

// A Claude Code session that listed its tools before the cut calls an old
// name: it is told what replaced it, and the proxy hands its runtime the
// list_changed that makes Claude Code re-list (rehearsed with 2.1.340).
func TestAStaleCallFromClaudeCodeNamesTheReplacementAndRefreshesTheList(t *testing.T) {
	msgs := staleCall(t, staleServer(t), "whoami", claudeMeta, nil)
	if len(msgs) != 2 {
		t.Fatalf("messages = %v", msgs)
	}
	if got, want := staleText(t, msgs[0]), "whoami was renamed to peers; your tool list is being refreshed, call peers (its first line is you)."; got != want {
		t.Fatalf("text = %q, want %q", got, want)
	}
	if msgs[0]["id"] != float64(7) || msgs[1]["method"] != "notifications/tools/list_changed" || msgs[1]["id"] != nil {
		t.Fatalf("messages = %v", msgs)
	}
}

// Codex ignores list_changed and nothing reaches a loaded thread's list
// (rehearsed with 0.172: config/mcpServer/reload and a resume while loaded do
// not; only a resume after every client left re-lists), so a Codex session
// is told to restart and, until then, to use the CLI in its shell.
func TestAStaleCallFromCodexSaysToRestartAndUseTheCLIMeanwhile(t *testing.T) {
	msgs := staleCall(t, staleServer(t), "notify_peer", codexMeta, nil)
	if got, want := staleText(t, msgs[0]), "notify_peer was renamed to send; restart this session to load the new tools, then call send. Until then you still have the mesh through the repowire CLI in your shell, which acts as you: `repowire peers`, `repowire send TO MESSAGE`, `repowire inbox`, `repowire reply MESSAGE_ID MESSAGE`."; got != want {
		t.Fatalf("text = %q, want %q", got, want)
	}
}

// A client that speaks HTTP MCP itself gets one JSON-RPC message, never a
// second line it would not parse, and no claim that its list is refreshing.
func TestAStaleCallFromAnHTTPClientIsOneMessage(t *testing.T) {
	msgs := staleCall(t, staleServer(t), "ack", claudeMeta, map[string]string{"Mcp-Protocol-Version": "2025-06-18"})
	if len(msgs) != 1 {
		t.Fatalf("messages = %v", msgs)
	}
	if got, want := staleText(t, msgs[0]), "ack was renamed to reply; restart this session to load the new tools, then call reply."; got != want {
		t.Fatalf("text = %q, want %q", got, want)
	}
	msgs = staleCall(t, staleServer(t), "ack", claudeMeta, map[string]string{"User-Agent": "claude-code/2.1.340"})
	if len(msgs) != 1 || strings.Contains(staleText(t, msgs[0]), "refreshed") {
		t.Fatalf("messages = %v", msgs)
	}
}

// The stale answer comes before the identity gate: a list is stale whoever
// calls, and a stale session's proof may have lapsed too.
func TestAStaleCallIsAnsweredBeforeTheIdentityGate(t *testing.T) {
	msgs := staleCall(t, staleServer(t), "list_peers", claudeMeta, map[string]string{"X-Repowire-Peer": "nobody", "X-Repowire-Identity-Proof": "forged"})
	if got := staleText(t, msgs[0]); !strings.HasPrefix(got, "list_peers was renamed to peers;") {
		t.Fatalf("text = %q", got)
	}
}

// A tool the daemon serves goes to it untouched: the body read for the
// check is the body the SDK gets.
func TestACurrentToolIsNotAnsweredAsStale(t *testing.T) {
	msgs := staleCall(t, staleServer(t), "peers", claudeMeta, nil)
	result, _ := msgs[0]["result"].(map[string]any)
	if len(msgs) != 1 || result == nil || result["isError"] == true {
		t.Fatalf("messages = %v", msgs)
	}
}

func TestStaleToolTexts(t *testing.T) {
	for _, c := range []struct {
		name       string
		refreshing bool
		want       string
	}{
		{"broadcast", true, `broadcast was renamed to send; your tool list is being refreshed, call send with to="*".`},
		{"job_create", true, "job_create was removed from the agent tools; run `repowire advanced jobs` in a shell instead. Your tool list is being refreshed."},
		{"job_create", false, "job_create was removed from the agent tools; run `repowire advanced jobs` in a shell instead. Restart this session to load the new tools."},
		{"review_queue", false, "review_queue was removed from the agent tools, with no replacement. Restart this session to load the new tools."},
		{"frobnicate", true, `Unknown tool "frobnicate": your tool list is being refreshed; call a tool from the new list.`},
		{"frobnicate", false, `Unknown tool "frobnicate": this session's tool list is older than the daemon's; restart this session to load the new tools.`},
	} {
		if got := staleToolText(c.name, c.refreshing); got != c.want {
			t.Errorf("%s/%v = %q, want %q", c.name, c.refreshing, got, c.want)
		}
	}
}

// Every removed name stays removed: none of them is a tool /mcp serves.
func TestRemovedToolsAreNotServed(t *testing.T) {
	h, _ := newMCPTestHub(t, config.MCPHTTPConfig{Enabled: true})
	if len(h.mcp.tools) != 10 {
		t.Fatalf("tools = %v", h.mcp.tools)
	}
	for name := range removedTools {
		if h.mcp.tools[name] {
			t.Errorf("%s is served", name)
		}
	}
	for name, gone := range removedTools {
		if gone.tool != "" && !h.mcp.tools[gone.tool] {
			t.Errorf("%s names %s, which is not served", name, gone.tool)
		}
	}
}

// /health reports the tool set and since when it has been listed; a restart
// on the same set keeps since, so doctor's cutoff is the switch, not the
// last restart.
func TestHealthReportsTheToolSetSinceItWasFirstListed(t *testing.T) {
	store := statetest.NewStore(t, filepath.Join(t.TempDir(), "state.db"))
	first, err := store.RecordMCPToolSet(t.Context(), "aaaa", time.Unix(1000, 0))
	if err != nil {
		t.Fatal(err)
	}
	again, _ := store.RecordMCPToolSet(t.Context(), "aaaa", time.Unix(2000, 0))
	moved, _ := store.RecordMCPToolSet(t.Context(), "bbbb", time.Unix(3000, 0))
	if first.Since != 1000 || again.Since != 1000 || moved.Since != 3000 || moved.Hash != "bbbb" {
		t.Fatalf("first=%v again=%v moved=%v", first, again, moved)
	}

	h := newTestHub(t)
	h.store = store
	t.Cleanup(h.CloseBackground)
	h.WithMCP(config.MCPHTTPConfig{Enabled: true}, nil)
	mux := http.NewServeMux()
	h.Routes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var health struct {
		MCPTools struct {
			Hash  string `json:"hash"`
			Since int64  `json:"since"`
		} `json:"mcp_tools"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&health)
	names := make([]string, 0, len(h.mcp.tools))
	for name := range h.mcp.tools {
		names = append(names, name)
	}
	if health.MCPTools.Hash != ToolSetHash(names) || health.MCPTools.Since < time.Now().Add(-time.Minute).Unix() {
		t.Fatalf("mcp_tools = %+v", health.MCPTools)
	}
}

// Without a recorded tool set (its listing failed at startup) no call is
// taken for stale: every call goes on to the SDK.
func TestNoRecordedToolSetAnswersNothingAsStale(t *testing.T) {
	h := &Hub{mcp: &mcpDeps{}}
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"peers"}}`
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	if h.answerStaleToolCall(httptest.NewRecorder(), r) {
		t.Fatal("answered with no tool set")
	}
	if rest, _ := io.ReadAll(r.Body); string(rest) != body {
		t.Fatalf("body = %q", rest)
	}
}

// Each stale call is counted by the runtime that made it, for /health and
// doctor: a switch's stale sessions are countable as they repair.
func TestStaleCallsAreCountedByRuntime(t *testing.T) {
	h, _ := newMCPTestHub(t, config.MCPHTTPConfig{Enabled: true, RequireAuth: false, AllowUnauthenticatedLocalhost: true})
	mux := http.NewServeMux()
	h.Routes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	for _, meta := range []map[string]any{claudeMeta, codexMeta, codexMeta, {"progressToken": 1}} {
		staleCall(t, srv.URL, "whoami", meta, nil)
	}
	staleCall(t, srv.URL, "peers", claudeMeta, nil) // a current tool is not stale
	resp, err := http.Get(srv.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var health struct {
		MCPTools struct {
			StaleCalls map[string]int `json:"stale_calls"`
		} `json:"mcp_tools"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&health)
	if got := health.MCPTools.StaleCalls; len(got) != 3 || got["claude-code"] != 1 || got["codex"] != 2 || got["other"] != 1 {
		t.Fatalf("stale_calls = %v", got)
	}
}

// The proxy says it is the proxy, so a 2026-07-28 call (with the
// MCP-Protocol-Version the proxy now adds) still gets the list_changed that
// makes Claude Code re-list.
func TestAStaleCallThroughTheProxyOnTheNewRevisionStillRefreshes(t *testing.T) {
	meta := map[string]any{"io.modelcontextprotocol/protocolVersion": "2026-07-28"}
	for k, v := range claudeMeta {
		meta[k] = v
	}
	msgs := staleCall(t, staleServer(t), "whoami", meta, map[string]string{
		"Mcp-Protocol-Version": "2026-07-28", "Mcp-Method": "tools/call", "Mcp-Name": "whoami", mcpstdio.ProxyHeader: "1",
	})
	if len(msgs) != 2 || msgs[1]["method"] != "notifications/tools/list_changed" || !strings.Contains(staleText(t, msgs[0]), "refreshed") {
		t.Fatalf("messages = %v", msgs)
	}
	// The 2026-07-28 result names its type; an older caller's does not.
	if got := msgs[0]["result"].(map[string]any)["resultType"]; got != "complete" {
		t.Fatalf("resultType = %v, want complete", got)
	}
	if old := staleCall(t, staleServer(t), "whoami", claudeMeta, nil); old[0]["result"].(map[string]any)["resultType"] != nil {
		t.Fatalf("a 2025 caller's result = %v", old[0])
	}
}
