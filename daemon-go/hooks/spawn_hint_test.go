package hooks

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

const testHintServer = "/nonexistent-repowire-test/tmux-0/default"

// queueHints writes hints for (cwd, codex), oldest first, each naming a pane.
func queueHints(t *testing.T, cwd string, panes ...string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(resolvedPath(t, cwd) + "::codex"))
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

// A runtime sure of its tmux pane leaves rex blocks' hints. The Codex bridge,
// whose scan cannot see blocks, takes the oldest block's hint first come,
// judging none: skipping a gone block's would hand a thread started by hand
// a live spawn's hint. Tmux panes' hints stay for their panes.
func TestAFirstComeClaimAmongRexBlocksJudgesNone(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	const gone, live = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac", "block:02b38fc0-9b1c-7bfd-a451-19f8447bbcbd"
	target := queueHints(t, cwd, "%22", gone, live)
	asked := stubGone(t, gone)
	if hint := ConsumeSpawnHint(cwd, "codex", proto.Pane{ID: "%40"}); hint != nil {
		t.Fatalf("pane %%40 took %#v", hint)
	}
	if hint := ConsumeFirstSpawnHint(cwd, "codex", "thread", proto.IsRexBlock); stringValue(hint, "pane_id") != gone {
		t.Fatalf("took %#v, want the oldest block's hint", hint)
	}
	if len(*asked) != 0 {
		t.Fatalf("the first-come claim judged %v", *asked)
	}
	if got := fmt.Sprint(queuedPanes(t, target)); got != "[%22 "+live+"]" {
		t.Fatalf("queue = %s", got)
	}
}

// A hint the daemon queues while a claim is judging the queue survives the
// claim's write-back: the claim applies its verdicts under the lock, to the
// queue as it is by then.
func TestAHintQueuedDuringAClaimSurvivesIt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	target := queueHints(t, cwd, "%20", "%24")
	previous := spawnHintPaneGone
	spawnHintPaneGone = func(p proto.Pane) bool {
		if p.ID == "%20" { // while %20 is judged, a new spawn queues %30
			raw, _ := os.ReadFile(target)
			var queue []map[string]any
			_ = json.Unmarshal(raw, &queue)
			queue = append(queue, map[string]any{"circle": "new", "pane_id": "%30", "tmux_socket": testHintServer, "ts": float64(time.Now().Unix())})
			raw, _ = json.Marshal(queue)
			_ = os.WriteFile(target, raw, 0o600)
			return true
		}
		return false
	}
	t.Cleanup(func() { spawnHintPaneGone = previous })

	if hint := ConsumeSpawnHint(cwd, "codex", proto.Pane{}); stringValue(hint, "pane_id") != "%24" {
		t.Fatalf("took %#v, want %%24", hint)
	}
	if got := fmt.Sprint(queuedPanes(t, target)); got != "[%30]" {
		t.Fatalf("queue = %s, want the hint queued during the claim kept", got)
	}
}

// `repowire hook spawn-hint` is how Pi claims its hint (#1542): it prints the
// hint for the caller's own pane and leaves the rest queued, by the same rule
// as every Go reader, where Pi's own reader used to take the whole queue.
func TestTheSpawnHintCommandClaimsTheCallersPane(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TMUX", testSocket+",1,0")
	t.Setenv("TMUX_PANE", "%24")
	cwd := t.TempDir()
	sum := sha256.Sum256([]byte(resolvedPath(t, cwd) + "::pi"))
	target := cachePath("spawn-hints", hex.EncodeToString(sum[:])[:16]+".json")
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	now := float64(time.Now().Unix())
	raw, _ := json.Marshal([]map[string]any{
		{"circle": "first", "pane_id": "%22", "ts": now},
		{"circle": "second", "role": "orchestrator", "pane_id": "%24", "ts": now},
	})
	if err := os.WriteFile(target, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	stubGone(t)

	out := captureStdout(t, func() {
		if code := Run([]string{"spawn-hint", "--backend", "pi", "--path", cwd}); code != 0 {
			t.Fatalf("exit %d", code)
		}
	})
	var hint map[string]any
	if err := json.Unmarshal([]byte(out), &hint); err != nil || hint["role"] != "orchestrator" || hint["pane_id"] != "%24" {
		t.Fatalf("printed %q (%v), want pane %%24's hint", out, err)
	}
	queue, _ := os.ReadFile(target)
	if !strings.Contains(string(queue), `"first"`) || strings.Contains(string(queue), `"second"`) {
		t.Fatalf("queue = %s, want only the other spawn's hint left", queue)
	}
	if out := captureStdout(t, func() { Run([]string{"spawn-hint", "--backend", "pi", "--path", cwd}) }); strings.TrimSpace(out) != "null" {
		t.Fatalf("with no hint for its pane it printed %q, want null", out)
	}
}

// The daemon keys a hint by its path with symlinks resolved; a runtime that
// reaches the project through a symlink (/tmp on macOS) still finds it.
func TestAHintIsFoundThroughASymlinkedPath(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	queueHints(t, resolved, "%24")
	stubGone(t)
	if hint := ConsumeSpawnHint(link, "codex", proto.Pane{ID: "%24"}); hint == nil {
		t.Fatal("the hint was not found through the symlink")
	}
}

// resolvedPath is path as the daemon keys its hints (service.NormPath).
func resolvedPath(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = previous }()
	fn()
	w.Close()
	out, _ := io.ReadAll(r)
	return string(out)
}

// Two tmux servers can each have a pane %24: a runtime takes only the hint
// for its pane on its server. A hint or a reader that names no server still
// matches by id alone, as before hints named one.
func TestASpawnHintMatchesThePanesServerToo(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	target := queueHints(t, cwd, "%24")
	raw, _ := os.ReadFile(target)
	var queue []map[string]any
	_ = json.Unmarshal(raw, &queue)
	queue[0]["tmux_socket"] = "/tmp/tmux-501/other"
	raw, _ = json.Marshal(queue)
	if err := os.WriteFile(target, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	stubGone(t)
	if hint := ConsumeSpawnHint(cwd, "codex", proto.Pane{Socket: "/tmp/tmux-501/default", ID: "%24"}); hint != nil {
		t.Fatalf("%%24 on another server took %#v", hint)
	}
	if hint := ConsumeSpawnHint(cwd, "codex", proto.Pane{ID: "%24"}); hint == nil {
		t.Fatal("a reader that names no server must still match by id")
	}
	queueHints(t, cwd, "%24") // names testHintServer
	if hint := ConsumeSpawnHint(cwd, "codex", proto.Pane{Socket: testHintServer, ID: "%24"}); hint == nil {
		t.Fatal("%24 on its own server did not take its hint")
	}
}

// A Pi outside any pane is not a spawn's runtime: it prints null and leaves
// the hints queued for the spawned runtimes they address.
func TestTheSpawnHintCommandOutsideAPaneTakesNothing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	t.Setenv("REX_BLOCK", "")
	noTmux := t.TempDir()
	if err := os.WriteFile(filepath.Join(noTmux, "tmux"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", noTmux+string(os.PathListSeparator)+os.Getenv("PATH"))
	cwd := t.TempDir()
	sum := sha256.Sum256([]byte(resolvedPath(t, cwd) + "::pi"))
	target := cachePath("spawn-hints", hex.EncodeToString(sum[:])[:16]+".json")
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal([]map[string]any{{"circle": "spawned", "role": "orchestrator", "pane_id": "%24", "ts": float64(time.Now().Unix())}})
	if err := os.WriteFile(target, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	stubGone(t)
	if out := captureStdout(t, func() { Run([]string{"spawn-hint", "--backend", "pi", "--path", cwd}) }); strings.TrimSpace(out) != "null" {
		t.Fatalf("outside a pane it printed %q, want null", out)
	}
	if left, _ := os.ReadFile(target); !strings.Contains(string(left), "orchestrator") {
		t.Fatalf("the spawned runtime's hint was taken: %s", left)
	}
}
