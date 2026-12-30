package boundedcmd

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A child holding the output pipe neither outlives the call nor holds it up,
// whether the program waits for it, leaves it behind, or fails.
func TestOutputEndsWithItsDeadlineAndLeavesNoChild(t *testing.T) {
	const timeout = 2 * time.Second // room for the script to start its child
	for name, end := range map[string]string{"waits": "wait", "exits": "exit 0", "fails": "exit 3"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pidFile := filepath.Join(t.TempDir(), "child")
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			start := time.Now()
			_, err := Output(Command(ctx, "/bin/sh", "-c", `sleep 30 & echo $! > "$0"; `+end, pidFile))
			if took := time.Since(start); took > timeout+WaitDelay+time.Second {
				t.Errorf("the call took %s", took)
			}
			if err == nil {
				t.Error("output cut short passed for a complete answer")
			}
			if name == "exits" && !errors.Is(err, exec.ErrWaitDelay) {
				t.Errorf("err = %v, want exec.ErrWaitDelay", err)
			}
			raw, readErr := os.ReadFile(pidFile)
			child, convErr := strconv.Atoi(strings.TrimSpace(string(raw)))
			if readErr != nil || convErr != nil {
				t.Fatalf("the script started no child: %v %v", readErr, convErr)
			}
			// A killed orphan stays visible until init reaps it.
			for deadline := time.Now().Add(3 * time.Second); syscall.Kill(child, 0) == nil; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					_ = syscall.Kill(child, syscall.SIGKILL)
					t.Fatal("the child is still running")
				}
			}
		})
	}
}

func TestOutputReturnsWhatTheProgramPrints(t *testing.T) {
	if out, err := Output(Command(context.Background(), "/bin/echo", "hi")); err != nil || string(out) != "hi\n" {
		t.Fatalf("output = %q, %v", out, err)
	}
}
