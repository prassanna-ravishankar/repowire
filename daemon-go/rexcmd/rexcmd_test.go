package rexcmd

import (
	"errors"
	"os"
	"testing"
)

func TestParseBlockFromRexJSON(t *testing.T) {
	view, _ := os.ReadFile("testdata/session.json")
	proc, _ := os.ReadFile("testdata/process.json")
	const id = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	b, err := parseBlock(id, view, proc)
	if err != nil {
		t.Fatal(err)
	}
	want := Block{ID: id, SessionID: "session:01a27ef1-d0b0-796a-858f-3c1bfdeb46d1", SessionLabel: "mesh",
		WindowID: "window:01a27fb9-8a2d-7ed8-9da4-aa8b12a6e85c", WindowLabel: "project",
		RootPID: 44306, Command: "claude", Cwd: "/work/project"}
	if b != want {
		t.Fatalf("got %+v\nwant %+v", b, want)
	}
	if b, _ := parseBlock(id, view, []byte(`{"last_exit":{"exit_code":3}}`)); !b.Exited || b.RootPID != 0 {
		t.Fatalf("an exited block: %+v", b)
	}
}

func TestOnlyRexsAnswerIsNotFound(t *testing.T) {
	if !NotFound(&Error{Err: errors.New("exit status 3"), Stderr: `Error: block target "block:x" not found`}) {
		t.Error("rex's not-found was not read as not found")
	}
	for _, err := range []error{nil, errors.New("signal: killed"), &Error{Err: errors.New("exit status 1"), Stderr: "connection refused"}} {
		if NotFound(err) {
			t.Errorf("%v read as not found", err)
		}
	}
}

// Only a block_closed session event names a closed block; the stream's other
// events (a child's exit, ports, titles) do not.
func TestBlockClosedReadsOnlyItsEvent(t *testing.T) {
	closed := `{"type":"session_event","payload":{"session_id":"session:1","event":{"type":"block_closed","payload":{"block_id":"block:01a27fc1-1ac3-7c5c-8a72-f44b5339a6d0"}}}}`
	if block, session, ok := BlockClosed([]byte(closed)); !ok || block != "block:01a27fc1-1ac3-7c5c-8a72-f44b5339a6d0" || session != "session:1" {
		t.Fatalf("block_closed read as %q %q %v", block, session, ok)
	}
	for _, line := range []string{
		`{"type":"session_event","payload":{"session_id":"session:1","event":{"type":"block_event","payload":{"block_id":"block:x","name":"child_exited"}}}}`,
		`{"type":"session_event","payload":{"session_id":"session:1","event":{"type":"block_closed","payload":{}}}}`,
		`not json`,
	} {
		if _, _, ok := BlockClosed([]byte(line)); ok {
			t.Errorf("%s read as a closed block", line)
		}
	}
}

func TestFocusedBlockNamesAWindowsBlock(t *testing.T) {
	view, err := os.ReadFile("testdata/session.json")
	if err != nil {
		t.Fatal(err)
	}
	if got := focusedBlock(view, "window:01a27fb9-8a2d-7ed8-9da4-aa8b12a6e85c"); got != "block:01a27fb9-8a0b-7afc-9340-08e7336abbac" {
		t.Fatalf("focused block = %q", got)
	}
	if got := focusedBlock(view, "window:01a27fb9-0000-7000-8000-000000000000"); got != "" {
		t.Fatalf("an unknown window named %q", got)
	}
	if _, err := BlockOf("", "%3"); err == nil {
		t.Fatal("a tmux pane passed for a rex place")
	}
	if got, _ := BlockOf("", "block:x"); got != "block:x" {
		t.Fatalf("a block resolved to %q", got)
	}
}
