package service

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/internal/tmuxtest"
	"github.com/repowire/repowire/daemon-go/proto"
)

func TestWriteHintIncludesSpawnedPane(t *testing.T) {
	t.Setenv("REPOWIRE_CACHE_DIR", t.TempDir())
	writeHint("/work/repo", "codex", "mesh", "%42", nil, nil, "", true)
	writeHint("/work/repo", "codex", "mesh", "%43", nil, nil, "thread-x", false)
	raw, err := os.ReadFile(hintPath("/work/repo", "codex"))
	if err != nil {
		t.Fatal(err)
	}
	var hints []map[string]any
	if err := json.Unmarshal(raw, &hints); err != nil {
		t.Fatal(err)
	}
	if len(hints) != 2 || hints[0]["pane_id"] != "%42" || hints[1]["pane_id"] != "%43" {
		t.Fatalf("spawn hints = %#v, want pane_id %%42 and %%43", hints)
	}
	if _, named := hints[0]["resume_id"]; named || hints[1]["resume_id"] != "thread-x" {
		t.Fatalf("spawn hints = %#v, want only the second to name the session it resumes", hints)
	}
}

func TestWindowSplitArgs(t *testing.T) {
	got := windowSplitArgs("%42", "/work/project")
	want := []string{"split-window", "-P", "-F", "#{pane_id}", "-t", "%42", "-c", "/work/project"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("split-window args = %#v, want %#v", got, want)
	}
}

// privateTmux points every `tmux` call at a private server reachable only by
// its socket path (internal/tmuxtest), so a test never touches live peers or
// hooks. It returns the server and a scratch dir.
func privateTmux(t *testing.T) (*tmuxtest.Server, string) {
	t.Helper()
	srv := tmuxtest.New(t)
	dir := t.TempDir()
	t.Setenv("REPOWIRE_CACHE_DIR", dir)
	return srv, dir
}

func TestTmuxReserveThenLaunchSplitsTheOldWindow(t *testing.T) {
	srv, dir := privateTmux(t)
	srv.Start("-s", "mesh", "-n", "work", "sleep 60")
	old, err := tmuxQuery("display-message", "-p", "-t", "=mesh:work", "#{pane_id}")
	if err != nil {
		t.Fatal(err)
	}
	ctl := tmuxContainer{}
	cfg := SpawnConfig{Circle: "mesh", Path: dir, Backend: proto.AgentClaudeCode, Command: "sleep 61", TargetPane: old, SameWindow: true}
	placement, err := ctl.Reserve(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Reserved = &placement
	result, err := ctl.Launch(cfg)
	if err != nil || result.PaneID != placement.PaneID || result.TmuxSession != "mesh:work" {
		t.Fatalf("launch = %+v, %v; want reserved pane in mesh:work", result, err)
	}
	oldWindow, _ := tmuxQuery("display-message", "-p", "-t", old, "#{window_id}")
	newWindow, _ := tmuxQuery("display-message", "-p", "-t", result.PaneID, "#{window_id}")
	command, _ := tmuxQuery("display-message", "-p", "-t", result.PaneID, "#{pane_start_command}")
	if oldWindow == "" || oldWindow != newWindow || !strings.Contains(command, "sleep 61") {
		t.Fatalf("new pane window=%q command=%q, want %q running sleep 61", newWindow, command, oldWindow)
	}
}

func TestTmuxSpawnUsesExactCircle(t *testing.T) {
	srv, dir := privateTmux(t)
	project := filepath.Join(dir, "1") // Numeric window names must not resolve as indexes.
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}

	srv.Start("-s", "0", "-n", "baseline", "sleep 60")
	for _, args := range [][]string{
		{"set-option", "-g", "base-index", "1"},
		{"set-option", "-g", "default-shell", "/bin/sh"},
		{"set-option", "-g", "default-command", "sleep 60"},
		{"new-session", "-d", "-s", "1", "-n", "baseline", "sleep 60"},
		{"new-session", "-d", "-s", "mesh", "-n", "baseline", "sleep 60"},
	} {
		if _, err := tmuxQuery(args...); err != nil {
			t.Fatalf("setup %v: %v", args, err)
		}
	}
	for _, circle := range []string{"1", "0", "mes", "1"} {
		result, err := (tmuxContainer{}).Launch(SpawnConfig{
			Circle: circle, Path: project, Backend: proto.AgentCodex, Command: "sleep 60",
		})
		if tmuxtest.NoPTY(err) {
			// The host ran out of pseudo-terminals for panes (#446), which
			// says nothing about placement.
			t.Skipf("spawn into circle %q: host cannot give tmux a pane: %v", circle, err)
		}
		if err != nil {
			t.Fatalf("spawn into circle %q: %v", circle, err)
		}
		got, err := tmuxQuery("display-message", "-p", "-t", result.PaneID, "#{session_name}:#{window_name}")
		if err != nil || got != circle+":"+result.DisplayName || got != result.TmuxSession {
			t.Fatalf("circle %q spawned in %q, result=%+v, err=%v", circle, got, result, err)
		}
	}
	got, err := tmuxQuery("list-windows", "-t", "=mesh", "-F", "#{window_name}")
	if err != nil || got != "baseline" {
		t.Fatalf("unrelated circle changed: windows=%q, err=%v", got, err)
	}
	// Force a known tmux error and retain both its diagnostic and exit status.
	_, err = tmuxQuery("new-window", "-t", "=mesh:1")
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || !strings.Contains(err.Error(), "index 1 in use") {
		t.Fatalf("expected tmux diagnostic and wrapped exit error, got %v", err)
	}
}

func TestTmuxSpawnRefusesACircleTmuxWouldRename(t *testing.T) {
	srv, dir := privateTmux(t)
	// "v1.0" must not be read as pane 0 of this window.
	srv.Start("-s", "mesh", "-n", "v1", "sleep 60")
	for _, args := range [][]string{
		{"set-option", "-g", "default-shell", "/bin/sh"},
		{"set-option", "-g", "default-command", "sleep 60"},
	} {
		if _, err := tmuxQuery(args...); err != nil {
			t.Fatalf("setup %v: %v", args, err)
		}
	}
	spawn := func(circle string) (SpawnResult, error) {
		return (tmuxContainer{}).Launch(SpawnConfig{Circle: circle, Path: dir, Backend: proto.AgentCodex, Command: "sleep 60"})
	}
	for _, circle := range []string{"client.work", "v1.0", "a:b", `a\b`, "a\tb", "a\xffb", "a#{pid}", "#S", "a##b"} {
		_, err := spawn(circle)
		refusal, ok := AsSpawnError(err)
		if !ok || refusal.Status != 422 {
			t.Errorf("spawn into circle %q: err = %v, want a 422", circle, err)
			continue
		}
		if detail, _ := refusal.Detail.(map[string]any); detail["error"] != "circle_unsupported" || detail["circle"] != circle {
			t.Errorf("circle %q refused with %+v", circle, refusal.Detail)
		}
	}
	if got, err := tmuxQuery("list-sessions", "-F", "#{session_name}"); err != nil || got != "mesh" {
		t.Fatalf("sessions after the refusals = %q, %v; want only mesh", got, err)
	}
	// tmux keeps these as they are.
	for _, circle := range []string{"issue#12", "sp ace", "ünï-1_x"} {
		result, err := spawn(circle)
		if tmuxtest.NoPTY(err) {
			t.Skipf("spawn into circle %q: host cannot give tmux a pane: %v", circle, err)
		}
		if err != nil {
			t.Errorf("spawn into circle %q: %v", circle, err)
			continue
		}
		if got, err := tmuxQuery("display-message", "-p", "-t", result.PaneID, "#{session_name}"); err != nil || got != circle {
			t.Errorf("circle %q spawned in session %q, %v", circle, got, err)
		}
	}
	// A live session's name is taken as it is, whatever tmux would make of it.
	made, err := tmuxQuery("new-session", "-d", "-P", "-F", "#{session_name}", "-s", `x\y`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := spawn(made); err != nil {
		t.Errorf("spawn into live session %q: %v", made, err)
	}
}

type placementTmux struct {
	evidence   map[string]*PlaceEvidence
	unanswered error // Probe's answer when set
}

func (placementTmux) Kind() string                              { return "tmux" }
func (t placementTmux) Launch(SpawnConfig) (SpawnResult, error) { return SpawnResult{}, nil }
func (t placementTmux) Reserve(SpawnConfig) (PanePlacement, error) {
	return PanePlacement{}, nil
}
func (t placementTmux) Stop(string) bool { return true }
func (t placementTmux) Probe(target proto.Pane) (*PlaceEvidence, error) {
	if t.unanswered != nil {
		return nil, t.unanswered
	}
	return t.evidence[target.ID], nil
}

func TestPrepareSpawnDerivesAndValidatesWindowTarget(t *testing.T) {
	tmux := placementTmux{evidence: map[string]*PlaceEvidence{
		"%42": {PlaceID: "%42", SessionName: "mesh", WindowID: "@7"},
		"@7":  {PlaceID: "%42", SessionName: "mesh", WindowID: "@7"},
	}}
	svc := NewSpawnService(tmux, nil, nil, nil).WithCircleBoundary(proto.CircleBoundaryWindow)
	cfg, err := svc.PrepareSpawn(SpawnConfig{Circle: "window-7"})
	if err != nil {
		t.Fatalf("PrepareSpawn: %v", err)
	}
	if cfg.CircleBoundary != proto.CircleBoundaryWindow || cfg.TargetPane != "@7" {
		t.Fatalf("prepared config = %+v, want window boundary target @7", cfg)
	}
	var spawnErr *SpawnError
	_, err = svc.PrepareSpawn(SpawnConfig{Circle: "window-8"})
	if !errors.As(err, &spawnErr) || spawnErr.Status != 409 {
		t.Fatalf("missing live window target = %v, want 409 SpawnError", err)
	}
}

func TestPrepareSpawnTargetsARexWindowCircle(t *testing.T) {
	const window = "window:01a27fb9-8a2d-7ed8-9da4-aa8b12a6e85c"
	plug := placementTmux{evidence: map[string]*PlaceEvidence{
		window: {Kind: "rex", PlaceID: "block:01a27fb9-8a0b-7afc-9340-08e7336abbac", SessionName: "mesh", WindowID: window},
	}}
	svc := NewSpawnService(plug, nil, nil, nil).WithCircleBoundary(proto.CircleBoundaryWindow)
	cfg, err := svc.PrepareSpawn(SpawnConfig{Circle: "window-01a27fb9-8a2d-7ed8-9da4-aa8b12a6e85c"})
	if err != nil || cfg.TargetPane != window {
		t.Fatalf("prepared config = %+v, err=%v, want target %s", cfg, err, window)
	}
}

func TestPrepareSpawnLeavesSessionPlacementUnchanged(t *testing.T) {
	svc := NewSpawnService(nil, nil, nil, nil)
	cfg, err := svc.PrepareSpawn(SpawnConfig{Circle: "mesh"})
	if err != nil || cfg.CircleBoundary != proto.CircleBoundarySession || cfg.TargetPane != "" {
		t.Fatalf("session config = %+v, err=%v", cfg, err)
	}
}

func TestOwnershipUpdatesTmuxSessionAfterRename(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	ownership := NewFileOwnership("test", nil)
	ownership.Record(OwnershipRecord{PaneID: "%7", Path: t.TempDir(), Backend: "codex", Circle: "window-1", Role: "agent", TmuxSession: "old:window"})
	ownership.UpdatePlacement(LocalPane("%7"), "new:renamed", "new")
	record, ok := ownership.loadLocked()["%7"]
	if !ok || record.TmuxSession != "new:renamed" || record.Circle != "new" {
		t.Fatalf("ownership record = %#v, want updated tmux session", record)
	}
}

func TestResolveCommandUsesConfiguredPath(t *testing.T) {
	dir := t.TempDir()
	command := filepath.Join(dir, "custom-agent")
	if err := os.WriteFile(command, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	svc := NewSpawnService(nil, nil, map[proto.AgentType]string{proto.AgentCodex: "custom-agent"}, []string{dir}).WithRuntimeConfig(nil, map[string]string{"PATH": dir})
	if _, err := svc.ResolveCommand(proto.AgentCodex, nil); err != nil {
		t.Fatalf("configured executable should resolve: %v", err)
	}
	quotedDir := filepath.Join(t.TempDir(), "with space")
	if err := os.MkdirAll(quotedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	quotedCommand := filepath.Join(quotedDir, "custom agent")
	if err := os.WriteFile(quotedCommand, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	svc.commands[proto.AgentCodex] = "'" + quotedCommand + "' --flag"
	if _, err := svc.ResolveCommand(proto.AgentCodex, nil); err != nil {
		t.Fatalf("quoted executable path should resolve: %v", err)
	}
	svc.commands[proto.AgentCodex] = "missing-agent"
	_, err := svc.ResolveCommand(proto.AgentCodex, nil)
	var spawnErr *SpawnError
	if !errors.As(err, &spawnErr) || spawnErr.Status != 422 {
		t.Fatalf("missing executable: want 422 SpawnError, got %v", err)
	}
}

func TestResolveCommandReloadsCommandsOnDemand(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"old-agent", "new-agent"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	live := map[proto.AgentType]string{proto.AgentClaudeCode: "old-agent"}
	svc := NewSpawnService(nil, nil, map[proto.AgentType]string{proto.AgentClaudeCode: "stale-agent"}, []string{dir}).
		WithRuntimeConfig(nil, map[string]string{"PATH": dir}).
		WithCommandLoader(func() (map[proto.AgentType]string, error) { return live, nil })

	command, err := svc.ResolveCommand(proto.AgentClaudeCode, nil)
	if err != nil || command != "old-agent" {
		t.Fatalf("initial live command = %q, %v", command, err)
	}
	live = map[proto.AgentType]string{proto.AgentClaudeCode: "new-agent"}
	command, err = svc.ResolveCommand(proto.AgentClaudeCode, nil)
	if err != nil || command != "new-agent" {
		t.Fatalf("reloaded command = %q, %v", command, err)
	}
}

func TestTmuxStartCommandCarriesLongLiteralAsShellCommand(t *testing.T) {
	dir := t.TempDir()
	commandPath := filepath.Join(dir, "command.txt")
	tmuxPath := filepath.Join(dir, "tmux")
	script := `#!/bin/sh
test "$1" = "-u" || exit 10
shift
test "$1" = "respawn-pane" || exit 9
test "$2" = "-k" || exit 8
test "$3" = "-t" || exit 7
test "$4" = "%42" || exit 6
printf '%s' "$5" > "$TMUX_COMMAND"
`
	if err := os.WriteFile(tmuxPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	t.Setenv("TMUX_COMMAND", commandPath)

	longPath := strings.Repeat("/Applications/Agent Tool/bin:", 300)
	command := commandWithEnv("codex --yolo", map[string]string{"PATH": longPath})
	if len(command) < 4096 {
		t.Fatalf("fixture command too short: %d", len(command))
	}
	if err := tmuxStartCommand("%42", command); err != nil {
		t.Fatalf("tmuxStartCommand: %v", err)
	}

	got, err := os.ReadFile(commandPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != command {
		t.Fatalf("respawn shell command length = %d, want exact %d-byte command", len(got), len(command))
	}
}
