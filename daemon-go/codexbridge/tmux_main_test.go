package codexbridge

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/repowire/repowire/daemon-go/internal/tmuxtest"
)

// TestMain keeps every test in this package away from the live tmux server
// and the live rex one: rexcmd finds a rex that says no server runs.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "repowire-no-rex-")
	if err != nil {
		panic(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rex"), []byte("#!/bin/sh\n"+noRexServer+"\n"), 0o700); err != nil {
		panic(err)
	}
	_ = os.Setenv("REX_BIN_DIR", dir)
	code := tmuxtest.Main(m)
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
