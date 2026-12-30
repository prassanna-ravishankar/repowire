package hooks

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
)

// circle_source stays "tmux" / "tmux_window" for any pane-backed place, a rex
// block too (daemons accept only those), and outside any plug there is no
// circle to source (callers fall back to a spawn hint).
func TestPlacementCircleSourceIsThePlugKind(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	// Hermetic: the test's own config file, and no boundary override.
	t.Setenv("REPOWIRE_CONFIG", filepath.Join(home, ".repowire", "config.yaml"))
	t.Setenv("REPOWIRE_DAEMON__CIRCLE_BOUNDARY", "")
	_ = os.Unsetenv("REPOWIRE_DAEMON__CIRCLE_BOUNDARY")
	p := placement{Kind: "tmux", SessionName: "mesh", WindowID: "@7"}
	if _, circle, source, err := placementCircle(p); err != nil || circle != "mesh" || source != "tmux" {
		t.Fatalf("session boundary: circle %q source %q err %v", circle, source, err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".repowire"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".repowire", "config.yaml"), []byte("daemon:\n  circle_boundary: window\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, circle, source, err := placementCircle(p); err != nil || circle != "window-7" || source != "tmux_window" {
		t.Fatalf("window boundary: circle %q source %q err %v", circle, source, err)
	}
	rex := placement{Kind: "rex", SessionName: "mesh", WindowID: "window:01a27fb9-8a2d-7ed8-9da4-aa8b12a6e85c"}
	if _, _, source, _ := placementCircle(rex); source != "tmux_window" {
		t.Fatalf("rex block under the window boundary: source %q", source)
	}
	if _, circle, source, _ := placementCircle(placement{}); circle != "" || source != "" {
		t.Fatalf("no place resolved circle %q source %q", circle, source)
	}
}

// A ws-hook started for a rex block (by SessionStart, or by rehook from the
// daemon, which has no rex environment) is told its block and server, never
// handed a $TMUX built from a rex address; a tmux pane still gets its $TMUX.
func TestPlaceEnvNamesTheServerByPlug(t *testing.T) {
	t.Setenv("TMUX", "")
	rex := proto.Pane{Socket: "unix:///home/dev/rex/server.sock", ID: "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"}
	got := placeEnv(rex)
	if len(got) != 2 || got[0] != "REX_BLOCK="+rex.ID || got[1] != "REX_SERVER="+rex.Socket {
		t.Fatalf("rex block env = %v", got)
	}
	if got := placeEnv(proto.Pane{Socket: "/tmp/tmux-1/default", ID: "%3"}); len(got) != 1 || got[0] != "TMUX=/tmp/tmux-1/default,0,0" {
		t.Fatalf("tmux pane env = %v", got)
	}
}
