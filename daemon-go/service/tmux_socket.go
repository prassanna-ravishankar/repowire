package service

import (
	"os"
	"strings"
	"sync"

	"github.com/repowire/repowire/daemon-go/proto"
)

var ownTmuxSocket struct {
	sync.Mutex
	env, socket string
}

// TmuxServerSocket is the canonical socket of the tmux server the daemon's own
// tmux calls reach (spawn, restart, kill, capture): tmux is asked through the
// same TmuxCommand, so it cannot disagree with them, under launchd or not.
// "" while no server answers: unknown, so pane matches fall back to the id
// alone. A known answer is kept for as long as the environment a bare tmux
// reads to pick its server is the same (in the daemon, for good).
func TmuxServerSocket() string {
	env := os.Getenv("TMUX") + "\x00" + os.Getenv("TMUX_TMPDIR") + "\x00" + os.Getenv("PATH")
	ownTmuxSocket.Lock()
	defer ownTmuxSocket.Unlock()
	if ownTmuxSocket.socket != "" && ownTmuxSocket.env == env {
		return ownTmuxSocket.socket
	}
	cmd, cancel := TmuxCommand("display-message", "-p", "#{socket_path}")
	defer cancel()
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	ownTmuxSocket.env, ownTmuxSocket.socket = env, proto.CanonicalSocket(strings.TrimSpace(string(out)))
	return ownTmuxSocket.socket
}

// LocalPane is pane id in the daemon's own tmux server.
func LocalPane(id string) proto.Pane { return proto.Pane{Socket: TmuxServerSocket(), ID: id} }
