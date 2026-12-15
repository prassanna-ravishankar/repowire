package hub

import (
	"testing"

	"github.com/repowire/repowire/daemon-go/internal/tmuxtest"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// daemonSocket is the daemon's own tmux server in tests (TestMain pins
// service.LocalServerSocket): a peer registered from a pane there carries
// it, as hooks have since #1110.
func daemonSocket() *string {
	s := service.LocalServerSocket()
	return &s
}

// pinDaemonServer makes srv the daemon's own tmux server for this test: the
// one tmuxtest's shim already points a bare tmux at (#1399).
func pinDaemonServer(t *testing.T, srv *tmuxtest.Server) {
	t.Helper()
	old, sock := service.LocalServerSocket, proto.CanonicalSocket(srv.Socket)
	service.LocalServerSocket = func() string { return sock }
	t.Cleanup(func() { service.LocalServerSocket = old })
}
