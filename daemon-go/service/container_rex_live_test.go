package service

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/rexcmd"
)

// TestRexPlugLive drives the rex plug against a real rex server, and only a
// throwaway one: REPOWIRE_REX_LIVE_RUNTIME_DIR names the runtime dir of a
// server the caller started for this test (rex server start with that
// REX_RUNTIME_DIR), and the test refuses any server whose endpoint is not in
// it. Skipped otherwise, as in CI.
func TestRexPlugLive(t *testing.T) {
	dir := os.Getenv("REPOWIRE_REX_LIVE_RUNTIME_DIR")
	if dir == "" {
		t.Skip("set REPOWIRE_REX_LIVE_RUNTIME_DIR to a throwaway rex server's runtime dir")
	}
	bin := rexcmd.Binary() // with the caller's HOME and PATH, as the daemon finds it
	t.Setenv("REX_BIN_DIR", filepath.Dir(bin))
	t.Setenv("REX_RUNTIME_DIR", dir)
	t.Setenv("REX_SERVER", "unix://"+filepath.Join(dir, "server.sock"))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REPOWIRE_CACHE_DIR", t.TempDir())
	rexServer.Lock()
	rexServer.address = ""
	rexServer.Unlock()
	if got := RexServerAddress(); got != "unix://"+filepath.Join(dir, "server.sock") {
		t.Fatalf("rex answers from %q, not the throwaway server in %s: refusing", got, dir)
	}
	started, err := rexcmd.Started("")
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	closed := map[string]bool{}
	var renamed []rexcmd.Event
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	OnRexEvent(ctx, func(ev rexcmd.Event) {
		mu.Lock()
		defer mu.Unlock()
		if ev.Type == rexcmd.BlockClosedEvent {
			closed[ev.BlockID] = true
		} else {
			renamed = append(renamed, ev)
		}
	})

	project := filepath.Join(t.TempDir(), "proj")
	if err := os.Mkdir(project, 0o755); err != nil {
		t.Fatal(err)
	}
	circle := "rw-live-" + time.Now().Format("150405")
	plug := NewRexContainer()
	launch := func(cfg SpawnConfig) SpawnResult {
		t.Helper()
		place, err := plug.Reserve(cfg)
		if err != nil {
			t.Fatalf("reserve %+v: %v", cfg, err)
		}
		cfg.Reserved = &place
		res, err := plug.Launch(cfg)
		if err != nil {
			t.Fatalf("launch: %v", err)
		}
		return res
	}
	base := SpawnConfig{Path: project, Circle: circle, Backend: proto.AgentClaudeCode, Command: "sleep 300", CircleBoundary: proto.CircleBoundarySession}

	// 1. A new circle opens a session labelled with it, the agent in a tab.
	first := launch(base)
	if !proto.IsRexBlock(first.PaneID) || first.TmuxSession != circle+":proj" {
		t.Fatalf("first spawn: %+v", first)
	}
	ev := waitProbe(t, plug, first.PaneID, "sleep")
	if ev.Kind != "rex" || ev.SessionName != circle || ev.Label != circle+":proj" || ev.RootPID <= 0 ||
		!strings.HasPrefix(ev.WindowID, proto.RexWindowPrefix) || ev.Epoch < started-1 || ev.Epoch > started+1 {
		t.Fatalf("probe: %+v (server started %v)", ev, started)
	}
	if NormPath(ev.CurrentPath) != NormPath(project) {
		t.Fatalf("probe cwd %q, want %q", ev.CurrentPath, project)
	}
	if circleOf := proto.TmuxCircle(proto.CircleBoundaryWindow, "", ev.WindowID); proto.RexWindowOfCircle(circleOf) != ev.WindowID {
		t.Fatalf("window circle %q does not name %s", circleOf, ev.WindowID)
	}

	// 2. The circle's next spawn is another tab in the same session, its
	// label made unique; a restart's SameWindow splits beside the block.
	second := launch(base)
	if second.TmuxSession != circle+":proj-2" {
		t.Fatalf("second spawn: %+v", second)
	}
	split := base
	split.SameWindow, split.TargetPane = true, first.PaneID
	beside := launch(split)
	if ev2 := waitProbe(t, plug, beside.PaneID, "sleep"); ev2.WindowID != ev.WindowID {
		t.Fatalf("split landed in %s, want %s", ev2.WindowID, ev.WindowID)
	}

	// The spawn hint names the block's server, for registrations from it.
	if hint := readHintQueue(hintPath(project, string(proto.AgentClaudeCode))); len(hint) == 0 || hint[0]["tmux_socket"] != RexServerAddress() || hint[0]["pane_id"] != first.PaneID {
		t.Fatalf("spawn hint %v does not name the block on its server", hint)
	}

	// Two spawns into a new circle at once share one session.
	race := base
	race.Circle = circle + "-race"
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := plug.Reserve(race); err != nil {
				t.Errorf("concurrent reserve: %v", err)
			}
		}()
	}
	wg.Wait()
	sessions := 0
	out, _ := rexcmd.Output("", "ls", "--json")
	sessions = strings.Count(string(out), `"label": "`+race.Circle+`"`) + strings.Count(string(out), `"label":"`+race.Circle+`"`)
	if sessions != 1 {
		t.Fatalf("two concurrent spawns made %d sessions labelled %s: %s", sessions, race.Circle, out)
	}

	// A reserved block a person types into (a failed restart's
	// would_run.manual) runs the command and keeps a shell.
	held, err := plug.Reserve(race)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "ran")
	input := `{"data":"touch ` + marker + `\r"}`
	if _, err := rexcmd.Output("", "block", "call", "-s", held.PaneID, "-b", held.PaneID, "write", input); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for _, err := os.Stat(marker); err != nil; _, err = os.Stat(marker) {
		if time.Now().After(deadline) {
			t.Fatalf("the typed command never ran: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	if b, found, err := rexcmd.Inspect("", held.PaneID); !found || err != nil || b.Exited {
		t.Fatalf("the block did not keep a shell after the typed command: %+v %v %v", b, found, err)
	}

	// A renamed tab reaches the watch, and the session reads its new label.
	if _, err := rexcmd.Output("", "window", "rename", "-s", first.PaneID, ev.WindowID, "proj-renamed"); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		got := len(renamed) > 0 && renamed[len(renamed)-1].WindowID == ev.WindowID
		mu.Unlock()
		if got {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the watch heard no tab rename: %v", renamed)
		}
		time.Sleep(50 * time.Millisecond)
	}
	label, windows, err := rexcmd.SessionWindows("", renamed[len(renamed)-1].SessionID)
	if err != nil || label != circle {
		t.Fatalf("session read back: %q %v", label, err)
	}
	found := false
	for _, w := range windows {
		found = found || w.ID == ev.WindowID && w.Label == "proj-renamed" && slices.Contains(w.Blocks, first.PaneID)
	}
	if !found {
		t.Fatalf("the renamed tab read back as %+v", windows)
	}

	// 3. Pi and OpenCode are refused before any block is opened.
	for _, b := range []proto.AgentType{proto.AgentPi, proto.AgentOpenCode} {
		cfg := base
		cfg.Backend = b
		if _, err := plug.Reserve(cfg); err == nil || !strings.Contains(err.Error(), "rex block") {
			t.Fatalf("%s on rex: %v", b, err)
		}
	}

	// 4. A block is not closed by id alone, only with the evidence it was
	// proven on; the close ends its program; rex reports it gone and
	// the events watch hears the close. The emptied session stays, and the
	// circle's next spawn opens its tab there.
	for _, id := range []string{first.PaneID, second.PaneID, beside.PaneID} {
		if ev, err := ProbePlace(LocalPane(id)); ev == nil || err != nil {
			t.Fatalf("live block %s: evidence %+v err %v", id, ev, err)
		}
		if plug.Stop(proto.Pane{ID: id}) {
			t.Fatalf("rex closed %s by id alone", id)
		}
		if !rexClose(id, rexProbe(plug, id)) {
			t.Fatalf("close %s failed", id)
		}
		if ev, err := ProbePlace(LocalPane(id)); ev != nil || err != nil {
			t.Fatalf("stopped block %s: evidence %+v err %v", id, ev, err)
		}
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		heard := closed[first.PaneID] && closed[second.PaneID] && closed[beside.PaneID]
		mu.Unlock()
		if heard {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("events watch heard %v", closed)
		}
		time.Sleep(50 * time.Millisecond)
	}
	session, _, _, err := rexSession(circle)
	if err != nil || session == "" {
		t.Fatalf("the emptied session went away: %q %v", session, err)
	}
	again := launch(base)
	if ev3 := waitProbe(t, plug, again.PaneID, "sleep"); ev3.SessionName != circle {
		t.Fatalf("reuse of the empty session: %+v", ev3)
	}
	if !rexClose(again.PaneID, rexProbe(plug, again.PaneID)) {
		t.Fatal("close after reuse failed")
	}
	if s2, _, _, _ := rexSession(circle); s2 != session {
		t.Fatalf("the circle got session %q, want the reused %q", s2, session)
	}
}

// waitProbe probes id until command runs in its foreground as the block's
// root process: the launch execs it, so restart can signal the agent itself
// (Codex review of #1487).
func waitProbe(t *testing.T, plug Container, id, command string) *PlaceEvidence {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		ev := rexProbe(plug, id)
		if ev != nil {
			argv, _ := NewProcessControl().Args(ev.RootPID)
			if b, _, err := rexcmd.Inspect("", id); err == nil && b.Command == command && len(argv) > 0 && filepath.Base(argv[0]) == command {
				return ev
			}
		}
		if time.Now().After(deadline) {
			b, _, err := rexcmd.Inspect("", id)
			t.Fatalf("block %s never ran %s: %+v %+v %v", id, command, ev, b, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestRexPlugLiveRestart restarts the throwaway server (it also needs
// REPOWIRE_REX_LIVE_STATE_DIR, the server's --state-dir) under a running
// agent. Rex restores the block under its id but not its program, so the
// proof of the agent before the restart proves nothing after it: the record
// predates the new epoch, and the bound pid is not in the block's tree.
func TestRexPlugLiveRestart(t *testing.T) {
	dir, state := os.Getenv("REPOWIRE_REX_LIVE_RUNTIME_DIR"), os.Getenv("REPOWIRE_REX_LIVE_STATE_DIR")
	if dir == "" || state == "" {
		t.Skip("set REPOWIRE_REX_LIVE_RUNTIME_DIR and REPOWIRE_REX_LIVE_STATE_DIR for a throwaway rex server")
	}
	bin := rexcmd.Binary()
	t.Setenv("REX_BIN_DIR", filepath.Dir(bin))
	t.Setenv("REX_RUNTIME_DIR", dir)
	t.Setenv("REX_SERVER", "unix://"+filepath.Join(dir, "server.sock"))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REPOWIRE_CACHE_DIR", t.TempDir())
	rexServer.Lock()
	rexServer.address = ""
	rexServer.Unlock()
	if got := RexServerAddress(); got != "unix://"+filepath.Join(dir, "server.sock") {
		t.Fatalf("rex answers from %q, not the throwaway server in %s: refusing", got, dir)
	}
	project := filepath.Join(t.TempDir(), "proj")
	if err := os.Mkdir(project, 0o755); err != nil {
		t.Fatal(err)
	}
	plug := NewRexContainer()
	cfg := SpawnConfig{Path: project, Circle: "rw-restart-" + time.Now().Format("150405"), Backend: proto.AgentClaudeCode, Command: "sleep 300", CircleBoundary: proto.CircleBoundarySession}
	res, err := plug.Launch(cfg)
	if err != nil {
		t.Fatal(err)
	}
	before := waitProbe(t, plug, res.PaneID, "sleep")
	agent := before.RootPID
	if res.Epoch == 0 || res.Epoch != before.Epoch {
		t.Fatalf("the launch ran under server instance %v, the block is under %v", res.Epoch, before.Epoch)
	}
	rec := OwnershipRecord{PaneID: res.PaneID, ServerEpoch: res.Epoch, CreatedAt: float64(time.Now().UnixNano()) / 1e9}
	proc := NewProcessControl()
	peer := &proto.Peer{AgentPID: &agent}
	if recordPredatesServer(rec, before) || !PaneRunsPeer(proc, before, peer) {
		t.Fatalf("before the restart the record does not prove the agent: %+v", before)
	}
	own := NewFileOwnership("test-host", plug.Probe)
	own.MarkSpawned(LocalPane(res.PaneID), res.Epoch)
	if !own.IsSpawned(LocalPane(res.PaneID)) {
		t.Fatal("before the restart the spawned mark does not prove the block")
	}

	time.Sleep(1100 * time.Millisecond) // the new start must be later to the second
	for _, args := range [][]string{{"--autostart=false", "server", "stop"}, {"server", "start", "--state-dir", state}} {
		cmd, cancel := rexcmd.Command("", args...)
		cmd.Args = append(cmd.Args[:1], args...) // exactly these args: start may autostart
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("rex %v: %v %s", args, err, out)
		}
	}
	after := rexProbe(plug, res.PaneID)
	if after == nil {
		t.Fatal("rex did not restore the block under its id")
	}
	if after.Epoch <= before.Epoch || !recordPredatesServer(rec, after) {
		t.Fatalf("epoch %v -> %v: the record still proves the restored block", before.Epoch, after.Epoch)
	}
	if own.IsSpawned(LocalPane(res.PaneID)) {
		t.Fatal("the spawned mark from before the restart still proves the restored block")
	}
	if proc.Alive(agent) || PaneRunsPeer(proc, after, peer) {
		t.Fatalf("the pre-restart agent %d still runs in the restored block (root %d)", agent, after.RootPID)
	}
	if rexClose(res.PaneID, before) {
		t.Fatal("closed the restored block on evidence from before the restart")
	}
	if !rexClose(res.PaneID, after) {
		t.Fatal("close under the live instance failed")
	}
}
