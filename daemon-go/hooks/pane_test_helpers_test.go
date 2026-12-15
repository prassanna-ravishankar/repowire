package hooks

import (
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/internal/tmuxtest"
	"github.com/repowire/repowire/daemon-go/proto"
)

// testSocket stands in for one tmux server in tests that keep pane state
// without a real server.
const testSocket = "/nonexistent-repowire-test/tmux-0/default"

// testPane is pane id on the test server (#1399: hook state is keyed by
// server and pane, never by a bare id).
func testPane(id string) proto.Pane { return proto.Pane{Socket: testSocket, ID: id} }

// srvPane is pane id on srv, a real tmuxtest server.
func srvPane(srv *tmuxtest.Server, id string) proto.Pane {
	return proto.Pane{Socket: proto.CanonicalSocket(srv.Socket), ID: id}
}

// fakeWSHook starts a process that ps shows as a ws-hook ("repowire ws-hook
// ..."), as liveHookPID requires, and stops it when the test ends.
func fakeWSHook(t *testing.T) *exec.Cmd {
	t.Helper()
	hook := exec.Command("/bin/bash", "-c", `exec -a "repowire ws-hook" sleep 30`)
	if err := hook.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hook.Process.Kill(); _, _ = hook.Process.Wait() })
	// exec replaces bash: wait until ps shows the new command line.
	for i := 0; i < 50; i++ {
		if out, _ := exec.Command("ps", "-o", "command=", "-p", strconv.Itoa(hook.Process.Pid)).Output(); strings.HasPrefix(string(out), "repowire ws-hook") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	return hook
}
