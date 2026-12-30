package service

import (
	"context"
	"os/exec"
	"strings"
	"time"

	"github.com/repowire/repowire/daemon-go/internal/boundedcmd"
	"github.com/repowire/repowire/daemon-go/tmuxcmd"
)

// tmuxTimeout and processQueryTimeout bound the daemon's tmux and ps calls.
const (
	tmuxTimeout         = 5 * time.Second
	processQueryTimeout = 2 * time.Second
)

// BoundedCommand is a boundedcmd.Command that ends at timeout.
func BoundedCommand(timeout time.Duration, name string, args ...string) (*exec.Cmd, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	return boundedcmd.Command(ctx, name, args...), cancel
}

// TmuxCommand is a tmux invocation bounded by tmuxTimeout, with tmuxcmd's
// arguments (UTF-8 output under any locale, #1402).
func TmuxCommand(args ...string) (*exec.Cmd, context.CancelFunc) {
	return BoundedCommand(tmuxTimeout, "tmux", tmuxcmd.Args(args...)...)
}

// PSOutput runs ps bounded by processQueryTimeout and returns trimmed stdout.
func PSOutput(args ...string) (string, error) {
	cmd, cancel := BoundedCommand(processQueryTimeout, "ps", args...)
	defer cancel()
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}
