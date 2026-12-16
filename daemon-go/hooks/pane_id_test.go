package hooks

import (
	"testing"

	"github.com/repowire/repowire/daemon-go/internal/tmuxtest"
)

// A hook with $TMUX set but no TMUX_PANE, outside every pane's process tree,
// must not claim a pane. An untargeted display-message answered with the
// session's active pane, binding the peer to another window (#647).
func TestGetPaneIDOutsideEveryPaneFailsClosed(t *testing.T) {
	srv := tmuxtest.New(t, tmuxtest.FollowEnv())
	srv.Start("-s", "probe", "sleep 30")
	t.Setenv("TMUX", srv.TMUX())
	t.Setenv("TMUX_PANE", "")
	if active, err := srv.Run("display-message", "-p", "-t", "probe:", "#{pane_id}"); err != nil || active == "" {
		t.Fatalf("active pane: %q %v", active, err)
	}
	if pane := getPaneID(); pane != "" {
		t.Fatalf("getPaneID() = %q, want \"\": this process runs in no pane", pane)
	}
}

// A rex block names itself by $REX_BLOCK, as a tmux pane does by $TMUX_PANE,
// and its server by $REX_SERVER. A tmux pane wins over an inherited
// $REX_BLOCK: a tmux started inside a rex tab is the innermost place.
func TestGetPaneIDNamesARexBlockAfterTmux(t *testing.T) {
	const block, server = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac", "unix:///home/dev/rex/server.sock"
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	t.Setenv("REX_BLOCK", block)
	t.Setenv("REX_SERVER", server)
	if pane := ownPane(); pane.ID != block || pane.Socket != server {
		t.Fatalf("ownPane() = %+v, want the rex block on its server", pane)
	}
	if socket := tmuxSocket(); socket != "" {
		t.Fatalf("tmuxSocket() = %q for a rex block, want none", socket)
	}
	t.Setenv("TMUX_PANE", "%3")
	if pane := getPaneID(); pane != "%3" {
		t.Fatalf("getPaneID() = %q, want the tmux pane", pane)
	}
	t.Setenv("TMUX_PANE", "")
	t.Setenv("REX_BLOCK", "not-a-block")
	if pane := getPaneID(); pane != "" {
		t.Fatalf("getPaneID() = %q for a malformed REX_BLOCK, want none", pane)
	}
}
