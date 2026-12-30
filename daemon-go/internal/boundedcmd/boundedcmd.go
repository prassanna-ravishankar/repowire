// Package boundedcmd runs a helper program that must not outlive its
// deadline, whatever it started.
package boundedcmd

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// WaitDelay caps how long Wait lingers for inherited output pipes once the
// program has exited or its process group was killed.
const WaitDelay = 500 * time.Millisecond

// Command builds a command that runs in its own process group. When ctx ends
// the whole group is killed, so a grandchild holding an output pipe cannot
// keep the call alive past ctx's deadline + WaitDelay.
func Command(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd) }
	cmd.WaitDelay = WaitDelay
	return cmd
}

// Output is cmd.Output for a cmd built by Command. When the call fails it
// also kills what the program left running in its group: a child that
// outlived it is what held the pipes.
func Output(cmd *exec.Cmd) ([]byte, error) {
	out, err := cmd.Output()
	if err != nil && cmd.Process != nil {
		_ = killGroup(cmd)
	}
	return out, err
}

func killGroup(cmd *exec.Cmd) error {
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}
