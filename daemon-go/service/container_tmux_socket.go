package service

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

var ownTmuxSocket struct {
	sync.Mutex
	env, socket string
	unknownAt   time.Time // when tmux last gave no answer for env
	// unread is why tmux named no server: nil when it said none runs (an
	// answer), else its failure (no answer).
	unread error
}

// tmuxUnknownTTL is how long an unknown answer stands before tmux is asked
// again: a server started later is seen within it, and a host with no server
// forks tmux at most once per it rather than on every pane lookup (#1120).
const tmuxUnknownTTL = 5 * time.Second

// tmuxSocketNow is the clock TmuxServerSocket reads; tests replace it.
var tmuxSocketNow = time.Now

// TmuxServerSocket is the canonical socket of the tmux server the daemon's own
// tmux calls reach (spawn, restart, kill, capture): tmux is asked through the
// same TmuxCommand, so it cannot disagree with them, under launchd or not.
// "" while no server answers: unknown, so pane matches fall back to the id
// alone. A known answer is kept for as long as the environment a bare tmux
// reads to pick its server is the same (in the daemon, for good); an unknown
// one for tmuxUnknownTTL.
func TmuxServerSocket() string {
	socket, _ := tmuxServerState()
	return socket
}

// LocalServerState is the daemon's own tmux server and why it names none,
// from one discovery: "" with a nil error is tmux saying no server runs. A
// reader deciding on that pair takes it here, never from two reads a
// discovery could fall between (#1513 review). Tests replace it with
// LocalServerSocket.
var LocalServerState = tmuxServerState

func tmuxServerState() (string, error) {
	env := os.Getenv("TMUX") + "\x00" + os.Getenv("TMUX_TMPDIR") + "\x00" + os.Getenv("PATH")
	ownTmuxSocket.Lock()
	defer ownTmuxSocket.Unlock()
	if ownTmuxSocket.env == env {
		if ownTmuxSocket.socket != "" {
			return ownTmuxSocket.socket, nil
		}
		if !ownTmuxSocket.unknownAt.IsZero() && tmuxSocketNow().Sub(ownTmuxSocket.unknownAt) < tmuxUnknownTTL {
			return "", ownTmuxSocket.unread
		}
	}
	cmd, cancel := TmuxCommand("display-message", "-p", "#{socket_path}")
	defer cancel()
	out, err := cmd.Output()
	socket := ""
	if err == nil {
		socket = proto.CanonicalSocket(strings.TrimSpace(string(out)))
	}
	ownTmuxSocket.env, ownTmuxSocket.socket, ownTmuxSocket.unknownAt, ownTmuxSocket.unread = env, socket, time.Time{}, nil
	if socket == "" {
		ownTmuxSocket.unknownAt = tmuxSocketNow()
		ownTmuxSocket.unread = tmuxServerUnread(err, out)
	}
	return socket, ownTmuxSocket.unread
}

// tmuxServerUnread is why a socket discovery named no server: nil when tmux
// said no server runs, else the non-answer.
func tmuxServerUnread(err error, out []byte) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if _, none := tmuxNoServerAt(strings.TrimSpace(string(exit.Stderr))); none {
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("tmux did not say which server is the daemon's: %w%s", err, tmuxStderr(err))
	}
	return fmt.Errorf("tmux gave an unreadable socket path: %q", out)
}

// LocalServerUnread is why LocalServerSocket names no server: nil when tmux
// said none runs, else the error of a discovery that got no answer. Tests
// replace it with LocalServerSocket.
var LocalServerUnread = func() error {
	ownTmuxSocket.Lock()
	defer ownTmuxSocket.Unlock()
	return ownTmuxSocket.unread
}

// LocalPane is place id on the daemon's own server: the tmux server every
// daemon tmux call (probe, spawn, kill, capture) reaches, or for a rex block
// the rex server the rex plug reaches. Tests replace LocalServerSocket to
// stand in for a tmux server.
func LocalPane(id string) proto.Pane {
	if proto.IsRexPlace(id) { // a block or a window
		return proto.Pane{Socket: RexServerAddress(), ID: id}
	}
	return proto.Pane{Socket: LocalServerSocket(), ID: id}
}

var LocalServerSocket = TmuxServerSocket

// TestDaemonSocket is the daemon's own tmux server in tests that pin
// LocalServerSocket; nothing listens on it.
const TestDaemonSocket = "/nonexistent-repowire-test/daemon/tmux-0/default"
