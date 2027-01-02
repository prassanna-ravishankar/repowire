package service

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/hooks"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/rexcmd"
)

// fakeRex is a rex on $REX_BIN_DIR answering from files a test rewrites:
// block inspection from view (empty: rex says the block is not found), block
// processes from proc (empty: the call fails), whoami from who (empty: no
// server). block.close succeeds. Every call is logged.
type fakeRex struct{ dir, view, proc, who, calls string }

func fakeRexBin(t *testing.T) fakeRex {
	t.Helper()
	dir := t.TempDir()
	f := fakeRex{dir: dir, view: filepath.Join(dir, "view.json"), proc: filepath.Join(dir, "proc.json"), who: filepath.Join(dir, "who.json"), calls: filepath.Join(dir, "calls.log")}
	view, _ := os.ReadFile("../rexcmd/testdata/session.json")
	proc, _ := os.ReadFile("../rexcmd/testdata/process.json")
	for path, body := range map[string][]byte{f.view: view, f.proc: proc, f.who: nil} {
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := `#!/bin/sh
d="` + dir + `"
echo "$*" >> "$d/calls.log"
# writes: rex accepts the block write; with takes, the placeholder runs the
# script, whose first act is removing itself; with write-fails, the call
# errors after that.
case "$*" in *" write "*) [ -e "$d/writes" ] || { echo "Error: unexpected call: $*" >&2; exit 2; }
  if [ -e "$d/takes" ]; then for last; do :; done; f=$(printf %s "$last" | sed -E 's/.*"data":"([^"\\]*).*/\1/'); rm -f "$f"; fi
  [ -e "$d/write-fails" ] && { echo "Error: request timed out" >&2; exit 1; }; exit 0;; esac
# default-empty: the daemon's own (default) server has no blocks; a server
# named with -S answers as configured.
case "$*" in *" -S "*) ;; *) [ -e "$d/default-empty" ] && { case "$*" in *inspect*) echo 'Error: session target "block:x" not found: no open block has ID "block:x"' >&2; exit 1;; esac; };; esac
for a in "$@"; do
  case "$a" in
    ls) cat "$d/ls.json"; exit 0;;
    whoami) [ -s "$d/who.json" ] || { echo "Error: no Rex server is running" >&2; exit 1; }; cat "$d/who.json"; exit 0;;
    inspect) [ -s "$d/view.json" ] || { echo 'Error: session target "block:x" not found: no open block has ID "block:x"' >&2; exit 1; }; cat "$d/view.json"; exit 0;;
    block.close) exit 0;;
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
	ResetRexServerAddress()
	t.Cleanup(ResetRexServerAddress)
	plug := NewRexContainer()
	ev := rexProbe(plug, block)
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

// The rex launch script execs a simple launch line itself, so the agent is
// the block's root process on every sh (dash does not exec the last command
// of sh -c: CI's Ubuntu failed the r5 script) and restart can signal it
// (Codex review of #1487, rounds 5 and 6). A compound line still runs,
// through sh -c.
func TestTheRexLaunchScriptMakesTheAgentTheRoot(t *testing.T) {
	// Whether a shell execs the last command of sh -c varies (macOS's dash
	// does, Ubuntu's does not), so the script's own line is pinned too.
	if got, want := rexLaunchScript("env A=b sleep 30"), "rm \"$0\" || exit 1\nexec env A=b sleep 30\n"; got != want {
		t.Fatalf("launch script %q, want %q", got, want)
	}
	if got, want := rexLaunchScript("true && sleep 30"), "rm \"$0\" || exit 1\nexec sh -c 'true && sleep 30'\n"; got != want {
		t.Fatalf("launch script %q, want %q", got, want)
	}
	var shells []string
	for _, sh := range []string{"/bin/sh", "/bin/dash", "/bin/bash"} {
		if _, err := os.Stat(sh); err == nil {
			shells = append(shells, sh)
		}
	}
	for _, sh := range shells {
		for _, c := range []struct {
			command  string
			rootIsIt bool
		}{
			{commandWithEnv("sleep 30", map[string]string{"REPOWIRE_X": "a b"}), true},
			{"sleep 30", true},
			{"true && sleep 30", false},
		} {
			script := filepath.Join(t.TempDir(), "repowire-rex-launch-test.sh")
			if err := os.WriteFile(script, []byte(rexLaunchScript(c.command)), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(sh, script)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			proc := NewProcessControl()
			var argv []string
			for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				if argv, _ = proc.Args(cmd.Process.Pid); len(argv) > 0 && filepath.Base(argv[0]) == "sleep" {
					break
				}
				if !c.rootIsIt && len(argv) > 0 && strings.Contains(strings.Join(argv, " "), "sleep 30") {
					break // the shell running the compound line
				}
			}
			isIt := len(argv) > 0 && filepath.Base(argv[0]) == "sleep"
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			if isIt != c.rootIsIt {
				t.Errorf("%s %q: the launched process runs %q, root is the command: %v, want %v", sh, c.command, argv, isIt, c.rootIsIt)
			}
			if _, err := os.Stat(script); !os.IsNotExist(err) {
				t.Errorf("%s %q: the script holding the launch env is still there: %v", sh, c.command, err)
			}
		}
	}
}

// Only a line that is certainly one simple command is exec'd directly;
// anything that cannot be classified for certain goes through sh -c.
func TestOnlyACertainlySimpleLineIsExecdDirectly(t *testing.T) {
	for command, simple := range map[string]bool{
		"codex --yolo":                             true,
		"/opt/bin/claude --model opus-4":           true,
		"env REPOWIRE_X='a b' codex":               true,
		"claude --append-system-prompt 'be terse'": true,
		"env A=1 B=x/y:z@w%v+u,t codex resume a-b": true,
		"FOO=1 codex":                              false, // an assignment first
		`codex "a b"`:                              false, // double quotes
		"codex $HOME":                              false,
		"codex ${X}":                               false,
		"codex *.md":                               false, // a glob
		"codex file?":                              false,
		"codex [ab]":                               false,
		"codex &":                                  false, // a trailing &
		"codex\nrm -rf x":                          false, // a newline
		"codex 'a\nb'":                             false,
		"cd x && codex":                            false,
		"codex; true":                              false,
		"codex | tee log":                          false,
		"codex > log":                              false,
		"codex `id`":                               false,
		"codex $(id)":                              false,
		`codex a\ b`:                               false,
		"'codex' x":                                false, // a quoted program
		"codex 'unterminated":                      false,
		"exec codex":                               false, // a shell word
		"cd /tmp":                                  false,
		"{ codex; }":                               false,
		"":                                         false,
		"   ":                                      false,
		"codex ~/x":                                false, // tilde expansion
	} {
		if got := simpleCommand(command); got != simple {
			t.Errorf("simpleCommand(%q) = %v, want %v", command, got, simple)
		}
	}
}

// A block rex says does not exist is gone, not unreadable: kill closes the
// identity and restart takes its gone path (Codex review of #1487, round 6).
func TestABlockRexSaysIsGoneIsGone(t *testing.T) {
	const block, server = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac", "unix:///run/rex/server.sock"
	rex := fakeRexBin(t)
	rex.set(t, rex.who, `{"endpoint":"`+server+`","started_at":"2026-12-17T00:28:32.321815Z"}`)
	rex.set(t, rex.view, "")
	if ev, err := rexEvidence(block); ev != nil || err != nil {
		t.Fatalf("a block rex says is not found: %+v %v, want gone", ev, err)
	}
	socket := server
	peer := &proto.Peer{PeerID: "repow-x", Backend: proto.AgentCodex, PaneID: &[]string{block}[0], TmuxSocket: &socket}
	plug := NewRexContainer()
	svc := NewSpawnService(plug, NewFileOwnership("test-host", plug.Probe), nil, nil)
	if proof := svc.DestructivePaneProof(NewProcessControl(), peer); proof.OK || proof.Retryable {
		t.Fatalf("proof for a gone block: %+v, want a plain refusal", proof)
	}
}

// A proven rex block is closed only while the server instance its proof was
// judged under still holds it, read again at the close (Codex review of
// #1487, round 6).
func TestARexBlockIsClosedOnlyUnderItsProvenInstance(t *testing.T) {
	const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	rex := fakeRexBin(t)
	rex.set(t, rex.who, `{"endpoint":"unix:///run/rex/server.sock","started_at":"2026-12-17T00:28:32Z"}`)
	plug := NewRexContainer()
	svc := NewSpawnService(plug, NewFileOwnership("test-host", plug.Probe), nil, nil)
	proven := rexProbe(plug, block)
	if proven == nil {
		t.Fatal("no evidence for the block")
	}
	rex.set(t, rex.who, `{"endpoint":"unix:///run/rex/server.sock","started_at":"2026-12-17T03:00:00Z"}`)
	if svc.StopPlace(block, proven) || rex.closed() {
		t.Fatal("closed a block a restarted server restored")
	}
	if svc.StopPlace(block, nil) || rex.closed() {
		t.Fatal("closed a rex block with no proven instance")
	}
	if plug.Stop(block) || svc.Container().Stop(block) || rex.closed() {
		t.Fatal("rex closed a block by id alone")
	}
	rex.set(t, rex.who, `{"endpoint":"unix:///run/rex/server.sock","started_at":"2026-12-17T00:28:32Z"}`)
	if plug.Stop(block) || rex.closed() {
		t.Fatal("rex closed a block by id alone, under its proven instance")
	}
	if !svc.StopPlace(block, proven) || !rex.closed() {
		t.Fatal("did not close the block under the instance it was proven in")
	}
}

// rexClose is the only code that closes a rex block, and StopPlace the only
// caller of it: no caller, now or later, closes a block without the evidence
// it was proven on (Codex review of #1487, round 7).
func TestOnlyStopPlaceClosesARexBlock(t *testing.T) {
	closes, callers := map[string]int{}, map[string]int{}
	err := filepath.WalkDir("..", func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if n := strings.Count(string(src), "block.close"); n > 0 && !strings.HasSuffix(path, "rexcmd/rexcmd.go") {
			closes[path] += n
		}
		if n := strings.Count(string(src), "rexClose("); n > 0 {
			callers[path] += n
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	rex, proof := filepath.Join("..", "service", "container_rex.go"), filepath.Join("..", "service", "destructive_proof.go")
	if len(closes) != 1 || closes[rex] != 1 {
		t.Errorf("block.close outside rexClose: %v", closes)
	}
	if len(callers) != 2 || callers[rex] != 1 || callers[proof] != 1 {
		t.Errorf("rexClose called outside StopPlace: %v", callers)
	}
}

// A reservation remembers the rex server instance it was made under, and a
// launch under another one (rex restarted in between and restored a login
// shell where the placeholder was) fails before writing anything into it
// (Codex review of #1487, round 6).
func TestARexLaunchRefusesABlockReservedUnderAnotherInstance(t *testing.T) {
	t.Setenv("REPOWIRE_CACHE_DIR", t.TempDir())
	const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	rex := fakeRexBin(t)
	rex.set(t, rex.who, `{"endpoint":"unix:///run/rex/server.sock","started_at":"2026-12-17T03:00:00Z"}`)
	reserved := &PanePlacement{PaneID: block, Epoch: 1797500000}
	_, err := NewRexContainer().Launch(SpawnConfig{Path: t.TempDir(), Circle: "c", Backend: proto.AgentCodex, Command: "codex", Reserved: reserved})
	calls, _ := os.ReadFile(rex.calls)
	if err == nil || !strings.Contains(err.Error(), "restarted") || strings.Contains(string(calls), "write") {
		t.Fatalf("launch into a block reserved under another instance: %v; calls:\n%s", err, calls)
	}
}

// A launch leaves its spawn hint only once its block took the script: one
// refused before (another server instance) or whose hand-over failed leaves
// none for a later registration in the project to take (Codex review of
// #1487, round 7).
func TestAFailedRexLaunchLeavesNoHint(t *testing.T) {
	t.Setenv("REPOWIRE_CACHE_DIR", t.TempDir())
	const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	rex := fakeRexBin(t) // answers no "write": the hand-over fails
	rex.set(t, rex.who, `{"endpoint":"unix:///run/rex/server.sock","started_at":"2026-12-17T03:00:00Z"}`)
	now, err := rexcmd.Started("")
	if err != nil {
		t.Fatal(err)
	}
	path := t.TempDir()
	queued := func() []map[string]any { return readHintQueue(hintPath(path, string(proto.AgentCodex))) }
	writeHint(path, string(proto.AgentCodex), "c", "block:other", nil, nil, "", false) // another spawn's
	for _, epoch := range []float64{now - 60, now} {
		_, err := NewRexContainer().Launch(SpawnConfig{Path: path, Circle: "c", Backend: proto.AgentCodex, Command: "codex", Reserved: &PanePlacement{PaneID: block, Epoch: epoch}})
		if hints := queued(); err == nil || len(hints) != 1 || hints[0]["pane_id"] != "block:other" {
			t.Fatalf("reserved under %v: launch %v left hints %v, want only the other spawn's", epoch, err, hints)
		}
	}
	// No launch script (its temp directory is gone): no hint either.
	t.Setenv("TMPDIR", filepath.Join(path, "missing"))
	_, err = NewRexContainer().Launch(SpawnConfig{Path: path, Circle: "c", Backend: proto.AgentCodex, Command: "codex", Reserved: &PanePlacement{PaneID: block, Epoch: now}})
	if hints := queued(); err == nil || !strings.Contains(err.Error(), "rex launch script") || len(hints) != 1 {
		t.Fatalf("no script: launch %v left hints %v, want only the other spawn's", err, hints)
	}
}

// Claude in channel mode registers only through the channel server, which
// knows tmux panes only: a rex spawn of it is refused, as pi's is (Codex
// review of #1487, round 6).
func TestRexRefusesBackendsThatCannotRegisterABlock(t *testing.T) {
	for _, cfg := range []SpawnConfig{
		{Backend: proto.AgentClaudeCode, Command: "claude --dangerously-load-development-channels " + ClaudeChannelServer},
		{Backend: proto.AgentPi, Command: "pi"},
		{Backend: proto.AgentOpenCode, Command: "opencode"},
	} {
		_, err := NewRexContainer().Reserve(cfg)
		var refusal *SpawnError
		if !errors.As(err, &refusal) || refusal.Status != 422 {
			t.Errorf("%s %q: %v, want 422", cfg.Backend, cfg.Command, err)
		}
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
	t.Cleanup(ResetRexServerAddress)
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

// A spawn's hint names its place's server: the Codex bridge registers a rex
// block on it, and a reader judges a place gone only on its own server's word
// (#1531).
func TestASpawnHintNamesItsPlacesServer(t *testing.T) {
	t.Setenv("REPOWIRE_CACHE_DIR", t.TempDir())
	const block, server = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac", "unix:///run/rex/server.sock"
	rexServer.Lock()
	rexServer.address = server
	rexServer.Unlock()
	t.Cleanup(ResetRexServerAddress)
	for pane, want := range map[string]any{block: server, "%5": LocalPane("%5").Socket} {
		path := t.TempDir()
		writeHint(path, string(proto.AgentCodex), "c", pane, nil, nil, "", false)
		hint := readHintQueue(hintPath(path, string(proto.AgentCodex)))
		if len(hint) != 1 || hint[0]["tmux_socket"] != want {
			t.Errorf("%s: hint %v, want tmux_socket %v", pane, hint, want)
		}
	}
}

// rexProbe is plug's evidence for block id; nil when gone or unanswered.
func rexProbe(plug Container, id string) *PlaceEvidence {
	ev, _ := plug.Probe(proto.Pane{ID: id})
	return ev
}

// A rex session's circle is its label made a valid circle id, in the daemon's
// probe as in the hook, and spawn finds a circle's session by that id; an
// exact label wins over one that only names the circle (#1493).
func TestRexCirclesAreValidCircleIDs(t *testing.T) {
	rex := fakeRexBin(t)
	rex.set(t, rex.who, `{"endpoint":"unix:///run/rex/server.sock","started_at":"2026-12-17T00:28:32Z"}`)
	view, _ := os.ReadFile("../rexcmd/testdata/session.json")
	rex.set(t, rex.view, strings.Replace(string(view), `"label":"mesh"`, `"label":"Client Work"`, 1))
	ev, err := rexEvidence("block:01a27fb9-8a0b-7afc-9340-08e7336abbac")
	if err != nil || ev == nil {
		t.Fatalf("evidence: %+v %v", ev, err)
	}
	if ev.SessionName != "Client Work" || ev.Circle(proto.CircleBoundarySession) != "Client-Work" || ev.Label != "Client Work:project" {
		t.Fatalf("evidence circle %q, label %q", ev.Circle(proto.CircleBoundarySession), ev.Label)
	}

	rex.set(t, filepath.Join(rex.dir, "ls.json"), `{"sessions":[{"session_id":"session:a","label":"Client Work"},{"session_id":"session:b","label":"Client-Work"}]}`)
	if id, label, _, err := rexSession("Client-Work"); err != nil || id != "session:b" || label != "Client-Work" {
		t.Fatalf("exact label: session %q, %v", id, err)
	}
	rex.set(t, filepath.Join(rex.dir, "ls.json"), `{"sessions":[{"session_id":"session:a","label":"Client Work"}]}`)
	if id, label, _, err := rexSession("Client-Work"); err != nil || id != "session:a" || label != "Client Work" {
		t.Fatalf("named label: session %q, %v", id, err)
	}
	if id, _, _, err := rexSession("other"); err != nil || id != "" {
		t.Fatalf("no session: %q, %v", id, err)
	}
}

// Ownership of a rex block is proven against the session's raw label, which
// the rename handler records: a session renamed to "Client Work" keeps its
// record, and its circle is Client-Work (#1493 review).
func TestARexRecordSurvivesALabelThatIsNoCircleID(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	path := t.TempDir()
	const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	ev := &PlaceEvidence{Kind: "rex", PlaceID: block, SessionName: "Client Work", WindowID: "window:01a27fb9-8a2d-7ed8-9da4-aa8b12a6e85c",
		Label: "Client Work:proj", CurrentPath: path, RootPID: 900, Epoch: 1}
	own := NewFileOwnership("test-host", func(proto.Pane) (*PlaceEvidence, error) { return ev, nil })
	own.Record(OwnershipRecord{PaneID: block, Path: path, Backend: string(proto.AgentClaudeCode), Circle: "Client-Work",
		Role: string(proto.RoleOrchestrator), TmuxSession: "Client Work:proj", Machine: "test-host", ServerEpoch: 1})
	proof := own.ValidateBootstrap(proto.Pane{ID: block})
	if !proof.OK || proof.Record == nil || proof.Record.Role != string(proto.RoleOrchestrator) {
		t.Fatalf("proof = %+v", proof)
	}
	if got := proof.Evidence.Circle(proto.CircleBoundarySession); got != "Client-Work" {
		t.Fatalf("circle = %q", got)
	}
}

// A rex session label may hold ":": ownership compares the session as a
// prefix of the locator, so a record for "Client:Work:proj" survives
// (#1493 review).
func TestARexRecordSurvivesALabelWithAColon(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	path := t.TempDir()
	const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	ev := &PlaceEvidence{Kind: "rex", PlaceID: block, SessionName: "Client:Work", Label: "Client:Work:proj", CurrentPath: path, RootPID: 900, Epoch: 1}
	own := NewFileOwnership("test-host", func(proto.Pane) (*PlaceEvidence, error) { return ev, nil })
	own.Record(OwnershipRecord{PaneID: block, Path: path, Backend: string(proto.AgentClaudeCode), Circle: "Client-Work",
		Role: string(proto.RoleOrchestrator), TmuxSession: "Client:Work:proj", Machine: "test-host", ServerEpoch: 1})
	if proof := own.ValidateBootstrap(proto.Pane{ID: block}); !proof.OK || proof.Record == nil {
		t.Fatalf("proof = %+v", proof)
	}
}

// After a rex server restart a record is judged by its own runtime session
// and the live block, nothing else (#1550): it moves to the new instance only
// for the agent that registered with that session, alive in the block, with
// the block's locator and path unchanged; the move is staged until the
// registration is accepted. No claim leaves it pending; any other claim, and
// a record holding no session, forgets it.
func TestARestoredRexRecordIsJudgedByItsOwnSession(t *testing.T) {
	pinRexServer(t)
	const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	resumed := RuntimeClaim{Session: "s-1", AgentPID: 4242}
	for _, tc := range []struct {
		name    string
		claim   RuntimeClaim
		recSess string
		label   string
		path    bool
		want    string // carried, pending or forgotten
	}{
		{"its session, in the block", resumed, "s-1", "work:proj", true, "carried"},
		{"no claim", RuntimeClaim{}, "s-1", "work:proj", true, "pending"},
		{"another conversation", RuntimeClaim{Session: "s-2", AgentPID: 4242}, "s-1", "work:proj", true, "forgotten"},
		{"a record holding no session", resumed, "", "work:proj", true, "forgotten"},
		{"its agent not in the block", RuntimeClaim{Session: "s-1", AgentPID: 777}, "s-1", "work:proj", true, "forgotten"},
		{"moved tab", resumed, "s-1", "work:other", true, "forgotten"},
		{"another path", resumed, "s-1", "work:proj", false, "forgotten"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
			path := t.TempDir()
			evPath := path
			if !tc.path {
				evPath = t.TempDir()
			}
			ev := &PlaceEvidence{Kind: "rex", PlaceID: block, SessionName: "work", Label: tc.label, CurrentPath: evPath, RootPID: 900, Epoch: 2}
			own := NewFileOwnership("test-host", func(proto.Pane) (*PlaceEvidence, error) { return ev, nil })
			own.proc = agentInTree{pid: 4242, root: 900}
			own.Record(OwnershipRecord{PaneID: block, Path: path, Backend: string(proto.AgentClaudeCode), Circle: "work",
				Role: string(proto.RoleOrchestrator), TmuxSession: "work:proj", Machine: "test-host", ServerEpoch: 1, RuntimeSession: tc.recSess})
			proof := own.ValidateBootstrapClaiming(proto.Pane{ID: block}, tc.claim)
			if !proof.OK {
				t.Fatalf("proof = %+v", proof)
			}
			got := "?"
			switch {
			case proof.Record != nil && proof.Carry != nil && proof.Carry.To == ev.Epoch:
				got = "carried"
			case proof.Record == nil && proof.Carry == nil:
				got = "pending"
			case proof.Record == nil && proof.Carry != nil && proof.Carry.To == 0:
				// Staged: the record stays until the registration is
				// accepted, then goes.
				if stored(own, block) == nil {
					t.Fatal("forgotten before the registration was accepted")
				}
				if !own.CommitCarry(*proof.Carry) || stored(own, block) != nil {
					t.Fatal("the staged forget did not forget")
				}
				got = "forgotten"
			default:
				t.Fatalf("unexpected validation: %+v", proof)
			}
			if got != tc.want {
				t.Fatalf("got %s, want %s (%+v)", got, tc.want, proof)
			}
			if got != "carried" {
				return
			}
			// Staged, not stored: until committed, the stored record is
			// still the old instance's, pending.
			if again := own.ValidateBootstrap(proto.Pane{ID: block}); again.Record != nil {
				t.Fatalf("an uncommitted carry granted the record: %+v", again)
			}
			if !own.CommitCarry(*proof.Carry) {
				t.Fatal("commit refused")
			}
			again := own.ValidateBootstrap(proto.Pane{ID: block})
			if again.Record == nil || again.Record.ServerEpoch != 2 || again.Record.Role != string(proto.RoleOrchestrator) || again.Record.RuntimeSession != "s-1" {
				t.Fatalf("committed record = %+v", again.Record)
			}
		})
	}
}

// The commit changes only the epoch of the record as stored: a role change
// that landed meanwhile is kept, and a record moved since is left (#1494
// review).
func TestCommittingACarryKeepsARoleChangedMeanwhile(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	own := NewFileOwnership("test-host", func(proto.Pane) (*PlaceEvidence, error) { return nil, nil })
	read := OwnershipRecord{PaneID: block, Path: "/p", Backend: string(proto.AgentClaudeCode), Role: string(proto.RoleOrchestrator), Machine: "test-host", ServerEpoch: 1}
	own.Record(read)
	changed := read
	changed.Role = string(proto.RoleAgent)
	own.Record(changed)
	if !own.CommitCarry(RexCarry{PaneID: block, From: 1, To: 2}) {
		t.Fatal("commit refused")
	}
	if got := stored(own, block); got == nil || got.Role != string(proto.RoleAgent) || got.ServerEpoch != 2 {
		t.Fatalf("carried = %+v", got)
	}
	if own.CommitCarry(RexCarry{PaneID: block, From: 1, To: 3}) {
		t.Fatal("a stale carry moved the record")
	}
}

// The session an accepted registration bound is what the record holds; a
// /clear rebinds it.
func TestBindingARuntimeSession(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	own := NewFileOwnership("test-host", func(proto.Pane) (*PlaceEvidence, error) { return nil, nil })
	own.Record(OwnershipRecord{PaneID: "%5", Path: "/p", Backend: string(proto.AgentClaudeCode), Machine: "test-host"})
	own.BindRuntimeSession(own.local("%5"), "s-0", true) // fills an empty one
	for _, s := range []string{"s-1", "", "s-2"} {
		own.BindRuntimeSession(own.local("%5"), s, false)
	}
	own.BindRuntimeSession(own.local("%5"), "s-old", true) // never replaces
	if got := stored(own, "%5"); got == nil || got.RuntimeSession != "s-2" {
		t.Fatalf("record = %+v", got)
	}
}

// A registration with no runtime session (a ws connect from an older hook,
// an MCP lazy registration) that reaches a restored block first keeps its
// old-instance record pending, granting it nothing, so the resumed agent's
// registration can still carry it (#1546).
func TestASessionlessRegistrationLeavesARestoredRexRecordPending(t *testing.T) {
	pinRexServer(t)
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	path := t.TempDir()
	ev := &PlaceEvidence{Kind: "rex", PlaceID: block, SessionName: "work", Label: "work:proj", CurrentPath: path, RootPID: 900, Epoch: 2}
	own := NewFileOwnership("test-host", func(proto.Pane) (*PlaceEvidence, error) { return ev, nil })
	own.proc = agentInTree{pid: 4242, root: 900}
	own.Record(OwnershipRecord{PaneID: block, Path: path, Backend: string(proto.AgentClaudeCode), Circle: "work",
		Role: string(proto.RoleOrchestrator), TmuxSession: "work:proj", Machine: "test-host", ServerEpoch: 1, RuntimeSession: "s-1"})
	if v := own.ValidateBootstrap(proto.Pane{ID: block}); !v.OK || v.Record != nil {
		t.Fatalf("session-less bootstrap = %+v, want OK with no record", v)
	}
	v := own.ValidateBootstrapClaiming(proto.Pane{ID: block}, RuntimeClaim{Session: "s-1", AgentPID: 4242})
	if v.Record == nil || v.Carry == nil || v.Record.Role != string(proto.RoleOrchestrator) {
		t.Fatalf("the resumed agent after it = %+v, want the record carried", v)
	}
}

// pinRexServer makes the daemon's rex server known, so a rex block is the
// store's own (its records can be forgotten) as in production.
func pinRexServer(t *testing.T) {
	t.Helper()
	rexServer.Lock()
	rexServer.address = "unix:///run/rex/server.sock"
	rexServer.Unlock()
	t.Cleanup(ResetRexServerAddress)
}

// A pending old-instance record proves nothing, and blocks nothing either:
// live metadata naming the peer, whose agent runs in the block, still proves
// it, so a kill stops the agent rather than only unregistering it (Codex
// review of #1558).
func TestAPendingRexRecordLetsLiveMetadataProveTheBlock(t *testing.T) {
	pinRexServer(t)
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	path, pid := t.TempDir(), os.Getpid()
	ct := &stopContainer{evidence: map[string]*PlaceEvidence{block: {Kind: "rex", PlaceID: block, SessionName: "work", Label: "work:proj", CurrentPath: path, RootPID: 1, Epoch: 2}}}
	own := NewFileOwnership("test-host", ct.Probe)
	own.Record(OwnershipRecord{PaneID: block, Path: path, Backend: string(proto.AgentClaudeCode), Circle: "work",
		Role: string(proto.RoleAgent), TmuxSession: "work:proj", Machine: "test-host", ServerEpoch: 1})
	if v := own.ValidateBootstrap(proto.Pane{ID: block}); !v.OK || v.Record != nil {
		t.Fatalf("session-less bootstrap = %+v", v)
	}
	// The block's metadata, naming its own pane as the hook writes it.
	meta, _ := json.Marshal(map[string]any{"peer_id": "repow-work-a", "agent_pid": pid, "tmux_socket": RexServerAddress(), "pane_id": block})
	if err := os.MkdirAll(filepath.Dir(hooks.WSHookMetaPath(LocalPane(block))), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hooks.WSHookMetaPath(LocalPane(block)), meta, 0o600); err != nil {
		t.Fatal(err)
	}
	pane, socket := block, RexServerAddress()
	p := &proto.Peer{PeerID: "repow-work-a", PaneID: &pane, TmuxSocket: &socket, Path: path,
		Backend: proto.AgentClaudeCode, Circle: "work", Role: proto.RoleAgent, AgentPID: &pid}
	// placeProof is the judgement DestructivePaneProof makes on rex's one
	// reading of the block (here the fake's).
	if proof := NewSpawnService(ct, own, nil, nil).placeProof(agentInTree{pid: pid, root: 1}, p, own, ct.Probe); !proof.OK || proof.Mode != "verified_pane_metadata" {
		t.Fatalf("proof = %+v, want verified_pane_metadata", proof)
	}
}

// agentInTree is a process table holding one live agent pid under root.
type agentInTree struct{ pid, root int }

func (a agentInTree) Args(int) ([]string, bool) { return nil, false }
func (a agentInTree) Alive(pid int) bool        { return pid == a.pid }
func (a agentInTree) InTree(pid, root int) bool { return pid == a.pid && root == a.root }
func (a agentInTree) Terminate(int) error       { return nil }

// An old-instance record naming another peer (an orchestrator spawned there
// before the restart) does not veto the live metadata of the agent now in
// the block (Codex review of #1558, round 2).
func TestAStaleRexRecordOfAnotherPeerDoesNotVetoLiveProof(t *testing.T) {
	pinRexServer(t)
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	path, pid, other := t.TempDir(), 4242, "repow-work-old"
	ct := &stopContainer{evidence: map[string]*PlaceEvidence{block: {Kind: "rex", PlaceID: block, SessionName: "work", Label: "work:proj", CurrentPath: path, RootPID: 1, Epoch: 2}}}
	own := NewFileOwnership("test-host", ct.Probe)
	own.Record(OwnershipRecord{PaneID: block, Path: path, Backend: string(proto.AgentClaudeCode), Circle: "work",
		Role: string(proto.RoleOrchestrator), TmuxSession: "work:proj", Machine: "test-host", PeerID: &other, ServerEpoch: 1})
	meta, _ := json.Marshal(map[string]any{"peer_id": "repow-work-new", "agent_pid": pid, "tmux_socket": RexServerAddress(), "pane_id": block})
	if err := os.MkdirAll(filepath.Dir(hooks.WSHookMetaPath(LocalPane(block))), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hooks.WSHookMetaPath(LocalPane(block)), meta, 0o600); err != nil {
		t.Fatal(err)
	}
	pane, socket := block, RexServerAddress()
	p := &proto.Peer{PeerID: "repow-work-new", PaneID: &pane, TmuxSocket: &socket, Path: path,
		Backend: proto.AgentClaudeCode, Circle: "work", Role: proto.RoleAgent, AgentPID: &pid}
	if proof := NewSpawnService(ct, own, nil, nil).placeProof(agentInTree{pid: pid, root: 1}, p, own, ct.Probe); !proof.OK || proof.Mode != "verified_pane_metadata" {
		t.Fatalf("proof = %+v, want verified_pane_metadata", proof)
	}
}

// stored is the record the store holds for id, or nil.
func stored(o *fileOwnership, id string) *OwnershipRecord {
	o.mu.Lock()
	defer o.mu.Unlock()
	if rec, ok := o.loadLocked()[id]; ok {
		return &rec
	}
	return nil
}

// A rex place recorded on another endpoint than the daemon's own rex server
// is neither dialed nor judged: inconclusive, never gone, so lazy repair keeps
// the peer. One on the own server, or with no endpoint, is read (#1512).
func TestARexProbeReadsOnlyTheDaemonsOwnServer(t *testing.T) {
	pinRexServer(t)
	const block, other = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac", "unix:///run/rex/other.sock"
	rex := fakeRexBin(t)
	rex.set(t, rex.who, `{"endpoint":"unix:///run/rex/server.sock","started_at":"2026-12-17T00:28:32Z"}`)
	rex.set(t, filepath.Join(rex.dir, "default-empty"), "1") // the own server lacks it
	plug := NewRexContainer()
	ev, err := plug.Probe(proto.Pane{Socket: other, ID: block})
	if ev != nil || err == nil {
		t.Fatalf("a place on another server read as %+v %v, want inconclusive", ev, err)
	}
	if calls, _ := os.ReadFile(rex.calls); strings.Contains(string(calls), other) {
		t.Fatalf("dialed the recorded endpoint:\n%s", calls)
	}
	for _, place := range []proto.Pane{{ID: block}, LocalPane(block)} {
		if ev, err := plug.Probe(place); ev != nil || err != nil {
			t.Fatalf("%+v on the own server: %+v %v, want gone", place, ev, err)
		}
	}
	// A rex window is the own rex server's too, not tmux's.
	if win := "window:01a27fb9-0000-7000-8000-000000000000"; LocalPane(win).Socket != RexServerAddress() {
		t.Fatalf("LocalPane(%s) = %+v", win, LocalPane(win))
	}
}

// Kill and restart act on the daemon's own rex server only: a peer whose
// block is recorded on another one is refused before anything is read or
// closed there (#1512).
func TestAKillRefusesARexBlockOnAnotherServer(t *testing.T) {
	pinRexServer(t)
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	rex := fakeRexBin(t)
	rex.set(t, rex.who, `{"endpoint":"unix:///run/rex/server.sock","started_at":"2026-12-17T00:28:32Z"}`)
	plug := NewRexContainer()
	svc := NewSpawnService(plug, NewFileOwnership("test-host", plug.Probe), nil, nil)
	t.Setenv("HOME", t.TempDir())
	socket, pid := "unix:///run/rex/other.sock", 4242
	// The daemon's own server has a block under that id whose live
	// metadata names the peer, with its agent inside: provable, were the
	// peer's block on this server.
	meta, _ := json.Marshal(map[string]any{"peer_id": "repow-x", "agent_pid": pid, "tmux_socket": RexServerAddress(), "pane_id": block})
	if err := os.MkdirAll(filepath.Dir(hooks.WSHookMetaPath(LocalPane(block))), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hooks.WSHookMetaPath(LocalPane(block)), meta, 0o600); err != nil {
		t.Fatal(err)
	}
	peer := &proto.Peer{PeerID: "repow-x", Backend: proto.AgentClaudeCode, PaneID: &[]string{block}[0], TmuxSocket: &socket, AgentPID: &pid}
	stop := svc.StopProven(agentInTree{pid: pid, root: 44306}, peer, "")
	if stop.Stopped || stop.Proof.OK || stop.Proof.ErrCode != "foreign_tmux_server" || rex.closed() {
		t.Fatalf("a block on another rex server: %+v, closed %v", stop, rex.closed())
	}
}

// A rex server that does not answer discovery is asked once per window, not
// once per caller: probes of many peers leave them undecided at once (#1586
// review).
func TestAnUnansweredRexDiscoveryIsNotRepeatedAtOnce(t *testing.T) {
	ResetRexServerAddress()
	t.Cleanup(ResetRexServerAddress)
	rex := fakeRexBin(t) // who.json empty: whoami fails
	for i := 0; i < 3; i++ {
		if got := RexServerAddress(); got != "" {
			t.Fatalf("address %q", got)
		}
	}
	calls, _ := os.ReadFile(rex.calls)
	if n := strings.Count(string(calls), "whoami"); n != 1 {
		t.Fatalf("whoami asked %d times, want once", n)
	}
	ResetRexServerAddress()
	rex.set(t, rex.who, `{"endpoint":"unix:///run/rex/server.sock"}`)
	if got := RexServerAddress(); got != "unix:///run/rex/server.sock" {
		t.Fatalf("after a reset: %q", got)
	}
}

// A rex block rex does not answer for (timeout, unreadable output, no
// server instance) fails a registration's bootstrap as retryable, never as
// pane_not_live, which a Codex bridge reads as the block gone and drops its
// placement for (#1500).
func TestABootstrapRexDoesNotAnswerForIsRetryable(t *testing.T) {
	pinRexServer(t)
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	rex := fakeRexBin(t)
	who := `{"endpoint":"unix:///run/rex/server.sock","started_at":"2026-12-17T00:28:32Z"}`
	proc, err := os.ReadFile("../rexcmd/testdata/process.json")
	if err != nil {
		t.Fatal(err) // without it every case fails early, at the process read
	}
	plug := NewRexContainer()
	own := NewFileOwnership("test-host", plug.Probe)
	for _, c := range []struct{ name, who, proc string }{
		{"no server instance", "", string(proc)},
		{"the block's processes unread", who, ""},
		{"the block's processes unreadable", who, `{"child": "not an object"`},
	} {
		rex.set(t, rex.who, c.who)
		rex.set(t, rex.proc, c.proc)
		v := own.ValidateBootstrap(LocalPane(block))
		if v.OK || v.Error == "pane_not_live" || v.Unanswered == nil {
			t.Errorf("%s: %+v, want a retryable unanswered refusal", c.name, v)
		}
	}
	// rex answering that the block is gone is pane_not_live.
	rex.set(t, rex.who, who)
	rex.set(t, rex.proc, string(proc))
	rex.set(t, rex.view, "")
	if v := own.ValidateBootstrap(LocalPane(block)); v.Error != "pane_not_live" {
		t.Errorf("a block rex says is gone: %+v", v)
	}
}

// A launch is reported only once the block's placeholder took the script,
// which it acknowledges by removing it: rex accepting the write is not
// enough (#1499). A placeholder that never takes it fails the launch, leaves
// no hint and no script that could still run.
func TestARexLaunchWaitsForThePlaceholderToTakeIt(t *testing.T) {
	t.Setenv("REPOWIRE_CACHE_DIR", t.TempDir())
	t.Setenv("TMPDIR", t.TempDir())
	const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	rex := fakeRexBin(t)
	rex.set(t, rex.who, `{"endpoint":"unix:///run/rex/server.sock","started_at":"2026-12-17T03:00:00Z"}`)
	rex.set(t, filepath.Join(rex.dir, "writes"), "1")
	now, err := rexcmd.Started("")
	if err != nil {
		t.Fatal(err)
	}
	old := rexLaunchAck
	rexLaunchAck = 300 * time.Millisecond
	t.Cleanup(func() { rexLaunchAck = old })
	path := t.TempDir()
	scripts := func() []string {
		m, _ := filepath.Glob(filepath.Join(os.Getenv("TMPDIR"), "repowire-rex-launch-*.sh"))
		return m
	}
	launch := func() error {
		_, err := NewRexContainer().Launch(SpawnConfig{Path: path, Circle: "c", Backend: proto.AgentCodex, Command: "codex", Reserved: &PanePlacement{PaneID: block, Epoch: now}})
		return err
	}

	// The placeholder is gone: rex takes the write, nothing runs it.
	if err := launch(); err == nil || !strings.Contains(err.Error(), "did not take the launch") {
		t.Fatalf("untaken launch: %v", err)
	}
	if hints := readHintQueue(hintPath(path, string(proto.AgentCodex))); len(hints) != 0 || len(scripts()) != 0 {
		t.Fatalf("an untaken launch left hints %v, scripts %v", hints, scripts())
	}

	rex.set(t, filepath.Join(rex.dir, "takes"), "1")
	if err := launch(); err != nil {
		t.Fatalf("taken launch: %v", err)
	}
	if hints := readHintQueue(hintPath(path, string(proto.AgentCodex))); len(hints) != 1 || hints[0]["pane_id"] != block {
		t.Fatalf("a taken launch left hints %v", hints)
	}
}

// A write call that errors says nothing about whether rex delivered the
// input: the launch counts when the placeholder took the script, keeps its
// hint, and otherwise is taken back (#1621).
func TestARexWriteThatErrorsAfterDeliveryIsALaunch(t *testing.T) {
	t.Setenv("REPOWIRE_CACHE_DIR", t.TempDir())
	t.Setenv("TMPDIR", t.TempDir())
	const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	rex := fakeRexBin(t)
	rex.set(t, rex.who, `{"endpoint":"unix:///run/rex/server.sock","started_at":"2026-12-17T03:00:00Z"}`)
	rex.set(t, filepath.Join(rex.dir, "writes"), "1")
	rex.set(t, filepath.Join(rex.dir, "write-fails"), "1")
	now, err := rexcmd.Started("")
	if err != nil {
		t.Fatal(err)
	}
	path := t.TempDir()
	hints := func() []map[string]any { return readHintQueue(hintPath(path, string(proto.AgentCodex))) }
	launch := func() (SpawnResult, error) {
		return NewRexContainer().Launch(SpawnConfig{Path: path, Circle: "c", Backend: proto.AgentCodex, Command: "codex", Reserved: &PanePlacement{PaneID: block, Epoch: now}})
	}

	_, err = launch()
	scripts, _ := filepath.Glob(filepath.Join(os.Getenv("TMPDIR"), "repowire-rex-launch-*.sh"))
	if err == nil || !strings.Contains(err.Error(), "timed out") || !strings.Contains(err.Error(), "nothing was started") || errors.Is(err, ErrLaunchMayStart) || len(hints()) != 0 || len(scripts) != 0 {
		t.Fatalf("undelivered: launch %v left hints %v, scripts %v", err, hints(), scripts)
	}

	rex.set(t, filepath.Join(rex.dir, "takes"), "1")
	out, err := launch()
	if err != nil || out.PaneID != block || len(hints()) != 1 || hints()[0]["pane_id"] != block {
		t.Fatalf("delivered: launch %+v, %v left hints %v, want the block launched with its hint", out, err, hints())
	}
}

// What Launch reports is what its last unlink of the script found: an earlier
// one that failed decides nothing.
func TestTheLastUnlinkDecidesARexLaunch(t *testing.T) {
	refused := errors.New("unlink: input/output error")
	for name, tc := range map[string]struct {
		remove             func(call int, path string) error
		launched, mayStart bool
	}{
		"removed after all": {remove: func(call int, path string) error {
			if call == 1 {
				return refused
			}
			return os.Remove(path)
		}},
		"taken in between": {launched: true, remove: func(call int, path string) error {
			if call == 1 {
				_ = os.Remove(path) // the placeholder, right after the unlink failed
				return refused
			}
			return os.Remove(path)
		}},
		"never removed": {mayStart: true, remove: func(int, string) error { return refused }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("REPOWIRE_CACHE_DIR", t.TempDir())
			t.Setenv("TMPDIR", t.TempDir())
			const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
			rex := fakeRexBin(t)
			rex.set(t, rex.who, `{"endpoint":"unix:///run/rex/server.sock","started_at":"2026-12-17T03:00:00Z"}`)
			rex.set(t, filepath.Join(rex.dir, "writes"), "1")
			rex.set(t, filepath.Join(rex.dir, "write-fails"), "1")
			now, err := rexcmd.Started("")
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			removeLaunchScript = func(path string) error { calls++; return tc.remove(calls, path) }
			t.Cleanup(func() { removeLaunchScript = os.Remove })
			path := t.TempDir()
			_, err = NewRexContainer().Launch(SpawnConfig{Path: path, Circle: "c", Backend: proto.AgentCodex, Command: "codex", Reserved: &PanePlacement{PaneID: block, Epoch: now}})

			hints := readHintQueue(hintPath(path, string(proto.AgentCodex)))
			if (err == nil) != tc.launched || (len(hints) == 1) != tc.launched {
				t.Fatalf("launch: %v, hints %v; want launched %v", err, hints, tc.launched)
			}
			if errors.Is(err, ErrLaunchMayStart) != tc.mayStart {
				t.Fatalf("launch: %v; want it may still start: %v", err, tc.mayStart)
			}
			if !tc.launched && !tc.mayStart && !strings.Contains(err.Error(), "nothing was started") {
				t.Fatalf("launch: %v, want nothing was started", err)
			}
		})
	}
}

// A script that cannot be taken back can still run: the error says so.
func TestALaunchScriptThatCannotBeWithdrawnMayStillStart(t *testing.T) {
	path := t.TempDir() // a directory that is not empty stands in for a script os.Remove refuses
	if err := os.WriteFile(filepath.Join(path, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("request timed out")
	if err := withdrawLaunch(path, "block:x", cause); !errors.Is(err, ErrLaunchMayStart) || !errors.Is(err, cause) || strings.Contains(err.Error(), "nothing was started") {
		t.Fatalf("withdrawLaunch = %v", err)
	}
}

// The launch script runs its command only when its own unlink claims the
// launch: once Launch's timeout cleanup removed it first, a shell that had
// already read the script starts nothing (#1596 review).
func TestARexLaunchScriptRunsOnlyWhenItClaimsTheLaunch(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "started")
	for _, claimed := range []bool{true, false} {
		_ = os.Remove(marker)
		path := filepath.Join(dir, "repowire-rex-launch-x.sh")
		script := rexLaunchScript("touch " + ShellQuote(marker))
		if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
			t.Fatal(err)
		}
		if !claimed {
			_ = os.Remove(path) // Launch's cleanup won the unlink
		}
		// The shell already holds the script's text, with $0 its path, as
		// the placeholder's `sh "$f"` does.
		_ = exec.Command("sh", "-c", script, path).Run()
		_, err := os.Stat(marker)
		if started := err == nil; started != claimed {
			t.Fatalf("claimed %v: command started %v", claimed, started)
		}
		if _, err := os.Stat(path); err == nil {
			t.Fatalf("claimed %v: the script is still there", claimed)
		}
	}
}
