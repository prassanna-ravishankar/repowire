package cli

import (
	"strings"
	"testing"
)

// rehook --stale says which agents' hooks run an older binary, the command
// that replaces them, and which ones could not be replaced (#703).
func TestPrintStaleHooks(t *testing.T) {
	var code int
	out := captureStdout(t, func() {
		code = printStaleHooks(map[string]any{"daemon_build": "0.23.8", "applied": false, "peers": []any{
			map[string]any{"display_name": "alpha", "hook_build": "0.23.7"},
			map[string]any{"display_name": "beta"},
		}})
	})
	if code != 0 || !strings.Contains(out, "alpha: hook on 0.23.7") || !strings.Contains(out, "beta: hook on an older build") ||
		!strings.Contains(out, "2 agent hook(s)") || !strings.Contains(out, "repowire peers rehook --stale --apply") {
		t.Fatalf("dry run (%d):\n%s", code, out)
	}
	out = captureStdout(t, func() {
		code = printStaleHooks(map[string]any{"daemon_build": "0.23.8", "applied": true, "peers": []any{
			map[string]any{"display_name": "alpha", "hook_build": "0.23.7"},
			map[string]any{"display_name": "beta", "error": map[string]any{"error": "pane_unverified", "hint": "Could not prove the pane belongs to this peer"}},
		}})
	})
	if code != 1 || !strings.Contains(out, "alpha: hook on 0.23.7, replaced") || !strings.Contains(out, "beta: hook on an older build; not replaced: Could not prove") || strings.Contains(out, "Replace them with") {
		t.Fatalf("apply (%d):\n%s", code, out)
	}
	out = captureStdout(t, func() { code = printStaleHooks(map[string]any{"daemon_build": "0.23.8", "peers": []any{}}) })
	if code != 0 || !strings.Contains(out, "Every agent's hook runs this daemon's build (0.23.8)") {
		t.Fatalf("none (%d):\n%s", code, out)
	}
}
