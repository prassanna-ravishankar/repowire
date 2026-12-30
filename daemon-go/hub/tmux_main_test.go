package hub

import (
	"os"
	"testing"

	"github.com/repowire/repowire/daemon-go/internal/acptest"
	"github.com/repowire/repowire/daemon-go/internal/tmuxtest"
	"github.com/repowire/repowire/daemon-go/service"
)

// TestMain keeps every test in this package away from the live tmux server.
// Re-executed as acptest's fake agent, the binary is that agent instead.
func TestMain(m *testing.M) {
	acptest.RunIfAgent()
	// The daemon's own tmux server, for code that asks which panes are its
	// own (#1399). No server runs there: tests that need one start a tmuxtest
	// server and point service.LocalServerSocket at it.
	service.LocalServerSocket = func() string { return service.TestDaemonSocket }
	service.LocalServerState = func() (string, error) { return service.LocalServerSocket(), service.LocalServerUnread() }
	os.Exit(tmuxtest.Main(m))
}
