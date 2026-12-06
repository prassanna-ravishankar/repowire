package hub

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
)

func writeLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func toolTurnLine(uuid, ts string, content string) string {
	return `{"type":"assistant","sessionId":"s1","uuid":"` + uuid + `","timestamp":"` + ts + `","message":{"content":[` + content + `]}}`
}

func resultLine(ts, id string, isError bool, text string, extra string) string {
	errField := ""
	if isError {
		errField = `,"is_error":true`
	}
	return `{"type":"user","sessionId":"s1","timestamp":"` + ts + `"` + extra + `,"message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `","content":"` + text + `"` + errField + `}]}}`
}

// A Claude turn's tool calls carry id, status (running until their result,
// failed on is_error) and times; a turn with calls but no text is kept.
func TestClaudeToolCallsCarryStatusAndTimes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	writeLines(t, path,
		`{"type":"user","sessionId":"s1","timestamp":"2026-12-06T10:00:00Z","message":{"content":"go"}}`,
		toolTurnLine("a1", "2026-12-06T10:00:01Z", `{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"go test"}},{"type":"tool_use","id":"t2","name":"Read","input":{"file_path":"a.go"}}`),
		resultLine("2026-12-06T10:00:05Z", "t1", true, "exit status 1\\nFAIL hub", ""),
		resultLine("2026-12-06T10:00:02Z", "t2", false, "package hub", ""),
		toolTurnLine("a2", "2026-12-06T10:00:06Z", `{"type":"tool_use","id":"t3","name":"Edit","input":{"file_path":"a.go"}}`),
	)
	turns := parseClaudeHistory(path)
	if len(turns) != 2 || turns[1].Role != "assistant" || turns[1].Text != "" || turns[1].TurnID != "a1" {
		t.Fatalf("turns = %+v, want the user turn and a text-less assistant turn", turns)
	}
	calls := turns[1].ToolCalls
	if len(calls) != 3 {
		t.Fatalf("calls = %+v", calls)
	}
	want := []struct{ id, status, ended, err string }{
		{"t1", toolFailed, "2026-12-06T10:00:05Z", "exit status 1"},
		{"t2", toolDone, "2026-12-06T10:00:02Z", ""},
		{"t3", toolRunning, "", ""},
	}
	for i, w := range want {
		c := calls[i]
		if c.ID != w.id || c.Status != w.status || c.EndedAt != w.ended || c.Error != w.err || c.StartedAt == "" {
			t.Errorf("call %d = %+v, want %+v", i, c, w)
		}
	}
}

// The cache returns copies: a result arriving later updates the parser's
// call, never a slice a reader already holds.
func TestClaudeHistoryCacheResultDoesNotMutateEarlierRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	cache := &claudeHistoryCache{files: map[string]*claudeHistoryFile{}}
	call := toolTurnLine("a1", "2026-12-06T10:00:01Z", `{"type":"tool_use","id":"t1","name":"Bash","input":{}}`)
	writeLines(t, path, `{"type":"user","sessionId":"s1","timestamp":"2026-12-06T10:00:00Z","message":{"content":"go"}}`, call)
	first := cache.turns(path)
	writeLines(t, path, `{"type":"user","sessionId":"s1","timestamp":"2026-12-06T10:00:00Z","message":{"content":"go"}}`, call,
		resultLine("2026-12-06T10:00:03Z", "t1", false, "ok", ""))
	second := cache.turns(path)
	if first[1].ToolCalls[0].Status != toolRunning || second[1].ToolCalls[0].Status != toolDone {
		t.Fatalf("first %+v, second %+v", first[1].ToolCalls, second[1].ToolCalls)
	}
}

// A subagent's calls nest under the Agent call that started it, read from
// <session>/subagents/agent-<id>.jsonl and its meta; nesting goes deeper
// when a subagent starts one, and sidechain lines in the main transcript
// are not mixed into the parent's turn.
func TestClaudeSubagentsNestUnderTheirAgentCall(t *testing.T) {
	dir := t.TempDir()
	main := filepath.Join(dir, "s1.jsonl")
	subs := filepath.Join(dir, "s1", "subagents")
	writeLines(t, main,
		`{"type":"user","sessionId":"s1","timestamp":"2026-12-06T10:00:00Z","message":{"content":"review"}}`,
		toolTurnLine("a1", "2026-12-06T10:00:01Z", `{"type":"tool_use","id":"t-agent","name":"Agent","input":{"description":"run tests"}}`),
		`{"type":"assistant","isSidechain":true,"sessionId":"s1","uuid":"x","timestamp":"2026-12-06T10:00:02Z","message":{"content":[{"type":"tool_use","id":"inline","name":"Bash","input":{}}]}}`,
		resultLine("2026-12-06T10:00:09Z", "t-agent", false, "tests pass", `,"toolUseResult":{"agentId":"aaa"}`),
		toolTurnLine("a2", "2026-12-06T10:00:10Z", `{"type":"text","text":"Fixed."}`),
	)
	writeLines(t, filepath.Join(subs, "agent-aaa.meta.json"), `{"agentType":"general-purpose","description":"run tests","toolUseId":"t-agent","finished":true}`)
	writeLines(t, filepath.Join(subs, "agent-aaa.jsonl"),
		`{"type":"user","isSidechain":true,"sessionId":"s1","timestamp":"2026-12-06T10:00:01Z","message":{"content":"run the tests"}}`,
		`{"type":"assistant","isSidechain":true,"sessionId":"s1","uuid":"b1","timestamp":"2026-12-06T10:00:02Z","message":{"content":[{"type":"tool_use","id":"s-bash","name":"Bash","input":{"command":"go test"}},{"type":"tool_use","id":"s-agent","name":"Agent","input":{}}]}}`,
		`{"type":"user","isSidechain":true,"sessionId":"s1","timestamp":"2026-12-06T10:00:04Z","message":{"content":[{"type":"tool_result","tool_use_id":"s-bash","content":"FAIL","is_error":true},{"type":"tool_result","tool_use_id":"s-agent","content":"ok"}]}}`,
		`{"type":"assistant","isSidechain":true,"sessionId":"s1","uuid":"b2","timestamp":"2026-12-06T10:00:08Z","message":{"content":[{"type":"text","text":"tests pass"}]}}`,
	)
	writeLines(t, filepath.Join(subs, "agent-bbb.meta.json"), `{"agentType":"Explore","description":"look","toolUseId":"s-agent","finished":true}`)
	writeLines(t, filepath.Join(subs, "agent-bbb.jsonl"),
		`{"type":"assistant","isSidechain":true,"sessionId":"s1","uuid":"c1","timestamp":"2026-12-06T10:00:03Z","message":{"content":[{"type":"tool_use","id":"n-read","name":"Read","input":{}},{"type":"text","text":"found it"}]}}`,
	)

	turns := claudeHistories.turns(main)
	if len(turns) != 2 || turns[1].Text != "Fixed." {
		t.Fatalf("turns = %+v", turns)
	}
	if len(turns[1].ToolCalls) != 1 {
		t.Fatalf("parent turn calls = %+v, want only the Agent call", turns[1].ToolCalls)
	}
	calls := withSubagents(&turns[1])
	run := calls[0].Subagent
	if run == nil || run.ID != "aaa" || run.Type != "general-purpose" || run.Status != toolDone || run.Text != "tests pass" || run.StartedAt == "" || run.EndedAt == "" {
		t.Fatalf("subagent = %+v", run)
	}
	if len(run.ToolCalls) != 2 || run.ToolCalls[0].Status != toolFailed || run.ToolCalls[0].Error != "FAIL" {
		t.Fatalf("subagent calls = %+v", run.ToolCalls)
	}
	nested := run.ToolCalls[1].Subagent
	if nested == nil || nested.ID != "bbb" || nested.Text != "found it" || len(nested.ToolCalls) != 1 || nested.ToolCalls[0].ID != "n-read" {
		t.Fatalf("nested subagent = %+v", nested)
	}
	// The cached parse is untouched by nesting.
	if turns[1].ToolCalls[0].Subagent != nil {
		t.Fatal("withSubagents changed the cached turn")
	}
	// Old readers see {name, input} plus optional fields.
	raw, _ := json.Marshal(calls[0])
	var decoded map[string]any
	_ = json.Unmarshal(raw, &decoded)
	if decoded["name"] != "Agent" || decoded["input"] == nil || decoded["subagent"] == nil {
		t.Fatalf("wire = %s", raw)
	}
}

// A background subagent whose meta is not finished shows running, and so
// does the call that started it, though that call returned at once.
func TestClaudeBackgroundSubagentRuns(t *testing.T) {
	dir := t.TempDir()
	main := filepath.Join(dir, "s1.jsonl")
	writeLines(t, main,
		toolTurnLine("a1", "2026-12-06T10:00:01Z", `{"type":"tool_use","id":"t-agent","name":"Agent","input":{}}`),
		resultLine("2026-12-06T10:00:01Z", "t-agent", false, "launched", `,"toolUseResult":{"agentId":"ccc","isAsync":true}`),
	)
	writeLines(t, filepath.Join(dir, "s1", "subagents", "agent-ccc.meta.json"), `{"toolUseId":"t-agent","finished":false}`)
	writeLines(t, filepath.Join(dir, "s1", "subagents", "agent-ccc.jsonl"),
		`{"type":"assistant","isSidechain":true,"sessionId":"s1","uuid":"d1","timestamp":"2026-12-06T10:00:02Z","message":{"content":[{"type":"tool_use","id":"d-bash","name":"Bash","input":{}}]}}`)
	turns := parseClaudeHistory(main)
	calls := withSubagents(&turns[0])
	if calls[0].Status != toolRunning || calls[0].EndedAt != "" || calls[0].Subagent.Status != toolRunning || calls[0].Subagent.EndedAt != "" {
		t.Fatalf("call = %+v, subagent = %+v", calls[0], calls[0].Subagent)
	}
}

// A Codex turn is one assistant turn: its completed items (with status and
// times) as calls, a model-level call still waiting as running, and its
// final answer over its commentary. A spawned subagent's rollout nests
// under the spawn call.
func TestCodexTurnsGroupItemsAndNestSubagents(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	day := filepath.Join(home, ".codex", "sessions", "2026", "12", "06")
	parent := filepath.Join(day, "rollout-2026-12-06T10-00-00-parent.jsonl")
	writeLines(t, parent,
		`{"type":"session_meta","payload":{"id":"parent","cwd":"/r"}}`,
		`{"type":"response_item","timestamp":"2026-12-06T10:00:00Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"go"}]}}`,
		`{"type":"turn_context","payload":{"turn_id":"T1","cwd":"/r"}}`,
		`{"type":"response_item","timestamp":"2026-12-06T10:00:01Z","payload":{"type":"message","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"Looking."}]}}`,
		`{"type":"response_item","timestamp":"2026-12-06T10:00:01Z","payload":{"type":"custom_tool_call","call_id":"c-exec","name":"exec","input":"run"}}`,
		`{"type":"event_msg","timestamp":"2026-12-06T10:00:02Z","payload":{"type":"item_completed","turn_id":"T1","started_at_ms":1796551201000,"completed_at_ms":1796551202000,"item":{"type":"CommandExecution","id":"exec-1","command":["/bin/zsh","-lc","go test"],"status":"failed","exit_code":1,"aggregated_output":"FAIL hub\nmore"}}}`,
		`{"type":"response_item","timestamp":"2026-12-06T10:00:02Z","payload":{"type":"custom_tool_call_output","call_id":"c-exec","output":"done"}}`,
		`{"type":"response_item","timestamp":"2026-12-06T10:00:03Z","payload":{"type":"function_call","call_id":"c-wait","name":"wait","arguments":"{}"}}`,
		`{"type":"event_msg","timestamp":"2026-12-06T10:00:03Z","payload":{"type":"item_completed","turn_id":"T1","started_at_ms":1796551203000,"completed_at_ms":1796551203000,"item":{"type":"SubAgentActivity","id":"c-spawn","kind":"started","agent_thread_id":"child","agent_path":"/root/fix_tests"}}}`,
		`{"type":"event_msg","timestamp":"2026-12-06T10:00:09Z","payload":{"type":"item_completed","turn_id":"T1","started_at_ms":1796551209000,"completed_at_ms":1796551209000,"item":{"type":"SubAgentActivity","id":"x","kind":"completed","agent_thread_id":"child"}}}`,
		`{"type":"response_item","timestamp":"2026-12-06T10:00:10Z","payload":{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"Done."}]}}`,
		`{"type":"response_item","timestamp":"2026-12-06T10:00:11Z","payload":{"type":"message","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"late note"}]}}`,
	)
	writeLines(t, filepath.Join(day, "rollout-2026-12-06T10-00-03-child.jsonl"),
		`{"type":"session_meta","payload":{"id":"child","cwd":"/r","agent_role":"default","agent_path":"/root/fix_tests","agent_nickname":"Mendel"}}`,
		`{"type":"turn_context","payload":{"turn_id":"C1","cwd":"/r"}}`,
		`{"type":"event_msg","timestamp":"2026-12-06T10:00:04Z","payload":{"type":"item_completed","turn_id":"C1","started_at_ms":1796551204000,"completed_at_ms":1796551205000,"item":{"type":"McpToolCall","id":"exec-2","server":"repowire","tool":"ack","arguments":{"id":"1"},"status":"completed"}}}`,
		`{"type":"response_item","timestamp":"2026-12-06T10:00:08Z","payload":{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"fixed"}]}}`,
	)
	turns := parseCodexHistory(parent)
	if len(turns) != 2 || turns[1].TurnID != "T1" || turns[1].Text != "Done." {
		t.Fatalf("turns = %+v", turns)
	}
	calls := withSubagents(&turns[1])
	names := []string{}
	for _, c := range calls {
		names = append(names, c.Name+":"+c.Status)
	}
	if got := strings.Join(names, " "); got != "exec_command:failed wait:running spawn_agent:done" {
		t.Fatalf("calls = %s", got)
	}
	if calls[0].Input != "go test" || calls[0].Error != "FAIL hub" || calls[0].StartedAt == "" || calls[0].EndedAt == "" {
		t.Fatalf("exec = %+v", calls[0])
	}
	run := calls[2].Subagent
	if run == nil || run.ID != "child" || run.Type != "default" || run.Description != "fix_tests" || run.Status != toolDone || run.Text != "fixed" {
		t.Fatalf("subagent = %+v", run)
	}
	if len(run.ToolCalls) != 1 || run.ToolCalls[0].Name != "repowire__ack" || run.ToolCalls[0].Server != "repowire" || run.ToolCalls[0].Tool != "ack" {
		t.Fatalf("subagent calls = %+v", run.ToolCalls)
	}
}

// A live chat_turn for a turn history also has carries history's tree, and
// a turn being streamed shows its history copy instead of its deltas.
func TestTimelineUsesHistoryTreeForLiveTurns(t *testing.T) {
	r := newProvRig(t)
	peer := &proto.Peer{PeerID: "repow-1-me", DisplayName: "me"}
	ctx := context.Background()
	r.h.reg.AddEvent(ctx, "chat_turn", map[string]any{"peer_id": "repow-1-me", "peer": "me", "role": "assistant", "text": "Fixed.", "session_id": "s1", "turn_id": "a1", "tool_calls": []any{map[string]any{"name": "Bash", "input": "go test"}}})
	r.h.reg.AddEvent(ctx, "chat_turn_delta", map[string]any{"peer_id": "repow-1-me", "peer": "me", "role": "assistant", "kind": "tool_use", "session_id": "s1", "turn_id": "a2", "text": "Read", "tool_call": map[string]any{"name": "Read", "input": "a.go"}})
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	writeLines(t, path,
		`{"type":"user","sessionId":"s1","timestamp":"2026-12-06T10:00:00Z","message":{"content":"go"}}`,
		toolTurnLine("a1", "2026-12-06T10:00:01Z", `{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"go test"}},{"type":"text","text":"Fixed."}`),
		resultLine("2026-12-06T10:00:02Z", "t1", false, "ok", ""),
		`{"type":"user","sessionId":"s1","timestamp":"2026-12-06T10:00:03Z","message":{"content":"more"}}`,
		toolTurnLine("a2", "2026-12-06T10:00:04Z", `{"type":"tool_use","id":"t2","name":"Read","input":{"file_path":"a.go"}}`),
	)
	items := r.h.timeline(peer, historyResult{Turns: parseClaudeHistory(path)}, "")
	// By turn id, not position: the live event is stamped with the real
	// clock, so its place among history's fixed timestamps moves with it.
	assistants := map[string]timelineItem{}
	for _, item := range items {
		if item.Role == "assistant" {
			assistants[item.TurnID] = item
		}
	}
	if len(assistants) != 2 {
		t.Fatalf("assistant items = %+v", assistants)
	}
	live, streaming := assistants["a1"], assistants["a2"]
	if live.Source != "realtime" || live.ToolCalls[0].ID != "t1" || live.ToolCalls[0].Status != toolDone {
		t.Fatalf("live turn = %+v", live)
	}
	if streaming.Kind != "turn" || streaming.Source != "history" || streaming.ToolCalls[0].Status != toolRunning {
		t.Fatalf("streaming turn = %+v", streaming)
	}
}

// A live turn takes history's time when history has it: the daemon stamps the
// event when Stop posts it, after a prompt queued in the meantime was already
// written. The fixtures are in the past, so the receive clock is always later.
func TestTimelineOrdersLiveTurnsByTheirHistoryTime(t *testing.T) {
	r := newProvRig(t)
	peer := &proto.Peer{PeerID: "repow-1-me", DisplayName: "me"}
	r.h.reg.AddEvent(context.Background(), "chat_turn", map[string]any{"peer_id": "repow-1-me", "peer": "me", "role": "assistant", "text": "Fixed.", "session_id": "s1", "turn_id": "a1"})
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	writeLines(t, path,
		`{"type":"user","sessionId":"s1","timestamp":"2020-01-01T10:00:00.000Z","message":{"content":"go"}}`,
		toolTurnLine("a1", "2020-01-01T10:00:01.000Z", `{"type":"text","text":"Fixed."}`),
		`{"type":"user","sessionId":"s1","timestamp":"2020-01-01T10:00:02.000Z","message":{"content":"queued"}}`,
		toolTurnLine("a2", "2020-01-01T10:00:03.000Z", `{"type":"text","text":"Done."}`),
	)
	var got []string
	for _, item := range r.h.timeline(peer, historyResult{Turns: parseClaudeHistory(path)}, "") {
		got = append(got, item.Source+":"+item.Text)
		if item.TurnID == "a1" && item.Timestamp != "2020-01-01T10:00:01.000Z" {
			t.Fatalf("a1 timestamp = %s", item.Timestamp)
		}
	}
	if s := strings.Join(got, " "); s != "history:go realtime:Fixed. history:queued history:Done." {
		t.Fatalf("order = %s", s)
	}
}

// Claude names an MCP call mcp__<server>__<tool>; the call carries the two
// parts, and a built-in tool or a malformed name carries neither.
func TestClaudeCallSplitsMCPNames(t *testing.T) {
	for name, want := range map[string][2]string{
		"mcp__repowire__notify_peer":                                {"repowire", "notify_peer"},
		"mcp__plugin_repowire-remote_repowire-remote__authenticate": {"plugin_repowire-remote_repowire-remote", "authenticate"},
		"mcp__claude-artifacts__read_artifact":                      {"claude-artifacts", "read_artifact"},
		"mcp__srv__ns__tool":                                        {"srv", "ns__tool"},
		"Bash":                                                      {"", ""},
		"mcp__broken":                                               {"", ""},
		"mcp____tool":                                               {"", ""},
	} {
		call := claudeCall(name)
		if call.Name != name || call.Server != want[0] || call.Tool != want[1] {
			t.Errorf("%s: server %q tool %q, want %q %q", name, call.Server, call.Tool, want[0], want[1])
		}
	}
}
