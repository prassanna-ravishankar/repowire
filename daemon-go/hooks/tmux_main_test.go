package hooks

import (
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/internal/tmuxtest"
)

// standInLockEnv makes the test binary a stand-in ws-hook instead: it holds
// the named pane lock until it is stopped (see lockingWSHook).
const standInLockEnv = "REPOWIRE_TEST_STANDIN_LOCK"

// TestMain keeps every test in this package away from the live tmux server.
func TestMain(m *testing.M) {
	if path := os.Getenv(standInLockEnv); path != "" {
		if lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600); err == nil && syscall.Flock(int(lock.Fd()), syscall.LOCK_EX) == nil {
			time.Sleep(time.Minute)
		}
		os.Exit(0)
	}
	os.Exit(tmuxtest.Main(m))
}
