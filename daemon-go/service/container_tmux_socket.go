package service

import (
	"os"
	"strings"
	"sync"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

var ownTmuxSocket struct {
	sync.Mutex
	env, socket string
	unknownAt   time.Time // when tmux last gave no answer for env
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
	env := os.Getenv("TMUX") + "\x00" + os.Getenv("TMUX_TMPDIR") + "\x00" + os.Getenv("PATH")
	ownTmuxSocket.Lock()
	defer ownTmuxSocket.Unlock()
	if ownTmuxSocket.env == env {
		if ownTmuxSocket.socket != "" {
			return ownTmuxSocket.socket
		}
		if !ownTmuxSocket.unknownAt.IsZero() && tmuxSocketNow().Sub(ownTmuxSocket.unknownAt) < tmuxUnknownTTL {
			return ""
		}
	}
	cmd, cancel := TmuxCommand("display-message", "-p", "#{socket_path}")
	defer cancel()
	out, err := cmd.Output()
	socket := ""
	if err == nil {
		socket = proto.CanonicalSocket(strings.TrimSpace(string(out)))
	}
	ownTmuxSocket.env, ownTmuxSocket.socket, ownTmuxSocket.unknownAt = env, socket, time.Time{}
	if socket == "" {
		ownTmuxSocket.unknownAt = tmuxSocketNow()
	}
	return socket
}

// LocalPane is place id on the daemon's own server: the tmux server every
// daemon tmux call (probe, spawn, kill, capture) reaches, or for a rex block
// the rex server the rex plug reaches. Tests replace LocalServerSocket to
// stand in for a tmux server.
func LocalPane(id string) proto.Pane {
	if proto.IsRexBlock(id) {
		return proto.Pane{Socket: RexServerAddress(), ID: id}
	}
	return proto.Pane{Socket: LocalServerSocket(), ID: id}
}

var LocalServerSocket = TmuxServerSocket

// TestDaemonSocket is the daemon's own tmux server in tests that pin
// LocalServerSocket; nothing listens on it.
const TestDaemonSocket = "/nonexistent-repowire-test/daemon/tmux-0/default"
