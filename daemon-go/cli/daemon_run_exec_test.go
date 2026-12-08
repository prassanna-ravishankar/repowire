package cli

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// `daemon run` is the daemon process itself: a SIGTERM to its pid alone stops
// the daemon and frees the port. As a wrapper around a serve child, it died
// and left serve holding the port (#1044).
func TestDaemonRunStopsOnASignalToItsPid(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "repowire")
	if out, err := exec.Command("go", "build", "-o", bin, "..").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	addr := "127.0.0.1:" + strconv.Itoa(port)

	cmd := exec.Command(bin, "daemon", "run", "--host", "127.0.0.1", "--port", strconv.Itoa(port), "--db", filepath.Join(dir, "state.db"))
	env := []string{"HOME=" + dir}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "REPOWIRE_") && !strings.HasPrefix(kv, "HOME=") {
			env = append(env, kv)
		}
	}
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	up := func() bool {
		c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			_ = c.Close()
		}
		return err == nil
	}
	deadline := time.Now().Add(20 * time.Second)
	for !up() {
		if time.Now().After(deadline) {
			t.Fatal("daemon never listened")
		}
		time.Sleep(50 * time.Millisecond)
	}

	if err := syscall.Kill(cmd.Process.Pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("daemon run did not stop on SIGTERM")
	}
	deadline = time.Now().Add(5 * time.Second)
	for up() {
		if time.Now().After(deadline) {
			t.Fatal("the port is still held after daemon run stopped: an orphaned serve")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
