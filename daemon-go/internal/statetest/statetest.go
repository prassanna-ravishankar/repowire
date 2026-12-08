// Package statetest gives tests a fresh state database without paying for
// its migrations each time. Under -race, migrating a new store costs ~85ms
// against ~12ms to open an already-migrated copy, and the hub package alone
// opens hundreds. The template is a store NewStore migrated once per test
// binary and closed (which checkpoints its WAL into the file); a copy of it
// is exactly what a fresh store is, so NewStore opens it without migrating.
package statetest

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/repowire/repowire/daemon-go/state"
)

var (
	once     sync.Once
	template []byte
	buildErr error
)

func build() {
	dir, err := os.MkdirTemp("", "statetest-")
	if err != nil {
		buildErr = err
		return
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "state.db")
	s, err := state.NewStore(path)
	if err != nil {
		buildErr = err
		return
	}
	if err := s.Close(); err != nil {
		buildErr = err
		return
	}
	template, buildErr = os.ReadFile(path)
}

// NewStore opens the store at path, as state.NewStore does: a path with no
// database yet starts as a copy of the migrated template, and an existing
// one (a test's restart) is reopened as it is. It is closed when the test
// ends.
func NewStore(tb testing.TB, path string) *state.Store {
	tb.Helper()
	if _, err := os.Stat(path); os.IsNotExist(err) {
		once.Do(build)
		if buildErr != nil {
			tb.Fatalf("statetest: build the template store: %v", buildErr)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			tb.Fatal(err)
		}
		if err := os.WriteFile(path, template, 0o600); err != nil {
			tb.Fatal(err)
		}
	}
	s, err := state.NewStore(path)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = s.Close() })
	return s
}
