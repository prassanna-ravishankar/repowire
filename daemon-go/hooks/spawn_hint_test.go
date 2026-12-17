package hooks

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

const testHintServer = "/nonexistent-repowire-test/tmux-0/default"

// queueHints writes hints for (cwd, codex), oldest first, each naming a pane.
func queueHints(t *testing.T, cwd string, panes ...string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(cwd + "::codex"))
	target := cachePath("spawn-hints", hex.EncodeToString(sum[:])[:16]+".json")
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	var queue []map[string]any
	for _, pane := range panes {
		hint := map[string]any{"circle": "c" + pane, "ts": float64(time.Now().Unix())}
		if pane != "" {
			hint["pane_id"], hint["tmux_socket"] = pane, testHintServer
		}
		queue = append(queue, hint)
	}
	raw, _ := json.Marshal(queue)
	if err := os.WriteFile(target, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return target
}

func queuedPanes(t *testing.T, target string) []string {
	t.Helper()
	raw, err := os.ReadFile(target)
	if os.IsNotExist(err) {
		return nil
	}
	var queue []map[string]any
	if err != nil || json.Unmarshal(raw, &queue) != nil {
		t.Fatalf("read queue: %v", err)
	}
	panes := []string{}
	for _, hint := range queue {
		panes = append(panes, stringValue(hint, "pane_id"))
	}
	return panes
}

// stubGone answers spawnHintPaneGone from gone and records what it was asked.
func stubGone(t *testing.T, gone ...string) *[]string {
	t.Helper()
	asked := &[]string{}
	previous := spawnHintPaneGone
	spawnHintPaneGone = func(p proto.Pane) bool {
		*asked = append(*asked, p.ID)
		for _, id := range gone {
			if id == p.ID {
				return true
			}
		}
		return false
	}
	t.Cleanup(func() { spawnHintPaneGone = previous })
	return asked
}

// #1531: two spawns into one path queue two hints. The runtime in the second
// spawn's pane takes its own, not the older one, and judges no other pane.
func TestARuntimeTakesItsOwnPanesSpawnHint(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	target := queueHints(t, cwd, "%22", "%24")
	asked := stubGone(t, "%22")

	hint := ConsumeSpawnHint(cwd, "codex", proto.Pane{ID: "%24"})
	if stringValue(hint, "pane_id") != "%24" {
		t.Fatalf("took %#v, want the hint for its own pane %%24", hint)
	}
	if got := queuedPanes(t, target); len(got) != 1 || got[0] != "%22" {
		t.Fatalf("queue = %v, want the other spawn's hint left", got)
	}
	if len(*asked) != 0 {
		t.Fatalf("a runtime that knows its pane judged other panes: %v", *asked)
	}
	// With no hint for its pane it takes none of the others'.
	if hint := ConsumeSpawnHint(cwd, "codex", proto.Pane{ID: "%30"}); hint != nil {
		t.Fatalf("pane %%30 took %#v", hint)
	}
}

// A hint that names no pane is still anyone's, so a runtime in a pane takes it.
func TestARuntimeInAPaneTakesAHintThatNamesNone(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	target := queueHints(t, cwd, "%22", "")
	stubGone(t)

	if hint := ConsumeSpawnHint(cwd, "codex", proto.Pane{ID: "%24"}); hint == nil || stringValue(hint, "pane_id") != "" {
		t.Fatalf("took %#v, want the paneless hint", hint)
	}
	if got := queuedPanes(t, target); len(got) != 1 || got[0] != "%22" {
		t.Fatalf("queue = %v", got)
	}
}

// A runtime whose pane is not known takes the oldest hint whose pane is still
// there; hints whose pane is gone are dropped as they are read, and the rest
// stay queued unread.
func TestARuntimeWithoutAPaneSkipsAndDropsGonePanes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	target := queueHints(t, cwd, "%20", "%22", "%24", "%26")
	asked := stubGone(t, "%20", "%22", "%26")

	if hint := ConsumeSpawnHint(cwd, "codex", proto.Pane{}); stringValue(hint, "pane_id") != "%24" {
		t.Fatalf("took %#v, want %%24, the oldest live pane's", hint)
	}
	if got := queuedPanes(t, target); len(got) != 1 || got[0] != "%26" {
		t.Fatalf("queue = %v, want only %%26 (unread) left", got)
	}
	if got := fmt.Sprint(*asked); got != "[%20 %22 %24]" {
		t.Fatalf("panes read = %s, want [%%20 %%22 %%24]", got)
	}

	// Every pane gone: nothing is taken, and the queue is cleared.
	target = queueHints(t, cwd, "%20", "%22")
	if hint := ConsumeSpawnHint(cwd, "codex", proto.Pane{}); hint != nil {
		t.Fatalf("took %#v from gone panes", hint)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("the gone hints are still queued (%v)", err)
	}
}

// A hint written before hints named their server is never judged gone: a
// reader could only ask its own server, which may not be the spawn's.
func TestAHintWithoutItsServerIsNeverJudgedGone(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	target := queueHints(t, cwd, "%22")
	raw, _ := json.Marshal([]map[string]any{{"circle": "old", "pane_id": "%22", "ts": float64(time.Now().Unix())}})
	if err := os.WriteFile(target, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	asked := stubGone(t, "%22")
	if hint := ConsumeSpawnHint(cwd, "codex", proto.Pane{}); stringValue(hint, "circle") != "old" {
		t.Fatalf("took %#v, want the unjudged hint", hint)
	}
	if len(*asked) != 0 {
		t.Fatalf("a hint without its server was judged on %v", *asked)
	}
}

// A runtime sure of its tmux pane leaves a rex block's hint; the Codex
// bridge, whose scan cannot see blocks, still takes it with the live claim
// among blocks, and leaves tmux panes' hints to their panes.
func TestALiveClaimAmongRexBlocksLeavesTmuxHints(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	target := queueHints(t, cwd, "%22", block)
	stubGone(t)
	if hint := ConsumeSpawnHint(cwd, "codex", proto.Pane{ID: "%40"}); hint != nil {
		t.Fatalf("pane %%40 took %#v", hint)
	}
	if hint := ConsumeLiveSpawnHint(cwd, "codex", proto.IsRexBlock); stringValue(hint, "pane_id") != block {
		t.Fatalf("took %#v, want the block's hint", hint)
	}
	if got := queuedPanes(t, target); len(got) != 1 || got[0] != "%22" {
		t.Fatalf("queue = %v, want the tmux pane's hint left", got)
	}
}
