package hooks

import (
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"testing"
)

// Pruning removes a pre-#1399 pane's files once no hook holds its lock, keeps
// those of a hook still running (it holds the lock), and never touches the
// current per-server files or anything else in the directory (#1467).
func TestPruneLegacyHookFilesKeepsWhatAHookHolds(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := paneLogsDir()
	write := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"3", "5", "9"} {
		for _, suffix := range []string{".meta.json", ".pid", ".lock", ".log", ".cwd"} {
			write("ws-hook-" + n + suffix)
		}
	}
	write("ws-hook-12.cwd") // a pane with no lock file left
	kept := []string{"ws-hook-1b08f661f4b07fa9-3.meta.json", "ws-hook-1b08f661f4b07fa9-3.lock",
		"chat-delta-streamer-1b08f661f4b07fa9-3.lock", "ws-hook-5x.meta.json", "agent-1.meta.json",
		"ws-hook-3.meta.json.tmp", "old-ws-hook-3.log"}
	for _, name := range kept {
		write(name)
	}
	// A running old hook on pane 5 holds its lock.
	held, err := os.Open(filepath.Join(dir, "ws-hook-5.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}

	if n := PruneLegacyHookFiles(); n != 11 {
		t.Errorf("removed %d files, want 11", n)
	}
	entries, _ := os.ReadDir(dir)
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	sort.Strings(left)
	want := append([]string{"ws-hook-5.cwd", "ws-hook-5.lock", "ws-hook-5.log", "ws-hook-5.meta.json", "ws-hook-5.pid"}, kept...)
	sort.Strings(want)
	if len(left) != len(want) {
		t.Fatalf("left %v, want %v", left, want)
	}
	for i := range want {
		if left[i] != want[i] {
			t.Fatalf("left %v, want %v", left, want)
		}
	}
	// Once that hook ends, the next prune takes its files too.
	_ = held.Close()
	if n := PruneLegacyHookFiles(); n != 5 {
		t.Errorf("after the hook ended, removed %d, want 5", n)
	}
}

// LegacyPaneOwner reads the bare-numbered file a pre-#1399 hook wrote for a
// pane id, and nothing for an id with no bare number.
func TestLegacyPaneOwner(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for name, owner := range map[string]string{"ws-hook-7.meta.json": "repow-1-old", "ws-hook-7x.meta.json": "repow-1-not-a-pane"} {
		if err := os.WriteFile(filepath.Join(paneLogsDir(), name), []byte(`{"peer_id":"`+owner+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for id, want := range map[string]string{"%7": "repow-1-old", "7": "repow-1-old", "%8": "", "%7x": "", "": "", "%": ""} {
		if got := LegacyPaneOwner(id); got != want {
			t.Errorf("LegacyPaneOwner(%q) = %q, want %q", id, got, want)
		}
	}
}
