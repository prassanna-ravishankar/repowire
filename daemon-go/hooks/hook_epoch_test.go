package hooks

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

// lockingWSHook starts a stand-in ws-hook that holds pane's hook lock itself
// (so stopping it frees the lock, as for a real hook) and records it as the
// pane's hook. It returns once the lock is held.
func lockingWSHook(t *testing.T, pane proto.Pane) *exec.Cmd {
	t.Helper()
	lockPath := wsHookPath(pane, ".lock")
	// The test binary itself, run as "repowire ws-hook": a real binary keeps
	// the name it is given (an interpreter's launcher would exec again).
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	hook := exec.Command("/bin/bash", "-c", `exec -a "repowire ws-hook" "$0"`, self)
	hook.Env = append(os.Environ(), standInLockEnv+"="+lockPath)
	if err := hook.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hook.Process.Kill(); _, _ = hook.Process.Wait() })
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	for i := 0; ; i++ {
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			break // the stand-in holds it
		}
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		if i == 100 {
			t.Fatal("the stand-in hook never took the lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if out, _ := exec.Command("ps", "-o", "command=", "-p", strconv.Itoa(hook.Process.Pid)).Output(); !strings.HasPrefix(string(out), "repowire ws-hook") {
		t.Fatalf("the stand-in does not run as a ws-hook: %q", out)
	}
	if err := writeHookPID(pane, hook.Process.Pid); err != nil {
		t.Fatal(err)
	}
	return hook
}

type startedHook struct {
	epoch  string
	locked bool
}

// stubHookStart replaces every hook start for the test and records them.
func stubHookStart(t *testing.T) *[]startedHook {
	t.Helper()
	var mu sync.Mutex
	started := &[]startedHook{}
	previous := startHook
	startHook = func(_ proto.Pane, _, _, _, _ string, _ int, epoch string, lock *os.File) error {
		mu.Lock()
		defer mu.Unlock()
		*started = append(*started, startedHook{epoch: epoch, locked: lock != nil})
		return nil
	}
	t.Cleanup(func() { startHook = previous })
	return started
}

// sessionDaemon answers SessionStart's registration with peer repow-new and
// epoch (none when ""), and records offline reports.
func sessionDaemon(t *testing.T, epoch string) *[]map[string]any {
	t.Helper()
	var mu sync.Mutex
	offline := &[]map[string]any{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/peers" && r.Method == http.MethodPost:
			reply := map[string]any{"peer_id": "repow-new", "display_name": "project-claude-code", "circle": "0"}
			if epoch != "" {
				reply["hook_epoch"] = epoch
			}
			_ = json.NewEncoder(w).Encode(reply)
		case strings.HasSuffix(r.URL.Path, "/offline"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			body["path"] = r.URL.Path
			mu.Lock()
			*offline = append(*offline, body)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case r.URL.Path == "/peers":
			_ = json.NewEncoder(w).Encode(map[string]any{"peers": []any{}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	configureHookTestDaemon(t, server.URL)
	return offline
}

func stopped(hook *exec.Cmd) bool {
	done := make(chan struct{})
	go func() { _, _ = hook.Process.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(time.Second):
		return false
	}
}

// With an epoch from the daemon, SessionStart in a pane whose hook still
// runs starts the new hook without the lock and leaves the old one to the
// daemon's handover: nothing is signalled (#1399).
func TestSessionStartHandsOverWithAnEpoch(t *testing.T) {
	homeDir, binDir := hookTestEnvironment(t)
	t.Setenv("PATH", binDir+":/usr/bin:/bin")
	pane := testPane("%26")
	old := lockingWSHook(t, pane)
	_ = writeMetadata(pane, map[string]any{"peer_id": "repow-old", "cwd": homeDir, "backend": "claude-code", "hook_epoch": "e-old"})
	offline := sessionDaemon(t, "e-new")
	started := stubHookStart(t)

	handleSession(map[string]any{"hook_event_name": "SessionStart", "session_id": "session-2", "cwd": homeDir}, "claude-code", false)

	if len(*started) != 1 || (*started)[0].epoch != "e-new" || (*started)[0].locked {
		t.Fatalf("hook starts = %+v, want one with the new epoch and no lock", *started)
	}
	if stopped(old) {
		t.Fatal("the old hook was signalled; the handover retires it")
	}
	if got := stringValue(ReadPaneRuntimeMetadata(pane), "hook_epoch"); got != "e-new" {
		t.Fatalf("pane metadata epoch = %q", got)
	}
	if len(*offline) != 1 || (*offline)[0]["path"] != "/peers/repow-old/offline" || (*offline)[0]["reason"] != "pane_takeover" {
		t.Fatalf("offline reports = %v, want the prior peer's takeover", *offline)
	}
}

// Without an epoch (a daemon older than #1399), the old hook is stopped as
// before, proven by its pid record, and the new one starts with the lock.
func TestSessionStartWithoutAnEpochStopsTheProvenOldHook(t *testing.T) {
	homeDir, binDir := hookTestEnvironment(t)
	t.Setenv("PATH", binDir+":/usr/bin:/bin")
	pane := testPane("%26")
	old := lockingWSHook(t, pane)
	_ = writeMetadata(pane, map[string]any{"peer_id": "repow-old", "cwd": homeDir, "backend": "claude-code"})
	sessionDaemon(t, "")
	started := stubHookStart(t)

	handleSession(map[string]any{"hook_event_name": "SessionStart", "session_id": "session-2", "cwd": homeDir}, "claude-code", false)

	if !stopped(old) {
		t.Fatal("the proven old hook was left running without an epoch")
	}
	if len(*started) != 1 || (*started)[0].epoch != "" || !(*started)[0].locked {
		t.Fatalf("hook starts = %+v, want one holding the lock", *started)
	}
}

// A rehook with an epoch leaves a hook still holding the pane to the
// handover too; without one it stops the proven hook first.
func TestRehookWithAnEpochDoesNotSignal(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	pane := testPane("%27")
	old := lockingWSHook(t, pane)
	started := stubHookStart(t)
	if ok, err := ReconcileWSHook(pane, "repow-me", "me", "claude-code", "/work/a", 0, "e-rehook"); err != nil || !ok {
		t.Fatalf("rehook = %v %v", ok, err)
	}
	if stopped(old) {
		t.Fatal("a rehook with an epoch signalled the running hook")
	}
	if len(*started) != 1 || (*started)[0].epoch != "e-rehook" || (*started)[0].locked {
		t.Fatalf("hook starts = %+v", *started)
	}
	if got := stringValue(ReadPaneRuntimeMetadata(pane), "hook_epoch"); got != "e-rehook" {
		t.Fatalf("pane metadata epoch = %q", got)
	}

	if ok, err := ReconcileWSHook(pane, "repow-me", "me", "claude-code", "/work/a", 0, ""); err != nil || !ok {
		t.Fatalf("rehook without an epoch = %v %v", ok, err)
	}
	if !stopped(old) {
		t.Fatal("a rehook without an epoch left the proven hook running")
	}
}

// A hook a newer one replaced leaves the newer one's pane state alone when it
// exits; the current hook, and one without an epoch, clear it.
func TestAReplacedHookLeavesTheNewerOnesState(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	pane := testPane("%28")
	write := func() {
		t.Helper()
		if err := writeMetadata(pane, map[string]any{"peer_id": "repow-x", "hook_epoch": "e-new"}); err != nil {
			t.Fatal(err)
		}
	}
	write()
	clearOwnPaneState(pane, "e-old")
	if got := stringValue(ReadPaneRuntimeMetadata(pane), "hook_epoch"); got != "e-new" {
		t.Fatal("a replaced hook cleared the newer hook's state")
	}
	for _, epoch := range []string{"e-new", ""} {
		write()
		clearOwnPaneState(pane, epoch)
		if len(ReadPaneRuntimeMetadata(pane)) != 0 {
			t.Fatalf("a hook with epoch %q left its state", epoch)
		}
	}
}

// A ws-hook's offline report carries its epoch, so the daemon can ignore one
// from a replaced hook; other reporters send none.
func TestAnOfflineReportCarriesTheHooksEpoch(t *testing.T) {
	_, _ = hookTestEnvironment(t)
	offline := sessionDaemon(t, "")
	markOffline("repow-x", "agent_exited", "ws_hook", "gone", "%26", 0, "e-1")
	markOffline("repow-y", "session_end", "session_end_hook", "end", "%26", 0, "")
	if len(*offline) != 2 || (*offline)[0]["hook_epoch"] != "e-1" {
		t.Fatalf("offline reports = %v", *offline)
	}
	if _, sent := (*offline)[1]["hook_epoch"]; sent {
		t.Fatal("a report without an epoch sent one")
	}
}
