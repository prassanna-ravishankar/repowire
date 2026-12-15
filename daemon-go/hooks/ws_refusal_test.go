package hooks

import "testing"

// A hook stops on the daemon's pane-claim refusals (#1200, #1399) and on nothing
// else that is not already handled.
func TestRefusedHookCode(t *testing.T) {
	for _, tc := range []struct {
		response map[string]any
		want     string
	}{
		{map[string]any{"type": "error", "code": "agent_not_in_pane", "final": true}, "agent_not_in_pane"},
		{map[string]any{"type": "error", "code": "unproven_takeover", "final": true}, "unproven_takeover"},
		{map[string]any{"type": "error", "code": "foreign_tmux_server", "final": true}, "foreign_tmux_server"},
		{map[string]any{"type": "error", "code": "peer_retired"}, ""},
		{map[string]any{"type": "error", "error": "Registration failed"}, ""},
		{map[string]any{"type": "connected", "code": "agent_not_in_pane"}, ""},
	} {
		if got := refusedHookCode(tc.response); got != tc.want {
			t.Errorf("refusedHookCode(%v) = %q, want %q", tc.response, got, tc.want)
		}
	}
}
