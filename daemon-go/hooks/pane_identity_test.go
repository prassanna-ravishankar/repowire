package hooks

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"

	"github.com/repowire/repowire/daemon-go/birthcert"
	"github.com/repowire/repowire/daemon-go/internal/tmuxtest"
	"github.com/repowire/repowire/daemon-go/proto"
)

// twoServerPanes starts two tmux servers, each with one pane, and returns
// both panes: the same pane id (%0) on different servers, the 2026-12-15
// near miss (#1399).
func twoServerPanes(t *testing.T) (proto.Pane, proto.Pane) {
	t.Helper()
	panes := make([]proto.Pane, 2)
	for i := range panes {
		// Both follow the environment: a shim on PATH would pin every tmux,
		// the other server's included, to one socket.
		srv := tmuxtest.New(t, tmuxtest.FollowEnv())
		srv.Start("-s", "s", "sleep 60")
		id, err := srv.Run("display-message", "-p", "-t", "s:", "#{pane_id}")
		if err != nil {
			t.Fatal(err)
		}
		panes[i] = srvPane(srv, id)
	}
	if panes[0].ID != panes[1].ID || panes[0].Same(panes[1]) {
		t.Fatalf("want one pane id on two servers, got %+v and %+v", panes[0], panes[1])
	}
	return panes[0], panes[1]
}

// Every file a hook keeps for its pane is its own server's: the ws-hook's
// lock, pid and metadata, the chat streamer's, and the birth certificate.
func TestTwoServersKeepTheirOwnPaneState(t *testing.T) {
	a, b := twoServerPanes(t)
	t.Setenv("HOME", t.TempDir())

	for _, suffix := range []string{".lock", ".pid", ".meta.json"} {
		if pa, pb := wsHookPath(a, suffix), wsHookPath(b, suffix); pa == "" || pa == pb {
			t.Fatalf("ws-hook %s: %q and %q", suffix, pa, pb)
		}
	}
	if pa, pb := streamerPIDPath(a), streamerPIDPath(b); pa == "" || pa == pb {
		t.Fatalf("streamer pid: %q and %q", pa, pb)
	}
	if pa, pb := streamerLockPath(a), streamerLockPath(b); pa == "" || pa == pb {
		t.Fatalf("streamer lock: %q and %q", pa, pb)
	}

	if err := writeMetadata(a, map[string]any{"peer_id": "repow-a"}); err != nil {
		t.Fatal(err)
	}
	if got := ReadPaneRuntimeMetadata(b); len(got) != 0 {
		t.Fatalf("server B's pane reads server A's metadata: %v", got)
	}
	if got := ReadPaneRuntimeMetadata(a)["peer_id"]; got != "repow-a" {
		t.Fatalf("server A's pane metadata = %v", got)
	}
	ClearPaneRuntimeState(b)
	if got := ReadPaneRuntimeMetadata(a)["peer_id"]; got != "repow-a" {
		t.Fatal("clearing server B's pane removed server A's metadata")
	}

	writeBirthCertificate("claude-code", 4242, a, map[string]any{"nonce": "a"})
	writeBirthCertificate("claude-code", 4242, b, map[string]any{"nonce": "b"})
	if certs := birthcert.ForPID("claude-code", 4242); len(certs) != 2 {
		t.Fatalf("birth certificates = %v, want one per server's pane", certs)
	}
}

// A hook's pid record is proof only when it names the pane's own server, the
// process's start time, and a ws-hook. Anything less is never signalled.
func TestHookPIDIsProvenBeforeItIsSignalled(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	pane := testPane("%31")
	hook := fakeWSHook(t)
	pid := hook.Process.Pid
	started, ok := ProcessStartTime(pid)
	if !ok {
		t.Fatal("no start time for the stand-in hook")
	}
	record := func(line string) {
		t.Helper()
		if err := os.WriteFile(wsHookPath(pane, ".pid"), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p := strconv.Itoa(pid)

	record(p + "\t" + started + "\t" + pane.Socket + "\n")
	if got, ok := liveHookPID(pane); !ok || got != pid {
		t.Fatalf("a proven record = %d %v", got, ok)
	}
	for name, line := range map[string]string{
		"a bare pid, from before #1399": p + "\n",
		"another server's record":       p + "\t" + started + "\t/nonexistent-repowire-test/other/default\n",
		"another start time (recycled)": p + "\tMon Jan  1 00:00:00 2001\t" + pane.Socket + "\n",
	} {
		record(line)
		if _, ok := liveHookPID(pane); ok {
			t.Fatalf("%s proved a hook", name)
		}
		if signalHook(pane, syscall.SIGTERM) {
			t.Fatalf("%s was signalled", name)
		}
	}

	// A live process that is not a ws-hook, with an otherwise proven record.
	other := exec.Command("sleep", "30")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Process.Kill(); _, _ = other.Process.Wait() })
	otherStarted, ok := ProcessStartTime(other.Process.Pid)
	if !ok {
		t.Fatal("no start time for the other process")
	}
	record(strconv.Itoa(other.Process.Pid) + "\t" + otherStarted + "\t" + pane.Socket + "\n")
	if signalHook(pane, syscall.SIGTERM) {
		t.Fatal("a process that is not a ws-hook was signalled")
	}
	if exited(hook) || exited(other) {
		t.Fatal("an unproven record stopped a process")
	}
}

// Pane metadata is read only from the pane's own file, and only when it
// names that pane: neither a legacy bare-numbered file nor a file that
// records another server is read (#1399).
func TestPaneMetadataHasNoLegacyReads(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	pane := testPane("%7")
	write := func(path string, meta map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(meta)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	logs := filepath.Dir(WSHookMetaPath(pane))
	write(filepath.Join(logs, "ws-hook-7.meta.json"), map[string]any{"peer_id": "repow-legacy"})
	if err := os.WriteFile(filepath.Join(logs, "ws-hook-7.cwd"), []byte("/work/legacy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ReadPaneRuntimeMetadata(pane); len(got) != 0 {
		t.Fatalf("legacy files were read: %v", got)
	}

	for name, meta := range map[string]map[string]any{
		"no pane recorded":       {"peer_id": "repow-x"},
		"another server":         {"peer_id": "repow-x", "tmux_socket": "/nonexistent-repowire-test/other/default", "pane_id": "%7"},
		"another pane, same key": {"peer_id": "repow-x", "tmux_socket": pane.Socket, "pane_id": "%8"},
	} {
		write(WSHookMetaPath(pane), meta)
		if got := ReadPaneRuntimeMetadata(pane); len(got) != 0 {
			t.Fatalf("%s: read %v", name, got)
		}
	}
	if err := writeMetadata(pane, map[string]any{"peer_id": "repow-own"}); err != nil {
		t.Fatal(err)
	}
	if got := ReadPaneRuntimeMetadata(pane)["peer_id"]; got != "repow-own" {
		t.Fatalf("the pane's own metadata = %v", got)
	}
}

// A pane without a server, or without a pane id, has no hook state at all:
// the hook never falls back to a bare id.
func TestAPaneWithoutItsServerHasNoState(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, pane := range []proto.Pane{{ID: "%3"}, {Socket: testSocket}, {}} {
		if p := wsHookPath(pane, ".lock"); p != "" {
			t.Fatalf("%+v has hook state at %q", pane, p)
		}
		if p := streamerPIDPath(pane); p != "" {
			t.Fatalf("%+v has streamer state at %q", pane, p)
		}
		if err := writeMetadata(pane, map[string]any{"peer_id": "repow-x"}); err != nil {
			t.Fatal(err)
		}
	}
	if entries, _ := os.ReadDir(paneLogsDir()); len(entries) != 0 {
		t.Fatalf("hook state written without a key: %v", entries)
	}
}
