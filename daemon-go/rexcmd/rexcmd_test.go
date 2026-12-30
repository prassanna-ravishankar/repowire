package rexcmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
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
	for _, stderr := range []string{ // as rex prints them
		`Error: session target "block:x" not found: no open block has ID "block:x"`,
		`Error: block target "block:x" not found: session scope: no open block has ID "block:x"`,
		`Error: session target "session:x" not found`,
	} {
		if !NotFound(&Error{Err: errors.New("exit status 3"), Stderr: stderr}) {
			t.Errorf("rex's not-found was not read as not found: %s", stderr)
		}
	}
	for _, err := range []error{
		nil,
		errors.New("signal: killed"),
		&Error{Err: errors.New("exit status 1"), Stderr: "connection refused"},
		&Error{Err: errors.New("exit status 1"), Stderr: "connect /tmp/not found/rex.sock: no such file"},
	} {
		if NotFound(err) {
			t.Errorf("%v read as not found", err)
		}
	}
}

// Repowire acts on three session events: a closed block, a renamed tab and a
// renamed session (shapes from rex 1.0.1); the stream's others do not count.
func TestParseEventReadsOnlyWhatRepowireActsOn(t *testing.T) {
	for line, want := range map[string]Event{
		`{"type":"session_event","payload":{"session_id":"session:1","event":{"type":"block_closed","payload":{"block_id":"block:01a27fc1-1ac3-7c5c-8a72-f44b5339a6d0"}}}}`: {Type: BlockClosedEvent, SessionID: "session:1", BlockID: "block:01a27fc1-1ac3-7c5c-8a72-f44b5339a6d0"},
		`{"type":"session_event","payload":{"session_id":"session:1","event":{"type":"window_label_changed","payload":{"window_id":"window:2","label":"renamed"}}}}`:        {Type: WindowLabelEvent, SessionID: "session:1", WindowID: "window:2", Label: "renamed"},
		`{"type":"session_event","payload":{"session_id":"session:1","event":{"type":"session_label_changed","payload":{"label":"mesh2"}}}}`:                                {Type: SessionLabelEvent, SessionID: "session:1", Label: "mesh2"},
	} {
		if got, ok := ParseEvent([]byte(line)); !ok || got != want {
			t.Errorf("%s read as %+v %v", line, got, ok)
		}
	}
	for _, line := range []string{
		`{"type":"session_event","payload":{"session_id":"session:1","event":{"type":"block_event","payload":{"block_id":"block:x","name":"child_exited"}}}}`,
		`{"type":"session_event","payload":{"session_id":"session:1","event":{"type":"block_closed","payload":{}}}}`,
		`{"type":"session_event","payload":{"session_id":"session:1","event":{"type":"window_label_changed","payload":{"label":"x"}}}}`,
		`not json`,
	} {
		if _, ok := ParseEvent([]byte(line)); ok {
			t.Errorf("%s read as an event to act on", line)
		}
	}
}

func TestFocusedBlockNamesAWindowsBlock(t *testing.T) {
	view, err := os.ReadFile("testdata/session.json")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := focusedBlock(view, "window:01a27fb9-8a2d-7ed8-9da4-aa8b12a6e85c"); err != nil || got != "block:01a27fb9-8a0b-7afc-9340-08e7336abbac" {
		t.Fatalf("focused block = %q %v", got, err)
	}
	if got, err := focusedBlock(view, "window:01a27fb9-0000-7000-8000-000000000000"); err != nil || got != "" {
		t.Fatalf("an unknown window named %q %v", got, err)
	}
	for _, bad := range []string{"{not json", "null", "{}", `{"windows":[{}]}`} {
		if _, err := focusedBlock([]byte(bad), "window:x"); err == nil {
			t.Fatalf("view %q read as no such window", bad)
		}
	}
	if _, err := BlockOf("", "%3"); err == nil {
		t.Fatal("a tmux pane passed for a rex place")
	}
	if got, _ := BlockOf("", "block:x"); got != "block:x" {
		t.Fatalf("a block resolved to %q", got)
	}
}

// The CLI is found in a block's $REX_BIN_DIR, then on PATH, then where
// Rex.app keeps it on macOS (it is not on PATH there).
func TestBinaryFindsRexOffPath(t *testing.T) {
	home, bin := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("REX_BIN_DIR", "")
	if got := Binary(); got != "rex" {
		t.Fatalf("no rex anywhere: %q, want the bare name", got)
	}
	app := filepath.Join(home, macAppCLI)
	if err := os.MkdirAll(filepath.Dir(app), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(app, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := Binary(); got != app {
		t.Fatalf("Rex.app's CLI: %q, want %q", got, app)
	}
	onPath := filepath.Join(bin, "rex")
	if err := os.WriteFile(onPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if got := Binary(); got != onPath {
		t.Fatalf("rex on PATH: %q, want %q", got, onPath)
	}
	t.Setenv("REX_BIN_DIR", filepath.Dir(app))
	if got := Binary(); got != app {
		t.Fatalf("a block's REX_BIN_DIR: %q, want %q", got, app)
	}
}

// rex 1.0.1's whoami names its instance's start; that is the epoch.
func TestStartedReadsWhoami(t *testing.T) {
	got, err := startedAt([]byte(`{"endpoint":"unix:///x/server.sock","instance_id":"a70edf3b-19a7-4721-b784-8958e6c92163","started_at":"2026-12-17T00:28:32.321815Z"}`))
	if err != nil || got < 1797467312 || got > 1797467313 {
		t.Fatalf("started_at = %v, %v", got, err)
	}
	if _, err := startedAt([]byte(`{"endpoint":"x"}`)); err == nil {
		t.Fatal("a whoami without started_at gave an epoch")
	}
}

// A daemon that finds no rex says so; it never exits over it.
func TestAMissingRexIsAClearError(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	t.Setenv("REX_BIN_DIR", "")
	if _, err := Output("", "ls", "--json"); err == nil || !strings.Contains(err.Error(), "rex CLI not found") {
		t.Fatalf("missing rex: %v", err)
	}
	if _, found, err := Inspect("", "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"); err == nil || !found {
		t.Fatalf("a missing rex said the block is gone: found %v err %v", found, err)
	}
}

// A window is gone only when rex listed every session and none has it; a
// session that went unread leaves it unknown (#1496 review).
func TestAWindowIsGoneOnlyWhenEverySessionWasRead(t *testing.T) {
	dir := t.TempDir()
	view, err := os.ReadFile("testdata/session.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/view.json", view, 0o600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
case "$*" in
*" ls --json"*|"ls --json"*) printf '{"sessions":[{"session_id":"session:1"},{"session_id":"session:2"}]}' ;;
*"inspect session:1"*) cat "` + dir + `/view.json" ;;
*"inspect session:2"*) if [ -e "` + dir + `/fail" ]; then echo "connection reset" >&2; exit 1; fi; if [ -e "` + dir + `/garbled" ]; then printf '{not json'; exit 0; fi; printf '{"windows":[]}' ;;
*) exit 2 ;;
esac
`
	if err := os.WriteFile(dir+"/rex", []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REX_BIN_DIR", dir)
	missing := "window:01a27fb9-0000-7000-8000-000000000000"
	if got, err := BlockOf("", "window:01a27fb9-8a2d-7ed8-9da4-aa8b12a6e85c"); err != nil || got != "block:01a27fb9-8a0b-7afc-9340-08e7336abbac" {
		t.Fatalf("a listed window = %q %v", got, err)
	}
	if _, err := BlockOf("", missing); !errors.Is(err, ErrPlaceNotFound) {
		t.Fatalf("a window no read session has = %v, want not found", err)
	}
	for _, broken := range []string{"garbled", "fail"} {
		if err := os.WriteFile(dir+"/"+broken, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := BlockOf("", missing); err == nil || errors.Is(err, ErrPlaceNotFound) {
			t.Fatalf("with a session %s = %v, want an error that is not not-found", broken, err)
		}
		_ = os.Remove(dir + "/" + broken)
	}
}

// ListBlocks answers for every block or not at all: a closed one and one
// that is no terminal are left out, one rex did not answer for is an error.
func TestListBlocksIsCompleteOrAnError(t *testing.T) {
	dir := t.TempDir()
	proc, err := os.ReadFile("testdata/process.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/proc.json", proc, 0o600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
case "$*" in
*" ls --json") printf '{"sessions":[{"session_id":"session:1"},{"session_id":"session:gone"}]}' ;;
*"inspect session:1"*) printf '{"session_id":"session:1","label":"calm-summit","windows":[{"window_id":"window:1","layers":[{"blocks":[{"block_id":"block:shell"},{"block_id":"block:tunnel"},{"block_id":"block:closed"}]}]}]}' ;;
*"inspect session:gone"*) echo 'Error: session target "session:gone" not found' >&2; exit 1 ;;
*"-b block:shell process"*) cat "` + dir + `/proc.json" ;;
*"-b block:tunnel process"*) echo 'Error: block tunnel has no method "process"; methods: accept' >&2; exit 1 ;;
*"-b block:closed process"*) if [ -e "` + dir + `/hang" ]; then echo "Error: request timed out" >&2; exit 1; fi; echo 'Error: block target "block:closed" not found' >&2; exit 1 ;;
*) exit 2 ;;
esac
`
	if err := os.WriteFile(dir+"/rex", []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REX_BIN_DIR", dir)
	blocks, err := ListBlocks(context.Background(), "")
	if err != nil || len(blocks) != 1 || blocks[0].ID != "block:shell" || blocks[0].SessionLabel != "calm-summit" {
		t.Fatalf("blocks = %+v, %v", blocks, err)
	}
	if err := os.WriteFile(dir+"/hang", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if blocks, err := ListBlocks(context.Background(), ""); err == nil || NoServer(err) {
		t.Fatalf("an unanswered block gave %+v, %v", blocks, err)
	}
}

func TestNoServerIsOnlyAnAbsentRex(t *testing.T) {
	refused := func(stderr string) error { return &Error{Err: errors.New("exit status 4"), Stderr: stderr} }
	if !NoServer(refused("Error: no Rex server is running at /x/server.sock, and autostart is disabled")) {
		t.Fatal("rex said no server runs")
	}
	if NoServer(refused("Error: request timed out")) || NoServer(context.DeadlineExceeded) || NoServer(nil) {
		t.Fatal("a rex that did not answer read as absent")
	}
}
