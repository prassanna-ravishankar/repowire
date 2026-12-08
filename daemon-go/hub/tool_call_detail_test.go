package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

func claudeDetail(t *testing.T, id string, lines ...string) *toolCallDetail {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	writeLines(t, path, lines...)
	return claudeToolCallDetail(path, id)
}

// An edit reads as the patch Claude Code recorded, hunk by hunk.
func TestClaudeEditReadsAsItsPatch(t *testing.T) {
	d := claudeDetail(t, "e1",
		toolTurnLine("a1", "2026-12-08T10:00:00Z", `{"type":"tool_use","id":"e1","name":"Edit","input":{"file_path":"/w/a.go","old_string":"x := 1","new_string":"x := 2"}}`),
		resultLine("2026-12-08T10:00:01Z", "e1", false, "The file /w/a.go has been updated successfully.",
			`,"toolUseResult":{"filePath":"/w/a.go","structuredPatch":[{"oldStart":4,"oldLines":3,"newStart":4,"newLines":3,"lines":[" func f() {","-\tx := 1","+\tx := 2"," }"]}]}`),
	)
	if d == nil || d.Kind != "edit" || d.Status != toolDone || d.Edit == nil {
		t.Fatalf("detail = %+v", d)
	}
	file := d.Edit.Files[0]
	if file.Path != "/w/a.go" || file.Change != "update" || len(file.Hunks) != 1 || file.Hunks[0].OldStart != 4 ||
		strings.Join(file.Hunks[0].Lines, "|") != " func f() {|-\tx := 1|+\tx := 2| }" || d.Edit.Truncated {
		t.Fatalf("edit = %+v", d.Edit)
	}
	if !strings.Contains(d.Input, `"old_string":"x := 1"`) {
		t.Fatalf("input = %q, want the whole input", d.Input)
	}
}

// A new file reads as its content added; an edit with no recorded patch as
// the strings it swapped.
func TestClaudeEditWithoutPatchReadsFromItsInput(t *testing.T) {
	created := claudeDetail(t, "w1",
		toolTurnLine("a1", "2026-12-08T10:00:00Z", `{"type":"tool_use","id":"w1","name":"Write","input":{"file_path":"/w/b.go","content":"package b\n\nfunc B() {}\n"}}`),
		resultLine("2026-12-08T10:00:01Z", "w1", false, "File created", `,"toolUseResult":{"type":"create","filePath":"/w/b.go","content":"package b\n\nfunc B() {}\n","structuredPatch":[]}`),
	)
	if f := created.Edit.Files[0]; f.Change != "create" || strings.Join(f.Hunks[0].Lines, "|") != "+package b|+|+func B() {}" {
		t.Fatalf("created = %+v", created.Edit)
	}
	swapped := claudeDetail(t, "e2",
		toolTurnLine("a1", "2026-12-08T10:00:00Z", `{"type":"tool_use","id":"e2","name":"Edit","input":{"file_path":"/w/a.go","old_string":"a","new_string":"b\nc"}}`),
		resultLine("2026-12-08T10:00:01Z", "e2", false, "ok", ""),
	)
	if f := swapped.Edit.Files[0]; f.Path != "/w/a.go" || strings.Join(f.Hunks[0].Lines, "|") != "-a|+b|+c" {
		t.Fatalf("swapped = %+v", swapped.Edit)
	}
}

// A command reads with its output and exit status: 0 when it passed, the
// code its result names when it failed, none when it was interrupted.
func TestClaudeBashCarriesOutputAndExitStatus(t *testing.T) {
	passed := claudeDetail(t, "b1",
		toolTurnLine("a1", "2026-12-08T10:00:00Z", `{"type":"tool_use","id":"b1","name":"Bash","input":{"command":"go test ./..."}}`),
		resultLine("2026-12-08T10:00:01Z", "b1", false, "ok hub", `,"toolUseResult":{"stdout":"ok hub\n","stderr":"warn\n","interrupted":false}`),
	)
	if b := passed.Bash; passed.Kind != "bash" || b.Command != "go test ./..." || b.Output != "ok hub\nwarn" || b.ExitCode == nil || *b.ExitCode != 0 {
		t.Fatalf("passed = %+v %+v", passed, passed.Bash)
	}
	failed := claudeDetail(t, "b2",
		toolTurnLine("a1", "2026-12-08T10:00:00Z", `{"type":"tool_use","id":"b2","name":"Bash","input":{"command":"go vet"}}`),
		resultLine("2026-12-08T10:00:01Z", "b2", true, "Exit code 2\\nvet: bad", `,"toolUseResult":"Error: Exit code 2\nvet: bad"`),
	)
	if b := failed.Bash; failed.Status != toolFailed || failed.Error != "Exit code 2" || b.Output != "vet: bad" || b.ExitCode == nil || *b.ExitCode != 2 {
		t.Fatalf("failed = %+v %+v", failed, failed.Bash)
	}
	interrupted := claudeDetail(t, "b3",
		toolTurnLine("a1", "2026-12-08T10:00:00Z", `{"type":"tool_use","id":"b3","name":"Bash","input":{"command":"sleep 9"}}`),
		resultLine("2026-12-08T10:00:01Z", "b3", false, "", `,"toolUseResult":{"stdout":"","stderr":"","interrupted":true}`),
	)
	if interrupted.Bash.ExitCode != nil {
		t.Fatalf("interrupted exit = %v, want none", *interrupted.Bash.ExitCode)
	}
	running := claudeDetail(t, "b4", toolTurnLine("a1", "2026-12-08T10:00:00Z", `{"type":"tool_use","id":"b4","name":"Bash","input":{"command":"make"}}`))
	if running.Status != toolRunning || running.Bash.ExitCode != nil || running.Bash.Command != "make" {
		t.Fatalf("running = %+v %+v", running, running.Bash)
	}
}

// A search reads as its hits: lines with their numbers in content mode,
// files otherwise.
func TestClaudeSearchReadsAsHits(t *testing.T) {
	lines := claudeDetail(t, "g1",
		toolTurnLine("a1", "2026-12-08T10:00:00Z", `{"type":"tool_use","id":"g1","name":"Grep","input":{"pattern":"func B","output_mode":"content"}}`),
		resultLine("2026-12-08T10:00:01Z", "g1", false, "b.go:3:func B() {}", `,"toolUseResult":{"mode":"content","content":"b.go:3:func B() {}\nc/d.go:10:func Bee() {}","numLines":2}`),
	)
	if s := lines.Search; lines.Kind != "search" || s.Pattern != "func B" || len(s.Hits) != 2 || s.Hits[1].Path != "c/d.go" || *s.Hits[1].Line != 10 || s.Hits[1].Text != "func Bee() {}" {
		t.Fatalf("lines = %+v", lines.Search)
	}
	files := claudeDetail(t, "g2",
		toolTurnLine("a1", "2026-12-08T10:00:00Z", `{"type":"tool_use","id":"g2","name":"Glob","input":{"pattern":"**/*.go"}}`),
		resultLine("2026-12-08T10:00:01Z", "g2", false, "a.go\\nb.go", `,"toolUseResult":{"filenames":["a.go","b.go"],"numFiles":2}`),
	)
	if s := files.Search; len(s.Hits) != 2 || s.Hits[0].Path != "a.go" || s.Hits[0].Line != nil {
		t.Fatalf("files = %+v", files.Search)
	}
}

// Any other tool reads as its result's text, capped.
func TestOtherToolReadsAsItsResultCapped(t *testing.T) {
	long := strings.Repeat("é", toolDetailOutputLimit)
	d := claudeDetail(t, "m1",
		toolTurnLine("a1", "2026-12-08T10:00:00Z", `{"type":"tool_use","id":"m1","name":"mcp__repowire__list_peers","input":{}}`),
		resultLine("2026-12-08T10:00:01Z", "m1", false, long, ""),
	)
	if d.Kind != "other" || d.Server != "repowire" || d.Tool != "list_peers" || !d.Result.Truncated || len(d.Result.Text) > toolDetailOutputLimit || !strings.HasSuffix(d.Result.Text, "é") {
		t.Fatalf("detail = %+v, %d bytes", d, len(d.Result.Text))
	}
	refused := claudeDetail(t, "e9",
		toolTurnLine("a1", "2026-12-08T10:00:00Z", `{"type":"tool_use","id":"e9","name":"Edit","input":{"file_path":"/w/a.go"}}`),
		resultLine("2026-12-08T10:00:01Z", "e9", true, "String to replace not found.\\nold_string: x", ""),
	)
	if refused.Status != toolFailed || refused.Edit != nil || refused.Result == nil || refused.Result.Text != "String to replace not found.\nold_string: x" {
		t.Fatalf("refused = %+v %+v", refused, refused.Result)
	}
	if claudeDetail(t, "absent", toolTurnLine("a1", "2026-12-08T10:00:00Z", `{"type":"tool_use","id":"m1","name":"Read","input":{}}`)) != nil {
		t.Fatal("an id not in the transcript read as a call")
	}
}

// A Codex command reads with its output and exit code; a patch as its
// unified diff, file by file.
func TestCodexCallsReadAsCommandAndPatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	writeLines(t, path,
		`{"type":"event_msg","payload":{"type":"item_completed","turn_id":"T1","started_at_ms":1796551200000,"completed_at_ms":1796551201000,"item":{"type":"CommandExecution","id":"x1","command":["/bin/zsh","-lc","go test"],"status":"failed","aggregated_output":"FAIL hub\n","exit_code":1}}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","turn_id":"T1","item":{"type":"FileChange","id":"x2","status":"completed","changes":{"/w/b.go":{"type":"add","content":"package b\n"},"/w/a.go":{"type":"update","unified_diff":"@@ -2,2 +2,2 @@\n a\n-b\n+c\n"}}}}}`,
	)
	command := codexToolCallDetail(path, "x1")
	if b := command.Bash; command.Kind != "bash" || command.Status != toolFailed || b.Command != "go test" || b.Output != "FAIL hub" || *b.ExitCode != 1 {
		t.Fatalf("command = %+v %+v", command, command.Bash)
	}
	patch := codexToolCallDetail(path, "x2")
	files := patch.Edit.Files
	if patch.Kind != "edit" || len(files) != 2 || files[0].Path != "/w/a.go" || files[0].Hunks[0].NewStart != 2 ||
		strings.Join(files[0].Hunks[0].Lines, "|") != " a|-b|+c" || files[1].Change != "create" || files[1].Hunks[0].Lines[0] != "+package b" {
		t.Fatalf("patch = %+v", patch.Edit)
	}
}

// An edit's diff is capped by whole lines, and says so.
func TestEditDiffIsCappedByWholeLines(t *testing.T) {
	big := strings.Repeat("x", 1000)
	var lines []string
	for range 100 {
		lines = append(lines, `"+`+big+`"`)
	}
	d := claudeDetail(t, "e1",
		toolTurnLine("a1", "2026-12-08T10:00:00Z", `{"type":"tool_use","id":"e1","name":"Edit","input":{"file_path":"/w/a.go"}}`),
		resultLine("2026-12-08T10:00:01Z", "e1", false, "ok", `,"toolUseResult":{"structuredPatch":[{"oldStart":1,"newStart":1,"lines":[`+strings.Join(lines, ",")+`]}]}`),
	)
	kept := d.Edit.Files[0].Hunks[0].Lines
	if !d.Edit.Truncated || len(kept) == 0 || len(kept) >= 100 || len(kept[0]) != 1001 {
		t.Fatalf("kept %d lines, truncated %v", len(kept), d.Edit.Truncated)
	}
}

// The route reads a call from the peer's own session, a subagent's call
// included, and is a 404 for an id the peer's history does not hold.
func TestPeerToolCallRoute(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	h := newTestHub(t)
	mux := http.NewServeMux()
	h.Routes(mux)
	path, circle := t.TempDir(), "default"
	rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{Name: "worker", Path: &path, Backend: proto.AgentClaudeCode, Circle: &circle, Metadata: map[string]any{"hook_session_id": "s1"}})
	var peer RegisterResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &peer); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("register: %d %s", rec.Code, rec.Body.String())
	}
	dirs := service.ClaudeProjectDirs(path)
	if len(dirs) == 0 {
		t.Fatal("no Claude project dir for the peer's path")
	}
	main := filepath.Join(dirs[0], "s1.jsonl")
	writeLines(t, main,
		`{"type":"user","sessionId":"s1","timestamp":"2026-12-08T10:00:00Z","message":{"content":"go"}}`,
		toolTurnLine("a1", "2026-12-08T10:00:01Z", `{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}},{"type":"tool_use","id":"t-agent","name":"Agent","input":{}}`),
		resultLine("2026-12-08T10:00:02Z", "t1", false, "a.go", `,"toolUseResult":{"stdout":"a.go\n","stderr":""}`),
	)
	writeLines(t, filepath.Join(dirs[0], "s1", "subagents", "agent-aaa.jsonl"),
		`{"type":"assistant","isSidechain":true,"sessionId":"s1","uuid":"b1","timestamp":"2026-12-08T10:00:03Z","message":{"content":[{"type":"tool_use","id":"s-read","name":"Read","input":{"file_path":"a.go"}}]}}`,
		`{"type":"user","isSidechain":true,"sessionId":"s1","timestamp":"2026-12-08T10:00:04Z","message":{"content":[{"type":"tool_result","tool_use_id":"s-read","content":"package a"}]}}`,
	)
	// Another session in the same folder is another agent's work.
	writeLines(t, filepath.Join(dirs[0], "s2.jsonl"),
		`{"type":"user","sessionId":"s2","timestamp":"2026-12-08T10:00:00Z","message":{"content":"clean up"}}`,
		strings.Replace(toolTurnLine("z1", "2026-12-08T10:00:01Z", `{"type":"tool_use","id":"other","name":"Bash","input":{"command":"rm"}}`), `"sessionId":"s1"`, `"sessionId":"s2"`, 1))
	read := func(id string) (toolCallDetail, int) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/peers/"+peer.PeerID+"/tool-calls/"+id+"?session_id=s1", nil))
		var d toolCallDetail
		_ = json.Unmarshal(rec.Body.Bytes(), &d)
		return d, rec.Code
	}
	if d, code := read("t1"); code != http.StatusOK || d.Kind != "bash" || d.Bash.Output != "a.go" {
		t.Fatalf("t1 = %d %+v", code, d)
	}
	if d, code := read("s-read"); code != http.StatusOK || d.Result == nil || d.Result.Text != "package a" {
		t.Fatalf("subagent call = %d %+v", code, d)
	}
	for _, id := range []string{"other", "nope"} {
		if _, code := read(id); code != http.StatusNotFound {
			t.Fatalf("%s = %d, want 404", id, code)
		}
	}
	// session_id names only this peer's sessions: s2, another agent's in the
	// same folder, is a 404 on every history route, not its transcript.
	for _, route := range []string{"tool-calls/other", "timeline", "timeline/search?q=rm", "transcript"} {
		sep := "?"
		if strings.Contains(route, "?") {
			sep = "&"
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/peers/"+peer.PeerID+"/"+route+sep+"session_id=s2", nil))
		if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "rm") {
			t.Fatalf("%s with session_id=s2 = %d %s", route, rec.Code, rec.Body.String())
		}
	}
}
