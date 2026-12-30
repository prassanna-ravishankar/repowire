// Package boundedcmd runs a helper program whose call must not outlast its
// deadline, whatever the program started.
package boundedcmd

import (
	"context"
	"os/exec"
	"syscall"
	"time"
)

// WaitDelay caps how long Wait lingers for inherited output pipes once the
// program has exited or its process group was killed.
const WaitDelay = 500 * time.Millisecond

// Command builds a command that runs in its own process group. When ctx ends
// while the program runs, the whole group is killed, and a process holding its
// output pipe cannot keep the call alive past ctx's deadline + WaitDelay. A
// child left by a program that exited by itself is not killed: once the program
// is reaped, its number may name another group. The call still returns, within
// WaitDelay of the exit.
func Command(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = WaitDelay
	return cmd
}
