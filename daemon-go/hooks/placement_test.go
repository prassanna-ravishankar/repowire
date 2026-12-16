package hooks

import (
	"os"
	"path/filepath"
	"testing"
)

// circle_source stays "tmux" / "tmux_window" for a tmux place, and outside
// any plug there is no circle to source (callers fall back to a spawn hint).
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
	if _, circle, _, _ := placementCircle(placement{}); circle != "" {
		t.Fatalf("no place resolved circle %q", circle)
	}
}
