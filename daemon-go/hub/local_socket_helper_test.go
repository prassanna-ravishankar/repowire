package hub

import (
	"github.com/repowire/repowire/daemon-go/service"
)

// daemonSocket is the daemon's own tmux server in tests (TestMain pins
// service.LocalServerSocket): a peer registered from a pane there carries
// it, as hooks have since #1110.
func daemonSocket() *string {
	s := service.LocalServerSocket()
	return &s
}
