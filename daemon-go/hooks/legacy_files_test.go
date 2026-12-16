package hooks

import (
	"os"
	"path/filepath"
	"testing"
)

// LegacyPaneOwner reads the bare-numbered file a pre-#1399 hook wrote for a
// pane id, and nothing for an id with no bare number.
func TestLegacyPaneOwner(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for name, owner := range map[string]string{"ws-hook-7.meta.json": "repow-1-old", "ws-hook-7x.meta.json": "repow-1-not-a-pane"} {
		if err := os.WriteFile(filepath.Join(paneLogsDir(), name), []byte(`{"peer_id":"`+owner+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for id, want := range map[string]string{"%7": "repow-1-old", "7": "repow-1-old", "%8": "", "%7x": "", "": "", "%": ""} {
		if got := LegacyPaneOwner(id); got != want {
			t.Errorf("LegacyPaneOwner(%q) = %q, want %q", id, got, want)
		}
	}
}
