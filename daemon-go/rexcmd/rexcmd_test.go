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
