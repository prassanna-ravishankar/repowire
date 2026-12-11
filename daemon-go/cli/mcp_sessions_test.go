package cli

import (
	"testing"
	"time"
)

const psSample = `  101     1 Wed Nov 25 18:28:16 2026     claude --dangerously-skip-permissions --resume abc
  102   101 Wed Nov 25 18:28:17 2026     /Users/someone/.local/bin/repowire mcp
  201     1 Fri Dec 11 01:28:57 2026     /Users/someone/.codex/packages/app-server-daemon/bin/codex app-server
  202   201 Fri Dec 11 01:28:59 2026     /Users/someone/.local/bin/repowire mcp
  301     1 Sun Dec  6 05:17:30 2026     claude
  302   301 Sun Dec  6 05:17:35 2026     /Users/someone/.local/bin/repowire mcp
  303   301 Sun Dec  6 05:17:35 2026     /Users/someone/.local/bin/repowire mcp --help
  304   301 Sun Dec  6 05:17:36 2026     /Users/someone/.local/bin/repowire ws-hook
  401     1 Sun Dec  6 05:17:30 2026     zsh
  402   401 Sun Dec  6 05:17:35 2026     repowire mcp
`

func TestDoctorFindsEachRuntimesMCPProxy(t *testing.T) {
	got := parseMCPProxies(psSample, time.UTC)
	want := []string{"Claude Code", "Codex", "Claude Code", "other"}
	if len(got) != len(want) {
		t.Fatalf("proxies = %+v", got)
	}
	for i, p := range got {
		if p.runtime != want[i] {
			t.Errorf("%d: runtime %s, want %s", i, p.runtime, want[i])
		}
	}
	if !got[2].started.Equal(time.Date(2026, 12, 6, 5, 17, 35, 0, time.UTC)) {
		t.Fatalf("started = %v", got[2].started)
	}
}

func TestDoctorCountsSessionsHoldingAnOlderToolList(t *testing.T) {
	proxies := parseMCPProxies(psSample, time.UTC)
	switchedAt := float64(time.Date(2026, 12, 8, 19, 44, 0, 0, time.UTC).Unix())
	current := map[string]any{"hash": "h1", "since": switchedAt}
	if got, want := staleListText(current, "h1", proxies), "warn: mcp sessions that listed their tools before "+time.Unix(int64(switchedAt), 0).Local().Format("2006-01-02 15:04")+": 2 Claude Code (each refreshes on its first call to a removed tool), 1 other (restart each to load the new tools)"; got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	// Before a switch: this build lists other tools, so every session will.
	if got, want := staleListText(current, "h2", proxies), "warn: this build lists other tools than the running daemon; after a switch to it, these sessions hold an older list: 2 Claude Code (each refreshes on its first call to a removed tool), 1 Codex (each keeps the mesh through the repowire CLI until it restarts: quit it, wait a minute for its thread to close, then resume it), 1 other (restart each to load the new tools)"; got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	if got := staleListText(map[string]any{"hash": "h1", "since": float64(0)}, "h1", proxies); got != "mcp sessions: 4 running, every one listed the current tools" {
		t.Fatalf("got %q", got)
	}
	if got := staleListText(nil, "h1", proxies); got != "mcp sessions: 4 running; the daemon does not report its tool set (it predates this check), so which hold an older list is unknown" {
		t.Fatalf("got %q", got)
	}
}
