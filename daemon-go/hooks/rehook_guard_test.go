package hooks

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// heldPane stands in for a running ws-hook on pane: it holds the pane's
// lock, records a live pid (a sleep) as the hook's, and writes metadata
// naming owner. It returns the stand-in process.
//
// The stand-in runs as "repowire ws-hook" (argv[0]) and is recorded as
// "<pid> <start time> <socket>", so it is what liveHookPID proves (#1399).
func heldPane(t *testing.T, id, owner string) *exec.Cmd {
	pane := testPane(id)
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	lock, err := os.OpenFile(wsHookPath(pane, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	hook := fakeWSHook(t)
	if err := writeHookPID(pane, hook.Process.Pid); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"peer_id": owner, "cwd": "/work/a", "display_name": "a", "backend": "claude-code",
		"tmux_socket": pane.Socket, "pane_id": pane.ID})
	if err := os.WriteFile(WSHookMetaPath(pane), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return hook
}

// exited reports whether the stand-in hook ended within a second.
func exited(hook *exec.Cmd) bool {
	done := make(chan struct{})
	go func() { _, _ = hook.Process.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(time.Second):
		return false
	}
}

// Replacing a healthy hook never stops one whose metadata names another
// peer (#703): the pane proof is the daemon's, the hook's own record has
// the last word on whose it is.
func TestReconcileLeavesAnotherPeersHookRunning(t *testing.T) {
	hook := heldPane(t, "%91", "repow-other")
	_, err := ReplaceWSHook(testPane("%91"), "repow-me", "me", "claude-code", "/work/a", 0, "")
	if err == nil || !strings.Contains(err.Error(), `recorded for peer "repow-other"`) {
		t.Fatalf("reconcile over another peer's hook = %v", err)
	}
	if exited(hook) {
		t.Fatal("another peer's hook was stopped")
	}
}

// A hook whose metadata names this peer is stopped to make way for the new
// one.
func TestReconcileStopsThisPeersHook(t *testing.T) {
	hook := heldPane(t, "%92", "repow-me")
	// The test itself keeps the lock, so the replacement never starts:
	// only the stop is under test here.
	_, _ = ReplaceWSHook(testPane("%92"), "repow-me", "me", "claude-code", "/work/a", 0, "")
	if !exited(hook) {
		t.Fatal("this peer's hook was not stopped")
	}
}

// A repair (a dead hook) is unchanged: it replaces a hook whose metadata
// names a stale peer id, which is what HOOK_PEERID_MISMATCH asks it to fix.
func TestRepairStillReplacesAMismatchedHook(t *testing.T) {
	hook := heldPane(t, "%93", "repow-stale")
	_, _ = ReconcileWSHook(testPane("%93"), "repow-me", "me", "claude-code", "/work/a", 0, "")
	if !exited(hook) {
		t.Fatal("the repair left the stale hook running")
	}
}

// The ws-hook names its binary's build on connect, once main has set it.
func TestConnectFrameCarriesTheBuild(t *testing.T) {
	old := Build
	t.Cleanup(func() { Build = old })
	Build = ""
	if _, ok := wsConnectFrame("a", "1", "claude-code", "/w", "%1", "tmux")["hook_build"]; ok {
		t.Fatal("a build with no version set")
	}
	Build = "0.23.8"
	if f := wsConnectFrame("a", "1", "claude-code", "/w", "%1", "tmux"); f["hook_build"] != "0.23.8" || f["hook_version"] != hookVersion {
		t.Fatalf("connect frame = %+v", f)
	}
}

// The ws-hook names its agent's runtime session from the pane's metadata,
// only while that metadata is its own agent's (#1550).
func TestTheWSHookNamesItsAgentsSession(t *testing.T) {
	hookTestEnvironment(t)
	pane := testPane("%94")
	_ = writeMetadata(pane, map[string]any{"peer_id": "repow-me", "hook_session_id": "s-1", "agent_pid": 41, sessionAgentPIDKey: 41})
	if got := agentRuntimeSession(pane, 41); got != "s-1" {
		t.Fatalf("own agent: %q", got)
	}
	// A reconnect relabels agent_pid; the session stays its own process's.
	_ = writeMetadata(pane, map[string]any{"peer_id": "repow-me", "hook_session_id": "s-1", "agent_pid": 42, sessionAgentPIDKey: 41})
	if got := agentRuntimeSession(pane, 42); got != "" {
		t.Fatalf("a relabelled agent_pid gave %q", got)
	}
	if got := agentRuntimeSession(pane, 42); got != "" {
		t.Fatalf("another agent's metadata gave %q", got)
	}
}
