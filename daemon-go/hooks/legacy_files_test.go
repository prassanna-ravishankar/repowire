package hooks

import (
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
)

// Pruning removes a pre-#1399 pane's files, all but its lock, once no hook
// holds that lock and the agent its metadata names has ended (its pid gone,
// or reused by a process with another start time). A pane whose agent lives
// keeps its files, since an old Stop hook may respawn from them, and so does
// one whose hook holds the lock. Per-server files and anything else are never
// touched (#1467).
func TestPruneLegacyHookFilesKeepsWhatAnAgentOrHookNeeds(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := paneLogsDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	self := strconv.Itoa(os.Getpid())
	started, ok := ProcessStartTime(os.Getpid())
	if !ok {
		t.Skip("ps cannot read this process's start time")
	}
	metas := map[string]string{
		"3": `{"agent_pid": 999999999}`,                                                 // agent gone
		"4": `{"agent_pid": ` + self + `, "agent_started": "Thu Jan  1 00:00:00 1970"}`, // pid reused
		"5": `{"agent_pid": 999999999}`,                                                 // hook still running
		"6": `{"agent_pid": ` + self + `}`,                                              // agent alive
		"7": `{"agent_pid": ` + self + `, "agent_started": "` + started + `"}`,          // agent alive, same start
		"8": `not json`,                                                                 // names no agent
	}
	for n, meta := range metas {
		write("ws-hook-"+n+".meta.json", meta)
		for _, suffix := range []string{".pid", ".lock", ".log", ".cwd"} {
			write("ws-hook-"+n+suffix, "")
		}
	}
	write("ws-hook-12.cwd", "") // a pane with neither lock nor metadata left
	others := []string{"ws-hook-1b08f661f4b07fa9-3.meta.json", "ws-hook-1b08f661f4b07fa9-3.lock",
		"chat-delta-streamer-1b08f661f4b07fa9-3.lock", "ws-hook-5x.meta.json", "agent-1.meta.json",
		"ws-hook-3.meta.json.tmp", "old-ws-hook-3.log"}
	for _, name := range others {
		write(name, "{}")
	}
	held, err := os.Open(filepath.Join(dir, "ws-hook-5.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}

	// Panes 3, 4 and 8 lose their four files each, pane 12 its one.
	if n := PruneLegacyHookFiles(); n != 13 {
		t.Errorf("removed %d files, want 13", n)
	}
	want := map[string]bool{}
	for _, name := range others {
		want[name] = true
	}
	for _, n := range []string{"3", "4", "5", "6", "7", "8"} {
		want["ws-hook-"+n+".lock"] = true
	}
	for _, n := range []string{"5", "6", "7"} {
		for _, suffix := range []string{".meta.json", ".pid", ".log", ".cwd"} {
			want["ws-hook-"+n+suffix] = true
		}
	}
	entries, _ := os.ReadDir(dir)
	left := map[string]bool{}
	for _, e := range entries {
		left[e.Name()] = true
	}
	for name := range want {
		if !left[name] {
			t.Errorf("%s was removed", name)
		}
	}
	for name := range left {
		if !want[name] {
			t.Errorf("%s was kept", name)
		}
	}
	// Once that hook ends, the next prune takes its pane's files too.
	_ = held.Close()
	if n := PruneLegacyHookFiles(); n != 4 {
		t.Errorf("after the hook ended, removed %d, want 4", n)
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
