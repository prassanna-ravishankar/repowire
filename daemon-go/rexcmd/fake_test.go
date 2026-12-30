package rexcmd

import (
	"os"
	"path/filepath"
	"testing"
)

// FakeRex installs a rex on $REX_BIN_DIR that answers session inspect and
// block process with fixtures (process as given), and whoami as given ("" for
// a failed whoami).
func fakeRex(t *testing.T, whoami, process string) {
	t.Helper()
	dir := t.TempDir()
	view, _ := os.ReadFile("testdata/session.json")
	write := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	viewFile, procFile, whoFile := write("view.json", string(view)), write("proc.json", process), write("who.json", whoami)
	script := `#!/bin/sh
for a in "$@"; do
  case "$a" in
    whoami) [ -s "` + whoFile + `" ] || { echo "Error: no Rex server is running" >&2; exit 1; }; cat "` + whoFile + `"; exit 0;;
    inspect) cat "` + viewFile + `"; exit 0;;
    process) cat "` + procFile + `"; exit 0;;
  esac
done
echo "Error: unexpected call: $*" >&2; exit 2
`
	if err := os.WriteFile(filepath.Join(dir, "rex"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REX_BIN_DIR", dir)
}

// Output rex gave that Repowire cannot read says nothing about the block:
// inconclusive, never gone (Codex review of #1487).
func TestUnreadableRexOutputIsInconclusive(t *testing.T) {
	const id = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	fakeRex(t, "", `{"child": "not an object"`)
	if _, found, err := Inspect("", id); !found || err == nil {
		t.Fatalf("malformed process output: found %v err %v, want inconclusive", found, err)
	}
	proc, _ := os.ReadFile("testdata/process.json")
	fakeRex(t, "", string(proc))
	if b, found, err := Inspect("", id); !found || err != nil || b.RootPID == 0 {
		t.Fatalf("a readable block: %+v %v %v", b, found, err)
	}
}
