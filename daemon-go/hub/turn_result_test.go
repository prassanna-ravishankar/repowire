package hub

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/repowire/repowire/daemon-go/service/conversation"
)

// A test run is read from the command and its exit code; passed is known
// only when that exit code is the runner's own.
func TestTestRunKnowsPassedOnlyFromItsOwnExit(t *testing.T) {
	yes, no := "true", "false"
	cases := []struct {
		command string
		exit    *int
		run     string // "" when it ran no tests
		passed  string // "true", "false" or "null"
	}{
		{"go test ./...", code(0), "go test ./...", yes},
		{"go test ./...", code(1), "go test ./...", no},
		{"cd daemon-go && FOO=1 go test -race ./...", code(0), "go test -race ./...", yes},
		{"cd daemon-go && FOO=1 go test -race ./...", code(2), "go test -race ./...", no},
		// A pipe hides the runner's exit code, failing or not.
		{"go test ./... | tail -20", code(0), "go test ./...", "null"},
		{"go test ./... | tail -20", code(1), "go test ./...", "null"},
		{"go test ./... | tee out.txt", code(0), "go test ./...", "null"},
		// Unless pipefail is set earlier in the same command.
		{"set -o pipefail; go test ./... | tail -20", code(1), "go test ./...", no},
		{"set -o pipefail; go test ./... | tail -20", code(0), "go test ./...", yes},
		{"set -euo pipefail\ngo test ./... | tee out.txt", code(1), "go test ./...", no},
		// A later step's exit code is the command's.
		{"go test ./...; echo done", code(0), "go test ./...", "null"},
		{"go test ./... || true", code(0), "go test ./...", "null"},
		// Exit 0 through an && chain: every step ran and passed.
		{"go test ./... && make lint", code(0), "go test ./...", yes},
		{"go test ./... && make lint", code(1), "go test ./...", "null"},
		// A passing build before || skips the tests.
		{"make build || go test ./...", code(0), "go test ./...", "null"},
		{"go test ./... &", code(0), "go test ./...", "null"},
		{"go test ./...", nil, "go test ./...", "null"},
		// The last run wins.
		{"go test ./a/... && go test ./b/...", code(0), "go test ./b/...", yes},
		// Prefixes before the runner.
		{"timeout 300 go test ./...", code(0), "go test ./...", yes},
		{"time env CGO_ENABLED=0 go test ./...", code(0), "go test ./...", yes},
		{"timeout -s KILL 5m uv run pytest -q", code(1), "uv run pytest -q", no},
		{"python -m pytest tests", code(0), "python -m pytest tests", yes},
		{"npx vitest run", code(0), "npx vitest run", yes},
		{"xcodebuild -project R.xcodeproj -scheme R test", code(65), "xcodebuild -project R.xcodeproj -scheme R test", no},
		// A redirection's & is not a background: the verdict stays, and the
		// command reads without it.
		{"go test ./... 2>&1", code(1), "go test ./...", no},
		{"go test ./... >&2", code(0), "go test ./...", yes},
		{"go test ./... &> out.txt", code(0), "go test ./...", yes},
		{"go test ./... > out.txt 2>&1", code(0), "go test ./...", yes},
		{"set -o pipefail; go test ./... 2>&1 | tail -5", code(1), "go test ./...", no},
		// |& is a pipe.
		{"go test ./... |& tail -5", code(1), "go test ./...", "null"},
		{"set -o pipefail; go test ./... |& tail -5", code(1), "go test ./...", no},
		// +o clears pipefail.
		{"set +o pipefail; go test ./... | tail -5", code(1), "go test ./...", "null"},
		// Not test runs.
		{"xcodebuild build", code(0), "", ""},
		{"go test -c ./hub", code(0), "", ""},
		{"go test -list . ./hub", code(0), "", ""},
		{"grep 'go test|x' notes.md", code(0), "", ""},
		{`echo "go test; ok"`, code(0), "", ""},
		{"go build ./... && go vet ./...", code(0), "", ""},
	}
	for _, c := range cases {
		run, ran, passed := testRun(c.command, c.exit)
		if c.run == "" {
			if ran {
				t.Errorf("%q read as a test run %q", c.command, run)
			}
			continue
		}
		got := "null"
		if passed != nil {
			got = fmt.Sprint(*passed)
		}
		if !ran || run != c.run || got != c.passed {
			t.Errorf("%q exit %v = %q %v %s, want %q %s", c.command, deref(c.exit), run, ran, got, c.run, c.passed)
		}
	}
}

func code(n int) *int { return &n }

func deref(n *int) any {
	if n == nil {
		return nil
	}
	return *n
}

// A Bash call run in the background returns at once, before its command
// finishes: it ran tests, with no verdict, whatever its result says.
func TestABackgroundTestRunHasNoVerdict(t *testing.T) {
	for name, entry := range map[string]map[string]any{
		"run_in_background": {},
		"backgroundTaskId":  {"toolUseResult": map[string]any{"backgroundTaskId": "bg-1"}},
	} {
		input := map[string]any{"command": "go test ./..."}
		if name == "run_in_background" {
			input["run_in_background"] = true
		}
		item := map[string]any{"type": "tool_result", "content": "Command running in background with ID: bg-1"}
		o := claudeOutcome("Bash", input, item, entry)
		if run, ran, passed := testRun(o.command, o.exit); !ran || run != "go test ./..." || passed != nil {
			t.Fatalf("%s: %q %v %v, want a run with no verdict", name, run, ran, passed)
		}
	}
}

// The PR is the one `gh pr create` printed; another command's URL is not
// the turn's.
func TestTheTurnsPRIsTheOneItCreated(t *testing.T) {
	made := commandOutcome("cd repo && gh pr create --title x --body-file b.md", code(0), "Creating pull request\nhttps://github.com/o/r/pull/1072\n")
	viewed := commandOutcome("gh pr view 1059", code(0), "title: x\nurl: https://github.com/o/r/pull/1059\n")
	if made.pr != "https://github.com/o/r/pull/1072" || viewed.pr != "" {
		t.Fatalf("created %q, viewed %q", made.pr, viewed.pr)
	}
}

// A finished Claude turn's card sums its succeeded edits, its subagent's
// included, its last test run and the PR it opened; a running turn and a
// turn that only read have none.
func TestAClaudeTurnsResult(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s1.jsonl")
	writeLines(t, path,
		`{"type":"user","sessionId":"s1","timestamp":"2026-12-08T10:00:00Z","message":{"content":"fix it"}}`,
		toolTurnLine("a1", "2026-12-08T10:00:01Z", `{"type":"tool_use","id":"e1","name":"Edit","input":{"file_path":"/w/a.go","old_string":"x := 1","new_string":"x := 2"}}`),
		resultLine("2026-12-08T10:00:02Z", "e1", false, "ok", `,"toolUseResult":{"filePath":"/w/a.go","structuredPatch":[{"oldStart":4,"newStart":4,"lines":[" func f() {","-\tx := 1","+\tx := 2"," }"]}]}`),
		toolTurnLine("a1", "2026-12-08T10:00:03Z", `{"type":"tool_use","id":"bad","name":"Edit","input":{"file_path":"/w/z.go","old_string":"q","new_string":"r"}}`),
		resultLine("2026-12-08T10:00:04Z", "bad", true, "String to replace not found", ""),
		toolTurnLine("a1", "2026-12-08T10:00:05Z", `{"type":"tool_use","id":"t-agent","name":"Agent","input":{"description":"docs"}}`),
		resultLine("2026-12-08T10:00:09Z", "t-agent", false, "done", `,"toolUseResult":{"agentId":"aaa"}`),
		toolTurnLine("a1", "2026-12-08T10:00:10Z", `{"type":"tool_use","id":"b1","name":"Bash","input":{"command":"go test ./... | tail -5"}}`),
		resultLine("2026-12-08T10:00:20Z", "b1", false, "ok", `,"toolUseResult":{"stdout":"ok\n","stderr":""}`),
		toolTurnLine("a1", "2026-12-08T10:00:21Z", `{"type":"tool_use","id":"b2","name":"Bash","input":{"command":"cd daemon-go && go test -race ./..."}}`),
		resultLine("2026-12-08T10:00:40Z", "b2", true, `Exit code 1\nFAIL hub`, ""),
		toolTurnLine("a1", "2026-12-08T10:00:41Z", `{"type":"tool_use","id":"b3","name":"Bash","input":{"command":"gh pr create --title x --body-file b.md"}}`),
		resultLine("2026-12-08T10:00:43Z", "b3", false, "ok", `,"toolUseResult":{"stdout":"https://github.com/o/r/pull/1072\n","stderr":""}`),
		`{"type":"assistant","sessionId":"s1","uuid":"a2","timestamp":"2026-12-08T10:00:44Z","message":{"content":[{"type":"text","text":"Done, tests fail on main too."}]}}`,
		`{"type":"user","sessionId":"s1","timestamp":"2026-12-08T10:01:00Z","message":{"content":"thanks, now look around"}}`,
		toolTurnLine("a3", "2026-12-08T10:01:01Z", `{"type":"tool_use","id":"r1","name":"Read","input":{"file_path":"/w/a.go"}}`),
		resultLine("2026-12-08T10:01:02Z", "r1", false, "package a", ""),
		`{"type":"assistant","sessionId":"s1","uuid":"a4","timestamp":"2026-12-08T10:01:03Z","message":{"content":[{"type":"text","text":"Looked."}]}}`,
		`{"type":"user","sessionId":"s1","timestamp":"2026-12-08T10:02:00Z","message":{"content":"and edit"}}`,
		toolTurnLine("a5", "2026-12-08T10:02:01Z", `{"type":"tool_use","id":"w-run","name":"Write","input":{"file_path":"/w/n.go","content":"x\n"}}`),
	)
	writeLines(t, filepath.Join(dir, "s1", "subagents", "agent-aaa.jsonl"),
		`{"type":"assistant","isSidechain":true,"sessionId":"s1","uuid":"b1","timestamp":"2026-12-08T10:00:06Z","message":{"content":[{"type":"tool_use","id":"se","name":"Write","input":{"file_path":"/w/docs.md","content":"one\ntwo\n"}}]}}`,
		`{"type":"user","isSidechain":true,"sessionId":"s1","timestamp":"2026-12-08T10:00:07Z","message":{"content":[{"type":"tool_result","tool_use_id":"se","content":"ok"}]},"toolUseResult":{"type":"create","filePath":"/w/docs.md","content":"one\ntwo\n"}}`,
	)
	writeJSONFile(t, filepath.Join(dir, "s1", "subagents", "agent-aaa.meta.json"), map[string]any{"agentType": "general", "description": "docs", "toolUseId": "t-agent", "finished": true})

	turns := agentTurns(claudeHistories.turns(path), true)
	if len(turns) != 3 {
		t.Fatalf("turns = %d, want 3", len(turns))
	}
	got := turns[0].summary().Result
	pass := false
	want := &conversation.TurnResult{
		Changes: &conversation.TurnChanges{Added: 3, Removed: 1, Files: 2},
		Tests:   &conversation.TurnTests{Command: "go test -race ./...", Passed: &pass},
		PR:      "https://github.com/o/r/pull/1072",
	}
	if a, b := asJSON(t, got), asJSON(t, want); a != b {
		t.Fatalf("result = %s\nwant %s", a, b)
	}
	if r := turns[1].summary().Result; r != nil {
		t.Fatalf("a turn that only read = %s, want none", asJSON(t, r))
	}
	if r := turns[2].summary().Result; r != nil {
		t.Fatalf("a running turn = %s, want none", asJSON(t, r))
	}
}

// A finished Codex turn's card reads its completed patches and its
// command, unwrapped from the shell that ran it.
func TestACodexTurnsResult(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-2026-12-08T10-00-00-s1.jsonl")
	writeLines(t, path,
		`{"type":"session_meta","payload":{"id":"s1","cwd":"/r"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":"fix"}}`,
		`{"type":"turn_context","payload":{"turn_id":"T1"}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","turn_id":"T1","started_at_ms":1796551200000,"completed_at_ms":1796551201000,"item":{"type":"FileChange","id":"x1","status":"completed","changes":{"/w/a.go":{"type":"update","unified_diff":"@@ -2,2 +2,2 @@\n a\n-b\n+c\n+d\n"}}}}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","turn_id":"T1","started_at_ms":1796551202000,"completed_at_ms":1796551203000,"item":{"type":"FileChange","id":"x2","status":"failed","changes":{"/w/z.go":{"type":"update","unified_diff":"@@ -1 +1 @@\n-q\n+r\n"}}}}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","turn_id":"T1","started_at_ms":1796551204000,"completed_at_ms":1796551209000,"item":{"type":"CommandExecution","id":"x3","command":["/bin/zsh","-lc","cd hub && go test ./..."],"status":"completed","aggregated_output":"ok\n","exit_code":0}}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":"Fixed; tests pass."}}`,
	)
	turns := agentTurns(parseCodexHistory(path), false)
	if len(turns) != 1 {
		t.Fatalf("turns = %d, want 1", len(turns))
	}
	pass := true
	want := &conversation.TurnResult{
		Changes: &conversation.TurnChanges{Added: 2, Removed: 1, Files: 1},
		Tests:   &conversation.TurnTests{Command: "go test ./...", Passed: &pass},
	}
	if a, b := asJSON(t, turns[0].summary().Result), asJSON(t, want); a != b {
		t.Fatalf("result = %s\nwant %s", a, b)
	}
}

func asJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func writeJSONFile(t *testing.T, path string, value any) {
	t.Helper()
	raw, _ := json.Marshal(value)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}
