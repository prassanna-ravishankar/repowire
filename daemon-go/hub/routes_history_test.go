package hub

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

func TestHistorySourcePathResolvesRuntimeLocators(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	tests := []struct {
		raw, backend, want string
	}{
		{"claude-jsonl:/-tmp-repo/session.jsonl", "claude-code", filepath.Join(home, ".claude", "projects", "-tmp-repo", "session.jsonl")},
		{"codex-rollout:/2026/07/10/rollout-session.jsonl", "codex", filepath.Join(home, ".codex", "sessions", "2026", "07", "10", "rollout-session.jsonl")},
		{"~/history.jsonl", "codex", filepath.Join(home, "history.jsonl")},
	}
	for _, test := range tests {
		if got := historySourcePath(test.raw, test.backend); got != test.want {
			t.Fatalf("historySourcePath(%q, %q) = %q, want %q", test.raw, test.backend, got, test.want)
		}
	}
}

func TestHistoryParsersReplayClaudeAndCodexTurns(t *testing.T) {
	claudePath := filepath.Join(t.TempDir(), "claude-session.jsonl")
	claude := "" +
		`{"type":"user","sessionId":"claude-session","timestamp":"2026-07-10T10:00:00Z","message":{"content":"do it"}}` + "\n" +
		`{"type":"assistant","sessionId":"claude-session","uuid":"turn-1","timestamp":"2026-07-10T10:00:01Z","message":{"content":[{"type":"tool_use","name":"Read","input":{"file":"a.go"}},{"type":"text","text":"done"}]}}` + "\n"
	if err := os.WriteFile(claudePath, []byte(claude), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeTurns := parseClaudeHistory(claudePath)
	if len(claudeTurns) != 2 || claudeTurns[1].Text != "done" || len(claudeTurns[1].ToolCalls) != 1 {
		t.Fatalf("unexpected Claude replay: %#v", claudeTurns)
	}

	codexPath := filepath.Join(t.TempDir(), "rollout-session.jsonl")
	codex := "" +
		`{"type":"session_meta","payload":{"id":"codex-session","cwd":"/tmp/repo"}}` + "\n" +
		`{"type":"response_item","timestamp":"2026-07-10T10:00:00Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"do it"}]}}` + "\n" +
		`{"type":"turn_context","payload":{"turn_id":"turn-2","cwd":"/tmp/repo"}}` + "\n" +
		`{"type":"response_item","payload":{"type":"function_call","name":"shell","arguments":"{\"cmd\":\"pwd\"}"}}` + "\n" +
		`{"type":"response_item","timestamp":"2026-07-10T10:00:01Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}}` + "\n"
	if err := os.WriteFile(codexPath, []byte(codex), 0o600); err != nil {
		t.Fatal(err)
	}
	codexTurns := parseCodexHistory(codexPath)
	if len(codexTurns) != 2 || codexTurns[1].TurnID != "turn-2" || len(codexTurns[1].ToolCalls) != 1 {
		t.Fatalf("unexpected Codex replay: %#v", codexTurns)
	}
}

// TestHistoryParsersDropRecallFromUserTurns: the transcript and timeline show
// a delivered message without the orchestrator's recall block.
func TestHistoryParsersDropRecallFromUserTurns(t *testing.T) {
	dir := t.TempDir()
	recall := `\n<repowire-recall>\n- memory/a.md: x\n</repowire-recall>`
	claudePath := filepath.Join(dir, "claude.jsonl")
	claude := `{"type":"user","sessionId":"s","timestamp":"2026-11-30T10:00:00Z","message":{"content":"@human → @orch: Hey` + recall + `"}}` + "\n"
	codexPath := filepath.Join(dir, "rollout.jsonl")
	codex := `{"type":"session_meta","payload":{"id":"c","cwd":"/tmp/repo"}}` + "\n" +
		`{"type":"response_item","timestamp":"2026-11-30T10:00:00Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"@human → @orch: Hey` + recall + `"}]}}` + "\n"
	if err := os.WriteFile(claudePath, []byte(claude), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codexPath, []byte(codex), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, turns := range map[string][]historyTurn{"claude": parseClaudeHistory(claudePath), "codex": parseCodexHistory(codexPath)} {
		if len(turns) != 1 || turns[0].Text != "@human → @orch: Hey" {
			t.Errorf("%s turns = %#v", name, turns)
		}
	}
}

// #721: a peer spawned into another session's path reads only its own
// session; one whose session is not known yet reads nothing, rather than
// every session in the directory.
func TestHistoryReadsOnlyThePeersOwnSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const cwd = "/work/shared"
	dir := service.ClaudeProjectDirs(cwd)[0]
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(session, text string) {
		line := `{"type":"user","sessionId":"` + session + `","timestamp":"2026-07-10T10:00:00Z","message":{"content":"` + text + `"}}` + "\n"
		if err := os.WriteFile(filepath.Join(dir, session+".jsonl"), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("sess-main", "the main session's work")
	write("sess-echo", "echo this")

	echo := &proto.Peer{PeerID: "repow-1-echo", Backend: proto.AgentClaudeCode, Path: cwd, Metadata: map[string]any{"hook_session_id": "sess-echo"}}
	got := loadHistory(echo, nil, "")
	if len(got.Turns) != 1 || got.Turns[0].Text != "echo this" {
		t.Fatalf("the echo peer's history = %+v", got.Turns)
	}

	// A bridge-registered peer reports runtime_session_id, not a hook's id.
	bridged := &proto.Peer{PeerID: "repow-1-bridge", Backend: proto.AgentClaudeCode, Path: cwd, Metadata: map[string]any{"runtime_session_id": "sess-main"}}
	if got := loadHistory(bridged, nil, ""); len(got.Turns) != 1 || got.Turns[0].Text != "the main session's work" {
		t.Fatalf("the bridge peer's history = %+v", got.Turns)
	}

	unknown := &proto.Peer{PeerID: "repow-1-new", Backend: proto.AgentClaudeCode, Path: cwd}
	if got := loadHistory(unknown, nil, ""); len(got.Turns) != 0 || got.Status != "unavailable" {
		t.Fatalf("a peer with no known session read %d turns (%s)", len(got.Turns), got.Status)
	}
}

// A runtime with no readable local history is named as a person reads it.
func TestHistoryUnsupportedNamesTheRuntime(t *testing.T) {
	got := loadHistory(&proto.Peer{Backend: "opencode"}, nil, "")
	if got.Status != "unsupported" || got.Backend != "opencode" || got.Message != "OpenCode local history is not supported." {
		t.Fatalf("history = %+v", got)
	}
}
