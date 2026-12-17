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
for a in "$@"; do
  case "$a" in
    ls) cat "$d/ls.json"; exit 0;;
    whoami) [ -s "$d/who.json" ] || { echo "Error: no Rex server is running" >&2; exit 1; }; cat "$d/who.json"; exit 0;;
    inspect) [ -s "$d/view.json" ] || { echo "Error: block not found" >&2; exit 1; }; cat "$d/view.json"; exit 0;;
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
	rexServer.Lock()
	rexServer.address = ""
	rexServer.Unlock()
	t.Cleanup(func() { rexServer.Lock(); rexServer.address = ""; rexServer.Unlock() })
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
	if got, want := rexLaunchScript("env A=b sleep 30"), "rm -f \"$0\"\nexec env A=b sleep 30\n"; got != want {
		t.Fatalf("launch script %q, want %q", got, want)
	}
	if got, want := rexLaunchScript("true && sleep 30"), "rm -f \"$0\"\nexec sh -c 'true && sleep 30'\n"; got != want {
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
	if svc.StopPlace(proto.Pane{ID: block}, proven) || rex.closed() {
		t.Fatal("closed a block a restarted server restored")
	}
	if svc.StopPlace(proto.Pane{ID: block}, nil) || rex.closed() {
		t.Fatal("closed a rex block with no proven instance")
	}
	if plug.Stop(proto.Pane{ID: block}) || svc.Container().Stop(proto.Pane{ID: block}) || rex.closed() {
		t.Fatal("rex closed a block by id alone")
	}
	rex.set(t, rex.who, `{"endpoint":"unix:///run/rex/server.sock","started_at":"2026-12-17T00:28:32Z"}`)
	if plug.Stop(proto.Pane{ID: block}) || rex.closed() {
		t.Fatal("rex closed a block by id alone, under its proven instance")
	}
	if !svc.StopPlace(proto.Pane{ID: block}, proven) || !rex.closed() {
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
	writeHint(path, string(proto.AgentCodex), "c", "block:other", nil, nil, false) // another spawn's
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

// A spawn's hint names its place's server: the Codex bridge registers a rex
// block on it, and a reader judges a place gone only on its own server's word
// (#1531).
func TestASpawnHintNamesItsPlacesServer(t *testing.T) {
	t.Setenv("REPOWIRE_CACHE_DIR", t.TempDir())
	const block, server = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac", "unix:///run/rex/server.sock"
	rexServer.Lock()
	rexServer.address = server
	rexServer.Unlock()
	t.Cleanup(func() { rexServer.Lock(); rexServer.address = ""; rexServer.Unlock() })
	for pane, want := range map[string]any{block: server, "%5": LocalPane("%5").Socket} {
		path := t.TempDir()
		writeHint(path, string(proto.AgentCodex), "c", pane, nil, nil, false)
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

// After a rex server restart, a record moves to the new instance only when
// the registration continues its peer and the block's locator and path still
// match; anything else forgets it, as before (#1494).
func TestARexRecordMovesToTheRestoredBlockOnlyForItsContinuation(t *testing.T) {
	pinRexServer(t)
	const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	peerID := "peer-1"
	for _, tc := range []struct {
		name      string
		continues Continuation
		label     string
		path      bool
		want      bool
	}{
		{"continues", func(OwnershipRecord, *PlaceEvidence) bool { return true }, "work:proj", true, true},
		{"no claim", nil, "work:proj", true, false},
		{"another conversation", func(OwnershipRecord, *PlaceEvidence) bool { return false }, "work:proj", true, false},
		{"moved tab", func(OwnershipRecord, *PlaceEvidence) bool { return true }, "work:other", true, false},
		{"another path", func(OwnershipRecord, *PlaceEvidence) bool { return true }, "work:proj", false, false},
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
			own.Record(OwnershipRecord{PaneID: block, Path: path, Backend: string(proto.AgentClaudeCode), Circle: "work",
				Role: string(proto.RoleOrchestrator), TmuxSession: "work:proj", Machine: "test-host", PeerID: &peerID, ServerEpoch: 1})
			proof := own.ValidateBootstrapContinuing(proto.Pane{ID: block}, tc.continues)
			if !proof.OK {
				t.Fatalf("proof = %+v", proof)
			}
			if got := proof.Record != nil; got != tc.want {
				t.Fatalf("record kept = %v, want %v", got, tc.want)
			}
			// What a later bootstrap sees: the moved record under the new
			// instance, or nothing.
			again := own.ValidateBootstrap(proto.Pane{ID: block})
			if kept := again.Record != nil; kept != tc.want {
				t.Fatalf("stored record kept = %v, want %v", kept, tc.want)
			}
			if tc.want && (again.Record.ServerEpoch != 2 || again.Record.Role != string(proto.RoleOrchestrator)) {
				t.Fatalf("moved record = %+v", again.Record)
			}
		})
	}
}

// The carry changes only the epoch of the record as stored: a role change
// that landed after the record was read is kept (#1494 review).
func TestCarryingARexRecordKeepsARoleChangedMeanwhile(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	own := NewFileOwnership("test-host", func(proto.Pane) (*PlaceEvidence, error) { return nil, nil })
	read := OwnershipRecord{PaneID: block, Path: "/p", Backend: string(proto.AgentClaudeCode), Role: string(proto.RoleOrchestrator), Machine: "test-host", ServerEpoch: 1}
	own.Record(read)
	changed := read
	changed.Role = string(proto.RoleAgent)
	own.Record(changed)
	if got := own.carryRexRecord(block, read, 2); got.Role != string(proto.RoleAgent) || got.ServerEpoch != 2 {
		t.Fatalf("carried = %+v", got)
	}
	// A record already moved (or replaced) under another instance is left.
	if got := own.carryRexRecord(block, read, 3); got.ServerEpoch != 2 {
		t.Fatalf("a stale carry moved the record: %+v", got)
	}
}

// A registration with no runtime session (a ws connect, an MCP lazy
// registration) that reaches a restored block first keeps its old-instance
// record pending, granting it nothing, so the resumed agent's SessionStart
// can still carry it (#1546).
func TestASessionlessRegistrationLeavesARestoredRexRecordPending(t *testing.T) {
	pinRexServer(t)
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	const block = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"
	path := t.TempDir()
	ev := &PlaceEvidence{Kind: "rex", PlaceID: block, SessionName: "work", Label: "work:proj", CurrentPath: path, RootPID: 900, Epoch: 2}
	own := NewFileOwnership("test-host", func(proto.Pane) (*PlaceEvidence, error) { return ev, nil })
	own.Record(OwnershipRecord{PaneID: block, Path: path, Backend: string(proto.AgentClaudeCode), Circle: "work",
		Role: string(proto.RoleOrchestrator), TmuxSession: "work:proj", Machine: "test-host", ServerEpoch: 1})
	if v := own.ValidateBootstrap(proto.Pane{ID: block}); !v.OK || v.Record != nil {
		t.Fatalf("session-less bootstrap = %+v, want OK with no record", v)
	}
	v := own.ValidateBootstrapContinuing(proto.Pane{ID: block}, func(OwnershipRecord, *PlaceEvidence) bool { return true })
	if v.Record == nil || v.Record.ServerEpoch != 2 || v.Record.Role != string(proto.RoleOrchestrator) {
		t.Fatalf("SessionStart after it = %+v, want the record carried", v.Record)
	}
}

// pinRexServer makes the daemon's rex server known, so a rex block is the
// store's own (its records can be forgotten) as in production.
func pinRexServer(t *testing.T) {
	t.Helper()
	rexServer.Lock()
	rexServer.address = "unix:///run/rex/server.sock"
	rexServer.Unlock()
	t.Cleanup(func() { rexServer.Lock(); rexServer.address = ""; rexServer.Unlock() })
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
