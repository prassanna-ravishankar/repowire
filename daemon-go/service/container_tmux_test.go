package service

import (
	"os/exec"
	"testing"
	"time"
)

// Only tmux's own answer that a pane is gone counts (#1399, D's review): no
// such pane, or no server on the socket. A timeout, or any other failure, is
// not evidence, and the hold stands (mutation: any error is gone).
func TestOnlyTmuxsAnswerProvesAPaneGone(t *testing.T) {
	run := func(script string, timeout time.Duration) ([]byte, error) {
		cmd, cancel := BoundedCommand(timeout, "/bin/sh", "-c", script)
		defer cancel()
		return cmd.Output()
	}
	for _, tc := range []struct {
		name, script string
		timeout      time.Duration
		gone, sure   bool
	}{
		{"the pane", `echo %42`, time.Second, false, true},
		{"no such pane", `echo "can't find pane: %42" >&2; exit 1`, time.Second, true, true},
		{"no server", `echo "no server running on /tmp/tmux-1/default" >&2; exit 1`, time.Second, true, true},
		{"no socket", `echo "error connecting to /tmp/tmux-1/default (No such file or directory)" >&2; exit 1`, time.Second, true, true},
		{"a timeout", `sleep 5`, 100 * time.Millisecond, false, false},
		{"another failure", `echo "server busy" >&2; exit 1`, time.Second, false, false},
	} {
		out, err := run(tc.script, tc.timeout)
		if gone, sure := tmuxPaneGoneFrom("%42", out, err); gone != tc.gone || sure != tc.sure {
			t.Errorf("%s: gone %v sure %v, want %v %v (err %v)", tc.name, gone, sure, tc.gone, tc.sure, err)
		}
	}
	if gone, sure := tmuxPaneGoneFrom("%42", nil, exec.ErrNotFound); gone || sure {
		t.Error("tmux not running as a command counted as the pane gone")
	}
}
