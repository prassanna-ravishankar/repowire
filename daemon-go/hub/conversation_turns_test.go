package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/service/conversation"
	"github.com/repowire/repowire/daemon-go/state"
)

// turnsTranscript writes a session with a finished turn that started a
// subagent and ran a Bash call, then a running turn with one Read open.
func turnsTranscript(t *testing.T, dir string) {
	t.Helper()
	main := filepath.Join(dir, "s1.jsonl")
	subs := filepath.Join(dir, "s1", "subagents")
	writeLines(t, main,
		`{"type":"user","sessionId":"s1","timestamp":"2026-12-06T10:00:00Z","message":{"content":"review the diff"}}`,
		toolTurnLine("a1", "2026-12-06T10:00:01Z", `{"type":"tool_use","id":"t-agent","name":"Agent","input":{"description":"run tests"}},{"type":"tool_use","id":"t-bash","name":"Bash","input":{"command":"go vet"}}`),
		resultLine("2026-12-06T10:00:40Z", "t-bash", false, "ok", ""),
		resultLine("2026-12-06T10:02:30Z", "t-agent", false, "tests pass", `,"toolUseResult":{"agentId":"aaa"}`),
		toolTurnLine("a1", "2026-12-06T10:03:10Z", `{"type":"text","text":"Reviewed."}`),
		`{"type":"user","sessionId":"s1","timestamp":"2026-12-06T10:05:00Z","message":{"content":"now the docs"}}`,
		toolTurnLine("a2", "2026-12-06T10:05:01Z", `{"type":"tool_use","id":"t-read","name":"Read","input":{"file_path":"README.md"}}`),
	)
	writeLines(t, filepath.Join(subs, "agent-aaa.meta.json"), `{"agentType":"general-purpose","description":"run tests","toolUseId":"t-agent","finished":true}`)
	writeLines(t, filepath.Join(subs, "agent-aaa.jsonl"),
		`{"type":"assistant","isSidechain":true,"sessionId":"s1","uuid":"b1","timestamp":"2026-12-06T10:00:02Z","message":{"content":[{"type":"tool_use","id":"s-bash","name":"Bash","input":{"command":"go test"}}]}}`,
		`{"type":"assistant","isSidechain":true,"sessionId":"s1","uuid":"b2","timestamp":"2026-12-06T10:02:20Z","message":{"content":[{"type":"text","text":"tests pass"}]}}`,
	)
}

// The agent's mail in Direct carries the turn it was sent in, on the last
// item of each turn: from the transcript, so a running turn has no end and
// a subagent counts as Expanded counts it. Mail outside any turn, the
// human's own and an agent without a transcript carry none.
func TestDirectItemsCarryTheirAgentTurn(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	s := newInboxStack(t)
	ctx := context.Background()
	path := filepath.Join(home, "work", "demo")
	worker := s.connect(t, map[string]any{"display_name": "worker", "circle": "1", "backend": "claude-code", "role": "agent", "path": path}, nil)
	other := s.connect(t, map[string]any{"display_name": "other", "circle": "1", "backend": "claude-code", "role": "agent", "path": filepath.Join(home, "work", "other")}, nil)
	turnsTranscript(t, service.ClaudeProjectDirs(path)[0])
	peerID, sid, project := string(worker.id), "s1", path
	if _, err := s.store.UpsertObservation(ctx, state.Observation{PeerID: &peerID, Backend: "claude-code", ProjectPath: &project, RuntimeSessionID: &sid, Status: state.BindingActive}); err != nil {
		t.Fatal(err)
	}
	human, _ := s.h.humanPeer()
	insert := func(it *state.InboxItem) string {
		t.Helper()
		if err := s.store.InsertInboxItem(ctx, it); err != nil {
			t.Fatal(err)
		}
		return it.ID
	}
	from := func(id *wsClient, name, text, at string) string {
		return insert(&state.InboxItem{Kind: "notify", FromPeerID: string(id.id), FromName: name, Text: text, CreatedAt: at})
	}
	before := from(worker, "worker", "starting", "2026-12-06T09:59:00.000Z")
	first := from(worker, "worker", "tests running", "2026-12-06T10:01:00.000Z")
	mine := insert(&state.InboxItem{Direction: state.InboxOut, Kind: "notify", FromPeerID: string(human), FromName: "prass", ToPeerID: peerID, ToName: "worker", Text: "thanks", CreatedAt: "2026-12-06T10:02:00.000Z"})
	last := from(worker, "worker", "review done", "2026-12-06T10:03:00.000Z")
	running := from(worker, "worker", "on the docs", "2026-12-06T10:05:30.000Z")
	elsewhere := from(other, "other", "hi", "2026-12-06T10:01:00.000Z")

	turns := func(peer string) map[string]*conversation.Turn {
		t.Helper()
		var page struct {
			Items []conversation.Item `json:"items"`
		}
		rec := httptest.NewRecorder()
		mux := http.NewServeMux()
		s.h.Routes(mux)
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/conversation?peer="+peer+"&zoom=direct", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("conversation: %d %s", rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		out := map[string]*conversation.Turn{}
		for _, it := range page.Items {
			out[it.ID] = it.Turn
		}
		return out
	}
	got := turns(peerID)
	for _, id := range []string{before, first, mine} {
		if got[id] != nil {
			t.Fatalf("item %s turn = %+v, want none", id, got[id])
		}
	}
	done := got[last]
	if done == nil || done.SessionID != "s1" || done.TurnID != "a1" || done.StartedAt != "2026-12-06T10:00:00Z" || done.EndedAt != "2026-12-06T10:03:10Z" || done.Tools != 2 || done.Subagents != 1 {
		t.Fatalf("finished turn = %+v", done)
	}
	open := got[running]
	if open == nil || open.TurnID != "a2" || open.StartedAt != "2026-12-06T10:05:00Z" || open.EndedAt != "" || open.Tools != 1 || open.Subagents != 0 {
		t.Fatalf("running turn = %+v", open)
	}
	if turn := turns(string(other.id))[elsewhere]; turn != nil {
		t.Fatalf("an agent without a transcript: turn = %+v", turn)
	}
}

// A running turn without an open call is still running while the agent
// says it is working; once a prompt follows it, it has ended.
func TestAgentTurnsRunWhileTheAgentWorks(t *testing.T) {
	history := []historyTurn{
		{Role: "user", Timestamp: "2026-12-06T10:00:00Z", SessionID: "s1"},
		{Role: "assistant", Timestamp: "2026-12-06T10:00:09Z", SessionID: "s1", TurnID: "a1", ToolCalls: []toolCall{{Name: "Bash", Status: toolDone, StartedAt: "2026-12-06T10:00:01Z", EndedAt: "2026-12-06T10:00:05Z"}}},
	}
	if turns := agentTurns(history, true); len(turns) != 1 || !turns[0].running || turns[0].summary().EndedAt != "" {
		t.Fatalf("working: %+v", turns[0])
	}
	if turns := agentTurns(history, false); turns[0].running || turns[0].summary().EndedAt != "2026-12-06T10:00:09Z" {
		t.Fatalf("idle: %+v", turns[0].summary())
	}
	history = append(history, historyTurn{Role: "user", Timestamp: "2026-12-06T10:01:00Z", SessionID: "s1"})
	if turns := agentTurns(history, true); turns[0].running {
		t.Fatal("a turn a prompt followed is not running")
	}
	// Mail sent long after a finished turn, before any next prompt, is not
	// that turn's; within a minute of its end it still is.
	turns := agentTurns(history[:2], false)
	at := func(s string) time.Time { v, _ := time.Parse(time.RFC3339, s); return v }
	if turnAt(turns, at("2026-12-06T10:00:50Z")) == nil || turnAt(turns, at("2026-12-06T11:00:00Z")) != nil {
		t.Fatal("a finished turn's window closes a minute after its end")
	}
	if turnAt(agentTurns(history[:2], true), at("2026-12-06T11:00:00Z")) == nil {
		t.Fatal("a running turn's window stays open")
	}
}

// around=<session_id>:<turn_id> returns one page from just before that turn
// to the newest; a turn not among the newest items is 404.
func TestTimelineAroundATurn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	h := newTestHub(t)
	mux := http.NewServeMux()
	h.Routes(mux)
	path, circle := t.TempDir(), "default"
	rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{Name: "worker", Path: &path, Backend: proto.AgentClaudeCode, Circle: &circle})
	var peer RegisterResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &peer); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("register: %d %s", rec.Code, rec.Body.String())
	}
	var ids []string
	for i := range 20 {
		id := string(rune('a'+i)) + "0"
		ids = append(ids, id)
		h.reg.AddEvent(context.Background(), "chat_turn", map[string]any{"peer_id": peer.PeerID, "peer": "worker", "role": "assistant", "text": id, "session_id": "s1", "turn_id": id})
	}
	read := func(query string) ([]timelineItem, int) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/peers/"+peer.PeerID+"/timeline?"+query, nil))
		var p struct {
			Items []timelineItem `json:"items"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &p)
		return p.Items, rec.Code
	}
	items, code := read("limit=3&around=s1:" + ids[8])
	if code != http.StatusOK || len(items) != 12+aroundContext || items[aroundContext].TurnID != ids[8] || items[len(items)-1].TurnID != ids[19] {
		t.Fatalf("around = %d, %d items", code, len(items))
	}
	if _, code := read("around=s1:nope"); code != http.StatusNotFound {
		t.Fatalf("unknown turn = %d, want 404", code)
	}
	if _, code := read("around=s1:" + ids[1] + "&before=x"); code != http.StatusBadRequest {
		t.Fatalf("around with before = %d, want 400", code)
	}
}

// Codex turns come from its rollout the same way: the prompt starts the turn,
// its items are its calls, and a spawn_agent call with a run is a subagent.
func TestCodexTurnsSummarise(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".codex", "sessions", "2026", "12", "06", "rollout-2026-12-06T10-00-00-parent.jsonl")
	writeLines(t, path,
		`{"type":"session_meta","payload":{"id":"parent","cwd":"/r"}}`,
		`{"type":"response_item","timestamp":"2026-12-06T10:00:00Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"go"}]}}`,
		`{"type":"turn_context","payload":{"turn_id":"T1","cwd":"/r"}}`,
		`{"type":"event_msg","timestamp":"2026-12-06T10:00:02Z","payload":{"type":"item_completed","turn_id":"T1","started_at_ms":1796551201000,"completed_at_ms":1796551202000,"item":{"type":"CommandExecution","id":"exec-1","command":["/bin/zsh","-lc","go test"],"status":"completed","exit_code":0,"aggregated_output":"ok"}}}`,
		`{"type":"event_msg","timestamp":"2026-12-06T10:00:03Z","payload":{"type":"item_completed","turn_id":"T1","started_at_ms":1796551203000,"completed_at_ms":1796551203000,"item":{"type":"SubAgentActivity","id":"c-spawn","kind":"started","agent_thread_id":"child","agent_path":"/root/fix_tests"}}}`,
		`{"type":"event_msg","timestamp":"2026-12-06T10:00:09Z","payload":{"type":"item_completed","turn_id":"T1","started_at_ms":1796551209000,"completed_at_ms":1796551209000,"item":{"type":"SubAgentActivity","id":"x","kind":"completed","agent_thread_id":"child"}}}`,
		`{"type":"response_item","timestamp":"2026-12-06T10:00:10Z","payload":{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"Done."}]}}`,
	)
	writeLines(t, filepath.Join(filepath.Dir(path), "rollout-2026-12-06T10-00-03-child.jsonl"),
		`{"type":"session_meta","payload":{"id":"child","cwd":"/r","agent_role":"default","agent_path":"/root/fix_tests"}}`,
		`{"type":"response_item","timestamp":"2026-12-06T10:00:08Z","payload":{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"fixed"}]}}`,
	)
	turns := agentTurns(parseCodexHistory(path), false)
	if len(turns) != 1 {
		t.Fatalf("turns = %+v", turns)
	}
	got := turns[0].summary()
	if got.TurnID != "T1" || got.StartedAt != "2026-12-06T10:00:00Z" || got.EndedAt == "" || got.Tools != 2 || got.Subagents != 1 {
		t.Fatalf("codex turn = %+v", got)
	}
}
