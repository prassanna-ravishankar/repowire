package hooks

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Hooks before #1399 named a pane's files by its bare number
// (ws-hook-<N>.meta.json, .pid, .lock, .log, .cwd). Nothing reads them as
// proof: a bare number names a pane on any tmux server. They are read only
// to explain a refusal, and pruned by setup (PruneLegacyHookFiles).

var legacyHookFile = regexp.MustCompile(`^ws-hook-(\d+)\.(meta\.json|pid|lock|log|cwd)$`)

// LegacyQuiet is how long a legacy pane's files must sit untouched before a
// prune removes them: an old hook that wrote one recently may still be
// running from it.
const LegacyQuiet = time.Hour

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
// .lock, once nothing can still need them (#1473). Call it only when no old
// binary can run a hook: repowire setup, right after it pointed every hook
// at this binary, which never writes these files. Even then a running agent
// may hold an old hook config, so the check is passive and conservative. It
// takes no lock (an old SessionStart reads a failed flock as a live hook),
// and a pane's files go only when:
//   - every one of them is older than LegacyQuiet;
//   - the agent its metadata names has ended (its pid not running, or
//     running with another start time than recorded), or there is no
//     metadata file;
//   - the hook its .pid names has ended, or there is no .pid file.
//
// Any other read result (a read error, unparseable metadata) keeps the files.
// The .lock files stay: an old binary must lock the same inode a later check
// sees. It returns how many files it removed.
func PruneLegacyHookFiles(now time.Time) int {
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
		if !legacyPaneQuiet(dir, names, now) {
			continue
		}
		base := filepath.Join(dir, "ws-hook-"+n)
		if !legacyAgentEnded(base+".meta.json") || !legacyHookEnded(base+".pid") {
			continue
		}
		for _, name := range names {
			if strings.HasSuffix(name, ".lock") {
				continue
			}
			// Checked again just before it goes: a file an old hook
			// republished since the checks above is recent, and stays.
			if !legacyFileQuiet(filepath.Join(dir, name), now) {
				continue
			}
			if os.Remove(filepath.Join(dir, name)) == nil {
				removed++
			}
		}
	}
	return removed
}

// legacyPaneQuiet reports whether every one of a pane's files is a regular
// file older than LegacyQuiet at now.
func legacyPaneQuiet(dir string, names []string, now time.Time) bool {
	for _, name := range names {
		if !legacyFileQuiet(filepath.Join(dir, name), now) {
			return false
		}
	}
	return true
}

// legacyFileQuiet reports whether path is a regular file (not a FIFO a read
// would block on, a directory or a link) older than LegacyQuiet at now. A
// file it cannot stat is not known to be quiet.
func legacyFileQuiet(path string, now time.Time) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular() && now.Sub(info.ModTime()) >= LegacyQuiet
}

// legacyAgentEnded reports whether the agent a legacy metadata file names
// has ended. No file, an empty one, or one with no agent_pid names no agent.
// Unreadable or unparseable metadata, an agent_pid that is not a positive
// integer, or an agent whose pid runs with no start time recorded, has not
// ended.
func legacyAgentEnded(metaPath string) bool {
	raw, err := os.ReadFile(metaPath)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil {
		return false
	}
	if strings.TrimSpace(string(raw)) == "" {
		return true // written empty, it names no agent
	}
	var meta map[string]any
	if json.Unmarshal(raw, &meta) != nil {
		return false
	}
	pid := 0
	if v, named := meta["agent_pid"]; named {
		n, ok := v.(float64)
		if !ok || n <= 0 || n != float64(int(n)) {
			return false // names an agent it cannot read
		}
		pid = int(n)
	}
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

// legacyHookEnded reports whether the hook a legacy .pid file names (a bare
// pid) has ended. No file, or an empty one, names no hook. An unreadable or
// unparseable file, or a pid that runs (perhaps reused: it cannot be told),
// has not ended.
func legacyHookEnded(pidPath string) bool {
	raw, err := os.ReadFile(pidPath)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil {
		return false
	}
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return true // written empty, it names no process
	}
	pid, err := strconv.Atoi(text)
	if err != nil {
		return false
	}
	return !pidAlive(pid)
}
