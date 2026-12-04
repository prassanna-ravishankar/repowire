package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// A log from before the Umask keeps its old mode until setup makes it the
// owner's alone; a missing log is left alone.
func TestPrivateLogTightensAnOpenLog(t *testing.T) {
	dir := t.TempDir()
	open := filepath.Join(dir, "daemon.log")
	if err := os.WriteFile(open, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	privateLog(open)
	if info, _ := os.Stat(open); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", info.Mode().Perm())
	}
	privateLog(filepath.Join(dir, "missing.log"))
}
