package hooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

// Hooks before #1399 named a pane's files by its bare number
// (ws-hook-<N>.meta.json, .pid, .lock, .log, .cwd). Nothing reads them as
// proof: a bare number names a pane on any tmux server. They are read only
// to explain a refusal, and pruned once their pane's agent and hook are both
// gone. The .lock files stay: an old binary may still open one to start a
// hook, and must lock the same file a later prune checks.

var legacyHookFile = regexp.MustCompile(`^ws-hook-(\d+)\.(meta\.json|pid|lock|log|cwd)$`)

// legacyPaneNumber is the bare number a pre-#1399 hook named paneID's files
// by, or "" for a pane id that has none.
func legacyPaneNumber(paneID string) string {
	n := strings.TrimPrefix(paneID, "%")
	if n == "" || strings.Trim(n, "0123456789") != "" {
		return ""
	}
	return n
}

// LegacyPaneOwner is the peer_id a pre-#1399 hook recorded for the pane
// numbered like paneID, or "". It is not proof that the peer owns the pane;
// it only says why a pane has no current metadata.
func LegacyPaneOwner(paneID string) string {
	n := legacyPaneNumber(paneID)
	if n == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(paneLogsDir(), "ws-hook-"+n+".meta.json"))
	if err != nil {
		return ""
	}
	var meta map[string]any
	if json.Unmarshal(raw, &meta) != nil {
		return ""
	}
	return stringValue(meta, "peer_id")
}

// PruneLegacyHookFiles removes each pre-#1399 pane's files, all but its
// .lock, once no hook holds that lock and the agent its metadata names has
// ended: while the agent lives, an old Stop hook may still respawn its hook
// from them. It returns how many files it removed.
func PruneLegacyHookFiles() int {
	dir := paneLogsDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	byPane := map[string][]string{}
	for _, e := range entries {
		if m := legacyHookFile.FindStringSubmatch(e.Name()); m != nil {
			byPane[m[1]] = append(byPane[m[1]], e.Name())
		}
	}
	removed := 0
	for n, names := range byPane {
		release, free := legacyLockFree(filepath.Join(dir, "ws-hook-"+n+".lock"))
		if !free {
			continue
		}
		if !legacyAgentGone(filepath.Join(dir, "ws-hook-"+n+".meta.json")) {
			release()
			continue
		}
		for _, name := range names {
			if strings.HasSuffix(name, ".lock") {
				continue
			}
			if os.Remove(filepath.Join(dir, name)) == nil {
				removed++
			}
		}
		release()
	}
	return removed
}

// legacyLockFree takes path's lock when no hook holds it (or there is no
// lock file), reporting whether the pane's files may go, and how to let the
// lock go after.
func legacyLockFree(path string) (func(), bool) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return func() {}, true
	}
	if err != nil {
		return func() {}, false
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		_ = f.Close()
		return func() {}, false
	}
	return func() { _ = f.Close() }, true
}

// legacyAgentGone reports whether the agent a legacy metadata file names has
// ended: its pid is not running, or is running with another start time than
// recorded (recycled). A missing or unreadable file names no agent, and
// leaves nothing to respawn from.
func legacyAgentGone(metaPath string) bool {
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return true
	}
	var meta map[string]any
	if json.Unmarshal(raw, &meta) != nil {
		return true
	}
	pid := intFromAny(meta["agent_pid"])
	if !pidAlive(pid) {
		return true
	}
	recorded := stringValue(meta, "agent_started")
	if recorded == "" {
		return false
	}
	started, ok := ProcessStartTime(pid)
	return ok && started != recorded
}
