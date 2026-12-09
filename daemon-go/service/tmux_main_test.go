package service

import (
	"os"
	"testing"

	"github.com/repowire/repowire/daemon-go/internal/acptest"
	"github.com/repowire/repowire/daemon-go/internal/tmuxtest"
)

// TestMain keeps every test in this package away from the live tmux server.
// Re-executed as acptest's fake agent, the binary is that agent instead.
func TestMain(m *testing.M) {
	acptest.RunIfAgent()
	os.Exit(tmuxtest.Main(m))
}
