package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

type changesStack struct {
	h   *Hub
	mux *http.ServeMux
}

func newChangesStack(t *testing.T) changesStack {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	h := newTestHub(t)
	mux := http.NewServeMux()
	h.Routes(mux)
	return changesStack{h: h, mux: mux}
}

// register adds a live peer of backend at a fresh folder, in session, and
// returns its peer id and folder.
func (s changesStack) register(t *testing.T, name string, backend proto.AgentType, session string) (string, string) {
	t.Helper()
	path, circle := t.TempDir(), "default"
	rec := postLifecycleJSON(t, s.mux, "/peers", RegisterPeerRequest{
		Name: name, Path: &path, Backend: backend, Circle: &circle, Metadata: map[string]any{"hook_session_id": session},
	})
	var peer RegisterResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &peer); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("register %s: %d %s", name, rec.Code, rec.Body.String())
	}
	return peer.PeerID, path
}

func (s changesStack) changes(t *testing.T) map[string]sessionChanges {
	t.Helper()
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/peers/changes", nil))
	var body struct {
		Changes map[string]sessionChanges `json:"changes"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Changes == nil {
		t.Fatalf("GET /peers/changes = %d %s", rec.Code, rec.Body.String())
	}
	return body.Changes
}

func appendLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
}

// A Claude agent's session counts what its edits changed, as their detail
// reads them: a patch's lines, a new file's, a subagent's swapped strings.
// A failed edit and another session in the same folder count nothing; what
// the agent writes next adds on, every line of it, past the detail's cap.
func TestSessionChangesCountAClaudeSessionsEdits(t *testing.T) {
	s := newChangesStack(t)
	id, path := s.register(t, "worker", proto.AgentClaudeCode, "s1")
	dir := service.ClaudeProjectDirs(path)[0]
	main := filepath.Join(dir, "s1.jsonl")
	writeLines(t, main,
		toolTurnLine("a1", "2026-12-08T10:00:00Z", `{"type":"tool_use","id":"e1","name":"Edit","input":{"file_path":"/w/a.go","old_string":"x := 1","new_string":"x := 2"}}`),
		resultLine("2026-12-08T10:00:01Z", "e1", false, "ok",
			`,"toolUseResult":{"filePath":"/w/a.go","structuredPatch":[{"oldStart":4,"newStart":4,"lines":[" func f() {","-\tx := 1","+\tx := 2"," }"]}]}`),
		toolTurnLine("a2", "2026-12-08T10:00:02Z", `{"type":"tool_use","id":"w1","name":"Write","input":{"file_path":"/w/b.go","content":"package b\n\nfunc B() {}\n"}}`),
		resultLine("2026-12-08T10:00:03Z", "w1", false, "File created", `,"toolUseResult":{"type":"create","filePath":"/w/b.go","content":"package b\n\nfunc B() {}\n","structuredPatch":[]}`),
		toolTurnLine("a3", "2026-12-08T10:00:04Z", `{"type":"tool_use","id":"bad","name":"Edit","input":{"file_path":"/w/z.go","old_string":"q","new_string":"r"}}`),
		resultLine("2026-12-08T10:00:05Z", "bad", true, "String to replace not found", ""),
		toolTurnLine("a4", "2026-12-08T10:00:06Z", `{"type":"tool_use","id":"b1","name":"Bash","input":{"command":"sed -i s/a/b/ a.go"}}`),
		resultLine("2026-12-08T10:00:07Z", "b1", false, "", ""),
	)
	writeLines(t, filepath.Join(dir, "s1", "subagents", "agent-aaa.jsonl"),
		`{"type":"assistant","isSidechain":true,"sessionId":"s1","uuid":"b1","timestamp":"2026-12-08T10:00:08Z","message":{"content":[{"type":"tool_use","id":"se","name":"Edit","input":{"file_path":"/w/c.go","old_string":"a","new_string":"b\nc"}}]}}`,
		`{"type":"user","isSidechain":true,"sessionId":"s1","timestamp":"2026-12-08T10:00:09Z","message":{"content":[{"type":"tool_result","tool_use_id":"se","content":"ok"}]}}`,
	)
	// Another agent's session in the same folder.
	writeLines(t, filepath.Join(dir, "s2.jsonl"),
		toolTurnLine("z1", "2026-12-08T10:00:00Z", `{"type":"tool_use","id":"o1","name":"Write","input":{"file_path":"/w/o.go","content":"x\n"}}`),
		resultLine("2026-12-08T10:00:01Z", "o1", false, "ok", `,"toolUseResult":{"type":"create","filePath":"/w/o.go","content":"x\n"}`),
	)

	want := sessionChanges{SessionID: "s1", Added: 6, Removed: 2, Files: 3}
	if got := s.changes(t)[id]; got != want {
		t.Fatalf("changes = %+v, want %+v", got, want)
	}

	// Later work adds on: a patch past the detail's 64 KiB cap counts whole.
	big := make([]string, 100)
	for i := range big {
		big[i] = `"+` + strings.Repeat("x", 1000) + `"`
	}
	appendLines(t, main,
		toolTurnLine("a5", "2026-12-08T10:01:00Z", `{"type":"tool_use","id":"e2","name":"Edit","input":{"file_path":"/w/a.go"}}`),
		resultLine("2026-12-08T10:01:01Z", "e2", false, "ok", `,"toolUseResult":{"filePath":"/w/a.go","structuredPatch":[{"oldStart":1,"newStart":1,"lines":[`+strings.Join(big, ",")+`]}]}`),
	)
	want = sessionChanges{SessionID: "s1", Added: 106, Removed: 2, Files: 3}
	if got := s.changes(t)[id]; got != want {
		t.Fatalf("after more work = %+v, want %+v", got, want)
	}
}

// A Codex agent's session counts its completed patches and its subagent
// threads' patches; a failed patch counts nothing.
func TestSessionChangesCountACodexSessionAndItsThreads(t *testing.T) {
	s := newChangesStack(t)
	id, path := s.register(t, "coder", proto.AgentCodex, "parent")
	home, _ := os.UserHomeDir()
	day := filepath.Join(home, ".codex", "sessions", "2026", "12", "08")
	writeLines(t, filepath.Join(day, "rollout-2026-12-08T10-00-00-parent.jsonl"),
		`{"type":"session_meta","payload":{"id":"parent","cwd":"`+path+`"}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","turn_id":"T1","item":{"type":"FileChange","id":"x1","status":"completed","changes":{"/w/b.go":{"type":"add","content":"package b\n"},"/w/a.go":{"type":"update","unified_diff":"--- a/w/a.go\n+++ b/w/a.go\n@@ -2,2 +2,2 @@\n a\n-b\n+c\n"}}}}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","turn_id":"T1","item":{"type":"FileChange","id":"x2","status":"failed","changes":{"/w/z.go":{"type":"update","unified_diff":"@@ -1 +1 @@\n-q\n+r\n"}}}}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","turn_id":"T1","item":{"type":"SubAgentActivity","id":"sa","kind":"started","agent_path":"/root/fix","agent_thread_id":"child"}}}`,
	)
	writeLines(t, filepath.Join(day, "rollout-2026-12-08T10-01-00-child.jsonl"),
		`{"type":"session_meta","payload":{"id":"child","cwd":"`+path+`"}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","turn_id":"T2","item":{"type":"FileChange","id":"c1","status":"completed","changes":{"/w/a.go":{"type":"update","unified_diff":"@@ -9 +9,2 @@\n-old\n+new\n+more\n"}}}}}`,
	)
	want := sessionChanges{SessionID: "parent", Added: 4, Removed: 2, Files: 2}
	if got := s.changes(t)[id]; got != want {
		t.Fatalf("changes = %+v, want %+v", got, want)
	}
}

// GET /peers/changes is the map even when a peer is named "changes": the
// literal route wins over /peers/{name}. A runtime without local history
// and a session not known yet are left out.
func TestSessionChangesRouteWinsOverAPeerNamedChanges(t *testing.T) {
	s := newChangesStack(t)
	// A peer that chose its own name, as spawned peers do.
	path, display := t.TempDir(), proto.DisplayName("changes")
	id, assigned, err := s.h.reg.AllocateAndRegister(context.Background(), peer.AllocateParams{
		Circle: "default", Backend: proto.AgentClaudeCode, Role: proto.RoleAgent, Path: &path,
		PreferredDisplayName: &display, Metadata: map[string]any{"hook_session_id": "s9"},
	})
	if err != nil || assigned != "changes" {
		t.Fatalf("register: %q %v, want a peer named changes", assigned, err)
	}
	named := string(id)
	unknown, _ := s.register(t, "fresh", proto.AgentClaudeCode, "")
	other, _ := s.register(t, "chat", proto.AgentOpenCode, "o1")
	changes := s.changes(t)
	if got, ok := changes[named]; !ok || got != (sessionChanges{SessionID: "s9"}) {
		t.Fatalf("the peer named changes = %+v (%v), want its empty session", got, ok)
	}
	for _, id := range []string{unknown, other} {
		if got, ok := changes[id]; ok {
			t.Fatalf("%s = %+v, want left out", id, got)
		}
	}
}

// editLines is one Claude edit, used then recorded, that adds n lines.
func editLines(id string, n int) []string {
	added := make([]string, n)
	for i := range added {
		added[i] = `"+line"`
	}
	return []string{
		toolTurnLine("a-"+id, "2026-12-08T10:00:00Z", `{"type":"tool_use","id":"`+id+`","name":"Edit","input":{"file_path":"/w/a.go"}}`),
		resultLine("2026-12-08T10:00:01Z", id, false, "ok", `,"toolUseResult":{"filePath":"/w/a.go","structuredPatch":[{"oldStart":1,"newStart":1,"lines":[`+strings.Join(added, ",")+`]}]}`),
	}
}

func tallied(t *testing.T, path string) int {
	t.Helper()
	tally, ok := sessionEdits.read(path, "claude-code")
	if !ok {
		t.Fatalf("no tally for %s", path)
	}
	return tally.added
}

// A transcript replaced by another file, or cut short and written again,
// even past where it was read, is counted afresh: never the old total plus
// the new lines.
func TestSessionChangesRecountARewrittenTranscript(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s1.jsonl")
	writeLines(t, path, append(editLines("e1", 5), editLines("e2", 5)...)...)
	if got := tallied(t, path); got != 10 {
		t.Fatalf("first read = %d, want 10", got)
	}

	// Replaced: a new file at the same path, with fewer edits.
	next := filepath.Join(dir, "next.jsonl")
	writeLines(t, next, editLines("r1", 3)...)
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
	if got := tallied(t, path); got != 3 {
		t.Fatalf("after replacing = %d, want 3", got)
	}

	// Cut short in place, then written past the old end.
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	appendLines(t, path, append(editLines("t1", 2), editLines("t2", 40)...)...)
	if got := tallied(t, path); got != 42 {
		t.Fatalf("after truncating and appending = %d, want 42", got)
	}
}

// A line still being written waits: read once it ends, counted once.
func TestSessionChangesWaitForAWholeLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	lines := editLines("e1", 4)
	result := lines[1]
	if err := os.WriteFile(path, []byte(lines[0]+"\n"+result[:len(result)/2]), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := tallied(t, path); got != 0 {
		t.Fatalf("with half a result = %d, want 0", got)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(result[len(result)/2:] + "\n"); err != nil {
		t.Fatal(err)
	}
	file.Close()
	if got := tallied(t, path); got != 4 {
		t.Fatalf("once the line ends = %d, want 4", got)
	}
	if got := tallied(t, path); got != 4 {
		t.Fatalf("read again = %d, want 4, counted once", got)
	}
}
