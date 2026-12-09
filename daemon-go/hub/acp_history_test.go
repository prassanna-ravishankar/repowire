package hub

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

func TestLineHunksAreAUnifiedDiffWithContext(t *testing.T) {
	join := func(h toolHunk) string { return strings.Join(h.Lines, "|") }
	one := lineHunks("one\ntwo\nthree\nfour\n", "one\n2\nthree\nfour\n")
	if len(one) != 1 || one[0].OldStart != 1 || one[0].NewStart != 1 || join(one[0]) != " one|-two|+2| three| four" {
		t.Fatalf("one change: %+v", one)
	}
	var old, next []string
	for i := range 30 {
		old = append(old, "l"+string(rune('a'+i%26))+string(rune('0'+i/26)))
	}
	next = append(next, old...)
	next[2], next[25] = "X", "Y"
	two := lineHunks(strings.Join(old, "\n"), strings.Join(next, "\n"))
	if len(two) != 2 || two[1].OldStart != 23 || two[1].NewStart != 23 || len(two[0].Lines) != 2+1+1+3 {
		t.Fatalf("two far changes: %+v", two)
	}
	created := lineHunks("", "a\nb\n")
	if len(created) != 1 || created[0].OldStart != 0 || join(created[0]) != "+a|+b" {
		t.Fatalf("create: %+v", created)
	}
	if same := lineHunks("a\nb\n", "a\nb\n"); len(same) != 0 {
		t.Fatalf("no change: %+v", same)
	}
	near := append([]string(nil), old...)
	near[10], near[15] = "X", "Y" // context meets: one hunk
	if merged := lineHunks(strings.Join(old, "\n"), strings.Join(near, "\n")); len(merged) != 1 || merged[0].OldStart != 8 {
		t.Fatalf("two near changes: %+v", merged)
	}
	inserted := lineHunks("a\nb\nc\n", "a\nb\nnew\nc\n")
	if len(inserted) != 1 || join(inserted[0]) != " a| b|+new| c" {
		t.Fatalf("insert: %+v", inserted)
	}
}

// writeACPTranscript writes a transcript as the plug does, with the update
// shapes agy sends for a read, an edit and a command.
func writeACPTranscript(t *testing.T, path string) {
	t.Helper()
	writeLines(t, path,
		`{"type":"prompt","ts":"2026-12-09T10:00:00Z","session_id":"s1","turn_id":"T1","kind":"delivery","text":"<peer-message from=\"@orchestrator\" to=\"@w\" type=\"notify\">\nfix it\n</peer-message>","message_id":"msg-1"}`,
		`{"type":"update","ts":"2026-12-09T10:00:01Z","session_id":"s1","turn_id":"T1","update":{"sessionUpdate":"tool_call","toolCallId":"r1","name":"read_file","kind":"read","title":"File notes.txt","status":"in_progress","rawInput":{"Path":"/w/notes.txt"}}}`,
		`{"type":"update","ts":"2026-12-09T10:00:02Z","session_id":"s1","turn_id":"T1","update":{"sessionUpdate":"tool_call_update","toolCallId":"r1","status":"completed","rawOutput":"1: one","content":[{"type":"content","content":{"type":"text","text":"1: one\n2: two"}}]}}`,
		`{"type":"update","ts":"2026-12-09T10:00:03Z","session_id":"s1","turn_id":"T1","update":{"sessionUpdate":"tool_call","toolCallId":"e1","name":"edit_file","kind":"edit","title":"File notes.txt","status":"in_progress","rawInput":{"Path":"/w/notes.txt","Target":"two","Replacement":"2"}}}`,
		`{"type":"update","ts":"2026-12-09T10:00:04Z","session_id":"s1","turn_id":"T1","update":{"sessionUpdate":"tool_call_update","toolCallId":"e1","status":"completed","rawOutput":{},"content":[{"type":"diff","path":"/w/notes.txt","oldText":"one\ntwo\nthree\n","newText":"one\n2\nthree\n"}]}}`,
		`{"type":"update","ts":"2026-12-09T10:00:04.5Z","session_id":"s1","turn_id":"T1","update":{"sessionUpdate":"tool_call_update","toolCallId":"e1","status":"completed","content":[{"type":"diff","path":"/w/notes.txt","oldText":"one\ntwo\nthree\n","newText":"one\n2\nthree\n"}]}}`,
		`{"type":"update","ts":"2026-12-09T10:00:05Z","session_id":"s1","turn_id":"T1","update":{"sessionUpdate":"tool_call","toolCallId":"x1","name":"run_command","kind":"execute","title":"go test","status":"in_progress","rawInput":{"CommandLine":"go test ./..."}}}`,
		`{"type":"update","ts":"2026-12-09T10:00:06Z","session_id":"s1","turn_id":"T1","update":{"sessionUpdate":"tool_call_update","toolCallId":"x1","status":"failed","rawOutput":{"output":"FAIL pkg\n","exit_code":1}}}`,
		`{"type":"update","ts":"2026-12-09T10:00:07Z","session_id":"s1","turn_id":"T1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Fixed "}}}`,
		`{"type":"update","ts":"2026-12-09T10:00:07Z","session_id":"s1","turn_id":"T1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"it."}}}`,
		`{"type":"turn_end","ts":"2026-12-09T10:00:08Z","session_id":"s1","turn_id":"T1","stop_reason":"end_turn"}`,
		`{"type":"prompt","ts":"2026-12-09T10:01:00Z","session_id":"s1","turn_id":"T2","kind":"reminder","text":"You still have open asks."}`,
	)
}

func TestReadingAnACPTranscript(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	writeACPTranscript(t, path)
	turns := readACPHistory(path)
	if len(turns) != 3 || turns[0].Role != "user" || turns[1].Role != "assistant" || turns[2].Role != "user" {
		t.Fatalf("turns %+v", turns)
	}
	if turns[0].Text != "<peer-message from=\"@orchestrator\" to=\"@w\" type=\"notify\">\nfix it\n</peer-message>" || turns[0].SessionID != "s1" || turns[0].runtime.backend != acpHistoryBackend {
		t.Fatalf("prompt %+v", turns[0])
	}
	answer := turns[1]
	if answer.Text != "Fixed it." || answer.TurnID != "T1" || len(answer.ToolCalls) != 3 {
		t.Fatalf("answer %+v", answer)
	}
	read, edit, run := answer.ToolCalls[0], answer.ToolCalls[1], answer.ToolCalls[2]
	if read.ID != "r1" || read.Name != "read_file" || read.Status != toolDone || read.StartedAt != "2026-12-09T10:00:01Z" || read.EndedAt != "2026-12-09T10:00:02Z" {
		t.Fatalf("read %+v", read)
	}
	if edit.Status != toolDone || edit.outcome == nil || edit.outcome.added != 1 || edit.outcome.removed != 1 {
		t.Fatalf("edit %+v %+v", edit, edit.outcome)
	}
	if run.Status != toolFailed || run.Error != "FAIL pkg" || run.outcome == nil || run.outcome.command != "go test ./..." || *run.outcome.exit != 1 {
		t.Fatalf("command %+v", run)
	}
	if prov, in := classifyTurn(turns[0]); prov != nil || in == nil || in.From != "orchestrator" {
		t.Fatalf("delivery provenance %+v %+v", prov, in)
	}
	if prov, _ := classifyTurn(turns[2]); prov == nil || prov.Sender.Kind != "system" || prov.SystemKind != "open_asks_reminder" {
		t.Fatalf("reminder provenance %+v", prov)
	}
}

func TestACPToolCallDetails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	writeACPTranscript(t, path)
	edit := acpToolCallDetail(path, "e1")
	if edit == nil || edit.Kind != "edit" || len(edit.Edit.Files) != 1 || edit.Edit.Files[0].Path != "/w/notes.txt" || strings.Join(edit.Edit.Files[0].Hunks[0].Lines, "|") != " one|-two|+2| three" {
		t.Fatalf("edit %+v", edit)
	}
	if !strings.Contains(edit.Input, `"Target":"two"`) {
		t.Fatalf("edit input %q", edit.Input)
	}
	run := acpToolCallDetail(path, "x1")
	if run == nil || run.Kind != "bash" || run.Bash.Command != "go test ./..." || run.Bash.Output != "FAIL pkg" || run.Bash.ExitCode == nil || *run.Bash.ExitCode != 1 || run.Status != toolFailed {
		t.Fatalf("command %+v %+v", run, run.Bash)
	}
	read := acpToolCallDetail(path, "r1")
	if read == nil || read.Kind != "other" || read.Result == nil || read.Result.Text != "1: one" {
		t.Fatalf("read %+v", read)
	}
	created := acpEdit([]any{map[string]any{"type": "diff", "path": "/w/new.txt", "newText": "a\n"}}, math.MaxInt)
	if len(created.Files) != 1 || created.Files[0].Change != "create" || edit.Edit.Files[0].Change != "update" {
		t.Fatalf("a diff without oldText is a new file: %+v", created)
	}
	if acpToolCallDetail(path, "nope") != nil {
		t.Fatal("an unknown call has a detail")
	}
}

// An edit counts once, however many completed updates repeat its diff.
func TestACPEditsAreCountedOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	writeACPTranscript(t, path)
	tally := editTally{files: map[string]bool{}}
	raw, _ := os.ReadFile(path)
	for _, line := range strings.Split(string(raw), "\n") {
		tally.acpLine([]byte(line))
	}
	if tally.added != 1 || tally.removed != 1 || len(tally.files) != 1 {
		t.Fatalf("tally +%d -%d in %v", tally.added, tally.removed, tally.files)
	}
	if got := editOutcome(acpEdit(nil, math.MaxInt)); got.added != 0 {
		t.Fatalf("no content counted %+v", got)
	}
}

// End to end: an agy peer's Expanded view reads its transcript. The
// timeline has its turns with verified provenance, a call's detail is
// served, its edits count as session changes, and the history goes on
// across a restart.
func TestAnAgyPeersHistoryIsItsTranscript(t *testing.T) {
	s := newACPStack(t)
	ctx := context.Background()
	mux := http.NewServeMux()
	s.h.Routes(mux)
	id := s.spawnAgy(t)
	s.prompt(t, id, "edit")
	s.chatTurns(t, id, 2)
	p, _ := s.reg.GetPeer(id)

	get := func(path string, into any) int {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		_ = json.Unmarshal(rec.Body.Bytes(), into)
		return rec.Code
	}
	var timeline struct {
		Status string         `json:"history_status"`
		Source any            `json:"history_source"`
		Items  []timelineItem `json:"items"`
	}
	if code := get("/peers/"+string(id)+"/timeline", &timeline); code != http.StatusOK || timeline.Status != "available" {
		t.Fatalf("timeline %d %+v", code, timeline)
	}
	var prompt, answer *timelineItem
	for i := range timeline.Items {
		switch item := &timeline.Items[i]; {
		case item.Role == "user" && item.Source == "history":
			prompt = item
		case item.Role == "assistant" && item.Source == "history":
			answer = item
		}
	}
	if prompt == nil || answer == nil {
		t.Fatalf("items %+v: a prompt and an answer from the transcript", timeline.Items)
	}
	if prompt.Provenance == nil || prompt.Provenance.Sender.Kind != "peer" || !prompt.Provenance.Verified || prompt.Provenance.MessageID == "" {
		t.Fatalf("provenance %+v: the delivery, verified by its message_id", prompt.Provenance)
	}
	if len(answer.ToolCalls) != 1 || answer.ToolCalls[0].ID != "e1" || answer.ToolCalls[0].Status != toolDone {
		t.Fatalf("calls %+v", answer.ToolCalls)
	}
	var detail toolCallDetail
	if code := get("/peers/"+string(id)+"/tool-calls/e1", &detail); code != http.StatusOK || detail.Kind != "edit" || detail.Edit == nil {
		t.Fatalf("detail %d %+v", code, detail)
	}
	var changes struct {
		Changes map[string]sessionChanges `json:"changes"`
	}
	if code := get("/peers/changes", &changes); code != http.StatusOK || changes.Changes[string(id)].Added != 1 || changes.Changes[string(id)].Removed != 1 {
		t.Fatalf("changes %d %+v", code, changes)
	}

	if _, err := s.h.restartPeer(ctx, string(p.DisplayName), RestartPeerRequest{}); err != nil {
		t.Fatal(err)
	}
	s.prompt(t, id, "after the restart")
	s.chatTurns(t, id, 4)
	timeline.Items = nil
	get("/peers/"+string(id)+"/timeline", &timeline)
	texts := []string{}
	for _, item := range timeline.Items {
		if item.Source == "history" {
			texts = append(texts, item.Text)
		}
	}
	joined := strings.Join(texts, "|")
	if !strings.Contains(joined, "after the restart") || !strings.Contains(joined, "edited") || strings.Count(joined, "edited") != 1 {
		t.Fatalf("history across a restart %q: both turns, the first not replayed twice", texts)
	}
	file := filepath.Join(service.ACPTranscriptDir(), service.ACPTranscriptName(*runtimeSessionIDFromMetadata(p.Metadata)))
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("transcript %s: %v %v", file, info, err)
	}
	_ = proto.AgentAntigravity
}

func TestAnACPSourceURIStaysInTheTranscriptDir(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG", filepath.Join(t.TempDir(), "config.yaml"))
	for _, uri := range []string{"acp-jsonl:///../../etc/passwd", "acp-jsonl:///a/../../b.jsonl", service.ACPSourceURI("s1")} {
		if got := historySourcePath(uri, acpHistoryBackend); filepath.Dir(got) != service.ACPTranscriptDir() {
			t.Fatalf("%s read %s", uri, got)
		}
	}
}
