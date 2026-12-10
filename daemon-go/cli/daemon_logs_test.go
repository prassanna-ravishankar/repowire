package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The log is moved aside when it grows past its limit (#1152), so following
// it follows the name, not the file first opened.
func TestDaemonLogsFollowsTheName(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the services log to files only under launchd")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".repowire", "daemon.log")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var ran []string
	was := runExternal
	runExternal = func(name string, args ...string) int { ran = append([]string{name}, args...); return 0 }
	t.Cleanup(func() { runExternal = was })
	if code := runDaemonLogs([]string{"-f"}); code != 0 || strings.Join(ran, " ") != "tail -n 50 -F "+path {
		t.Fatalf("daemon logs -f = %d, ran %q", code, ran)
	}
}
