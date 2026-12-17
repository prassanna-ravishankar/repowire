package service

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

// fakeRex is a rex on $REX_BIN_DIR answering from files a test rewrites:
// block inspection from rexcmd's fixtures, block processes from proc (empty:
// the call fails), whoami from who (empty: no server). Every call is logged.
type fakeRex struct{ dir, proc, who, calls string }

func fakeRexBin(t *testing.T) fakeRex {
	t.Helper()
	dir := t.TempDir()
	f := fakeRex{dir: dir, proc: filepath.Join(dir, "proc.json"), who: filepath.Join(dir, "who.json"), calls: filepath.Join(dir, "calls.log")}
	view, _ := os.ReadFile("../rexcmd/testdata/session.json")
	proc, _ := os.ReadFile("../rexcmd/testdata/process.json")
	for path, body := range map[string][]byte{filepath.Join(dir, "view.json"): view, f.proc: proc, f.who: nil} {
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := `#!/bin/sh
d="` + dir + `"
echo "$*" >> "$d/calls.log"
for a in "$@"; do
  case "$a" in
    whoami) [ -s "$d/who.json" ] || { echo "Error: no Rex server is running" >&2; exit 1; }; cat "$d/who.json"; exit 0;;
    inspect) cat "$d/view.json"; exit 0;;
    process) [ -s "$d/proc.json" ] || { echo "Error: request timed out" >&2; exit 1; }; cat "$d/proc.json"; exit 0;;
  esac
done
echo "Error: unexpected call: $*" >&2; exit 2
`
	if err := os.WriteFile(filepath.Join(dir, "rex"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REX_BIN_DIR", dir)
	return f
}

func (f fakeRex) set(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f fakeRex) closed() bool {
	calls, _ := os.ReadFile(f.calls)
	return strings.Contains(string(calls), "block.close")
}

// A block rex does not answer for is a retryable refusal: no proof, nothing
// stopped, and a refusal that says so, never a place proven not to be the
// peer's. That holds for a block this daemon spawned and marked, and for a
// peer with no agent pid to contain (a Codex thread), whichever rex call
// fails (Codex review of #1487, rounds 4 and 5).
func TestARexBlockRexDoesNotAnswerForIsARetryableRefusal(t *testing.T) {
	const block, server = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac", "unix:///run/rex/server.sock"
	const who = `{"endpoint":"` + server + `","started_at":"2026-12-17T00:28:32.321815Z"}`
	rex := fakeRexBin(t)
	rex.set(t, rex.who, who)
	rexServer.Lock()
	rexServer.address = ""
	rexServer.Unlock()
	t.Cleanup(func() { rexServer.Lock(); rexServer.address = ""; rexServer.Unlock() })
	plug := NewRexContainer()
	ev := plug.Probe(block)
	if ev == nil || ev.Epoch == 0 || ev.RootPID == 0 {
		t.Fatalf("a block rex answers for: %+v", ev)
	}
	own := NewFileOwnership("test-host", plug.Probe)
	svc := NewSpawnService(plug, own, nil, nil)
	own.MarkSpawned(LocalPane(block), ev.Epoch)
	if !own.IsSpawned(LocalPane(block)) {
		t.Fatal("the mark does not prove its block while rex answers")
	}
	socket := server
	peer := &proto.Peer{PeerID: "repow-x", Backend: proto.AgentCodex, PaneID: &[]string{block}[0], TmuxSocket: &socket}
	proc, _ := os.ReadFile("../rexcmd/testdata/process.json")

	for _, c := range []struct{ name, who, proc string }{
		{"no server instance", "", string(proc)},
		{"the block's processes unread", who, ""},
		{"the block's processes unreadable", who, `{"child": "not an object"`},
	} {
		rex.set(t, rex.who, c.who)
		rex.set(t, rex.proc, c.proc)
		if own.IsSpawned(LocalPane(block)) {
			t.Errorf("%s: the mark still proves the block", c.name)
		}
		stop := svc.StopProven(NewProcessControl(), peer, "")
		if stop.Stopped || stop.Proof.OK || !stop.Proof.Retryable || stop.Proof.ErrCode != "rex_unavailable" || stop.Proof.PaneID != block {
			t.Errorf("%s: %+v", c.name, stop)
		}
		if rex.closed() {
			t.Fatalf("%s: the block was closed", c.name)
		}
	}
}

// The rex launch script execs its command through sh -c, as tmux's
// respawn-pane runs it: a simple launch line replaces the shell, so the agent
// is the block's root process and restart can signal it (Codex review of
// #1487, round 5).
func TestTheRexLaunchScriptMakesTheAgentTheRoot(t *testing.T) {
	script := filepath.Join(t.TempDir(), "repowire-rex-launch-test.sh")
	if err := os.WriteFile(script, []byte(rexLaunchScript(commandWithEnv("sleep 30", map[string]string{"REPOWIRE_X": "a b"}))), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", script)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	var argv []string
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if argv, _ = NewProcessControl().Args(cmd.Process.Pid); len(argv) > 0 && filepath.Base(argv[0]) == "sleep" {
			break
		}
	}
	if len(argv) == 0 || filepath.Base(argv[0]) != "sleep" {
		t.Fatalf("the launched process runs %q, want the command itself", argv)
	}
	if _, err := os.Stat(script); !os.IsNotExist(err) {
		t.Fatalf("the script holding the launch env is still there: %v", err)
	}
}

// launchContainer is a plug whose launch runs under server instance epoch.
type launchContainer struct {
	stopContainer
	result SpawnResult
}

func (c *launchContainer) Launch(SpawnConfig) (SpawnResult, error) { return c.result, nil }

// A launch's server instance reaches both proofs of the place: the spawned
// mark and the durable record prove the block under that instance only.
func TestARexLaunchKeysItsProofOnItsServerInstance(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	const block, epoch = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac", 1797500000.25
	rexServer.Lock()
	rexServer.address = "unix:///run/rex/server.sock"
	rexServer.Unlock()
	t.Cleanup(func() { rexServer.Lock(); rexServer.address = ""; rexServer.Unlock() })
	ct := &launchContainer{stopContainer: stopContainer{evidence: map[string]*PlaceEvidence{}}, result: SpawnResult{PaneID: block, Epoch: epoch}}
	own := NewFileOwnership("test-host", ct.Probe)
	svc := NewSpawnService(ct, own, nil, nil)
	if _, err := svc.Launch(SpawnConfig{Path: t.TempDir(), Circle: "c", Backend: proto.AgentCodex}); err != nil {
		t.Fatal(err)
	}
	if rec := own.loadLocked()[block]; rec.ServerEpoch != epoch {
		t.Fatalf("record %+v, want server instance %v", rec, epoch)
	}
	ct.evidence[block] = &PlaceEvidence{Kind: "rex", PlaceID: block, Epoch: epoch}
	if !own.IsSpawned(LocalPane(block)) {
		t.Fatal("the mark does not prove the block under the instance it was launched in")
	}
}

// A rex spawn's hint names the block's server, so the Codex bridge registers
// it where proof can find it; a tmux spawn's hint is as it was before rex.
func TestOnlyARexHintNamesItsServer(t *testing.T) {
	t.Setenv("REPOWIRE_CACHE_DIR", t.TempDir())
	const block, server = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac", "unix:///run/rex/server.sock"
	rexServer.Lock()
	rexServer.address = server
	rexServer.Unlock()
	t.Cleanup(func() { rexServer.Lock(); rexServer.address = ""; rexServer.Unlock() })
	for pane, want := range map[string]any{block: server, "%5": nil} {
		path := t.TempDir()
		writeHint(path, string(proto.AgentCodex), "c", pane, nil, nil, false)
		hint := readHintQueue(hintPath(path, string(proto.AgentCodex)))
		if len(hint) != 1 || hint[0]["tmux_socket"] != want {
			t.Errorf("%s: hint %v, want tmux_socket %v", pane, hint, want)
		}
	}
}
