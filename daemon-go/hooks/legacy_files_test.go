package hooks

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"syscall"
	"testing"
	"time"
)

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

// A pre-#1399 pane's files, all but its lock, go only when nothing can need
// them (#1473): all older than LegacyQuiet, the agent its metadata names
// ended (or none named), and the hook its .pid names ended (or none). Any
// other read keeps them, and nothing else in the directory is touched.
func TestPruneLegacyHookFilesKeepsWhatAnOldHookMayNeed(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := paneLogsDir()
	now := time.Now()
	old := now.Add(-2 * LegacyQuiet)
	write := func(name, body string, at time.Time) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	self := strconv.Itoa(os.Getpid())
	started, ok := ProcessStartTime(os.Getpid())
	if !ok {
		t.Skip("ps cannot read this process's start time")
	}
	const dead = "999999999"
	panes := map[string]struct{ meta, pid string }{
		"3":  {`{"agent_pid": ` + dead + `}`, dead},                                              // agent and hook ended
		"4":  {`{"agent_pid": ` + self + `, "agent_started": "Thu Jan  1 00:00:00 1970"}`, dead}, // agent pid reused
		"5":  {`{"agent_pid": ` + dead + `}`, self},                                              // hook still runs
		"6":  {`{"agent_pid": ` + self + `}`, dead},                                              // agent runs, no start recorded
		"7":  {`{"agent_pid": ` + self + `, "agent_started": "` + started + `"}`, dead},          // agent runs
		"8":  {`not json`, dead},                                                                 // unreadable metadata
		"9":  {``, ``},                                                                           // both empty: name nothing
		"10": {`{"agent_pid": ` + dead + `}`, `not a pid`},                                       // unreadable .pid
		"14": {`{"agent_pid": "unknown"}`, dead},                                                 // an agent_pid it cannot read
		"15": {`{"agent_pid": ` + dead + `}`, dead},                                              // a FIFO among its files
		"16": {`{"agent_pid": ` + dead + `}`, dead},                                              // a directory among its files
		"17": {`{"agent_pid": ` + dead + `}`, dead},                                              // metadata it may not read
	}
	for n, p := range panes {
		write("ws-hook-"+n+".meta.json", p.meta, old)
		write("ws-hook-"+n+".pid", p.pid, old)
		for _, suffix := range []string{".lock", ".log", ".cwd"} {
			write("ws-hook-"+n+suffix, "", old)
		}
	}
	write("ws-hook-11.meta.json", `{"agent_pid": `+dead+`}`, old) // recently written log
	write("ws-hook-11.log", "", now.Add(-time.Minute))
	write("ws-hook-12.cwd", "", old)                                                    // neither metadata nor pid left
	if err := os.Mkdir(filepath.Join(dir, "ws-hook-13.meta.json"), 0o700); err != nil { // metadata it cannot read
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(dir, "ws-hook-13.meta.json"), old, old); err != nil {
		t.Fatal(err)
	}
	for n, odd := range map[string]func(string) error{
		"15": func(p string) error { return syscall.Mkfifo(p, 0o600) },
		"16": func(p string) error { return os.Mkdir(p, 0o700) },
	} {
		p := filepath.Join(dir, "ws-hook-"+n+map[string]string{"15": ".log", "16": ".cwd"}[n])
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := odd(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(dir, "ws-hook-17.meta.json"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "ws-hook-17.meta.json"), 0o600) })
	others := []string{"ws-hook-1b08f661f4b07fa9-3.meta.json", "ws-hook-1b08f661f4b07fa9-3.pid",
		"chat-delta-streamer-1b08f661f4b07fa9-3.lock", "ws-hook-5x.meta.json", "agent-1.meta.json",
		"ws-hook-3.meta.json.tmp", "old-ws-hook-3.log"}
	for _, name := range others {
		write(name, "{}", old)
	}

	// Panes 3, 4 and 9 lose four files each, pane 12 its one.
	if got := PruneLegacyHookFiles(now); got != 13 {
		t.Errorf("removed %d files, want 13", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	sort.Strings(left)
	for _, n := range []string{"3", "4", "9", "12"} {
		for _, suffix := range []string{".meta.json", ".pid", ".log", ".cwd"} {
			if _, err := os.Stat(filepath.Join(dir, "ws-hook-"+n+suffix)); err == nil {
				t.Errorf("pane %s kept %s", n, suffix)
			}
		}
	}
	keep := append([]string{"ws-hook-3.lock", "ws-hook-4.lock", "ws-hook-9.lock", "ws-hook-11.log", "ws-hook-11.meta.json", "ws-hook-13.meta.json"}, others...)
	for _, n := range []string{"5", "6", "7", "8", "10", "14", "15", "16", "17"} {
		for _, suffix := range []string{".meta.json", ".pid", ".lock", ".log", ".cwd"} {
			keep = append(keep, "ws-hook-"+n+suffix)
		}
	}
	for _, name := range keep {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s was removed (left: %v)", name, left)
		}
	}
}
