package acp

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// Command is how to start an agent's ACP server.
type Command struct {
	Path   string
	Args   []string
	Dir    string
	Env    []string  // the whole environment; nil inherits the daemon's
	Stderr io.Writer // the agent's own log output; nil discards it
}

// Process is an agent's ACP server running as a child in its own process
// group, with a Client on its stdio.
type Process struct {
	*Client
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	exited chan struct{}
	err    error
}

// Start runs cmd and connects a Client to it. It does not initialize: the
// caller does, so it can bound that with its own context.
func Start(cmd Command, h Handler) (*Process, error) {
	c := exec.Command(cmd.Path, cmd.Args...)
	c.Dir, c.Env, c.Stderr = cmd.Dir, cmd.Env, cmd.Stderr
	// Its own group, so Stop can end the agent and everything it started,
	// and never signal a group it did not create.
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := c.StdinPipe()
	if err != nil {
		return nil, err
	}
	// Our own pipe, not StdoutPipe: Wait then reaps the agent as soon as it
	// exits, while the client reads to the end of whatever it wrote.
	stdout, agentOut, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	c.Stdout = agentOut
	err = c.Start()
	_ = agentOut.Close()
	if err != nil {
		_ = stdout.Close()
		return nil, err
	}
	p := &Process{cmd: c, stdin: stdin, exited: make(chan struct{})}
	p.Client = NewClient(stdout, stdin, h)
	go func() {
		p.err = c.Wait()
		close(p.exited)
	}()
	return p, nil
}

// PID is the agent's process id, which is also its process group id.
func (p *Process) PID() int { return p.cmd.Process.Pid }

// Exited is closed once the process has exited and been reaped.
func (p *Process) Exited() <-chan struct{} { return p.exited }

// ExitErr is how the process ended; valid after Exited is closed.
func (p *Process) ExitErr() error { return p.err }

// Stop ends the agent and everything in its process group: it closes the
// agent's stdin, asks the group to terminate, gives the group up to grace to
// exit (a tool may be shutting down cleanly after the agent is gone), then
// kills whatever is left. The group is the agent's own (Setpgid), so nothing
// else is signalled.
func (p *Process) Stop(grace time.Duration) error {
	_ = p.stdin.Close()
	pgid := p.PID()
	if pgid <= 1 {
		return errors.New("acp: no process group to stop")
	}
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	for deadline := time.Now().Add(grace); groupAlive(pgid) && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	select {
	case <-p.exited:
		return nil
	case <-time.After(5 * time.Second):
		return errors.New("acp: agent did not exit after SIGKILL")
	}
}

// groupAlive reports whether any process is left in the group.
func groupAlive(pgid int) bool {
	err := syscall.Kill(-pgid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
