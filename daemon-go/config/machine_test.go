package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// daemon.machine_name names the machine in place of its hostname; the env
// var overrides the file; unset is the hostname (#1403).
func TestMachineNameTakesPrecedenceOverTheHostname(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("daemon:\n  machine_name: desk-2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REPOWIRE_CONFIG", path)
	t.Setenv("REPOWIRE_DAEMON__MACHINE_NAME", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if name, err := ResolveMachineName(cfg.Daemon); err != nil || name != "desk-2" {
		t.Fatalf("configured name = %q %v", name, err)
	}
	t.Setenv("REPOWIRE_DAEMON__MACHINE_NAME", "native-b")
	if cfg, _ = Load(); cfg.Daemon.MachineName != "native-b" {
		t.Fatalf("env override = %q", cfg.Daemon.MachineName)
	}
	host, _ := os.Hostname()
	if name, err := ResolveMachineName(DaemonConfig{}); err != nil || name != host {
		t.Fatalf("unset = %q %v, want the hostname %q", name, err, host)
	}
}

// A configured name that cannot be a machine name stops the daemon, never
// falls back to the hostname: the identity must not change silently.
func TestAnInvalidMachineNameIsAnError(t *testing.T) {
	for _, name := range []string{"bob@desk", "has space", "a/b", "-lead", strings.Repeat("x", 64)} {
		if got, err := ResolveMachineName(DaemonConfig{MachineName: name}); err == nil {
			t.Errorf("%q resolved to %q", name, got)
		}
	}
	for _, name := range []string{"desk", "Prass-MacBook.local", "native_b", strings.Repeat("x", 63)} {
		if got, err := ResolveMachineName(DaemonConfig{MachineName: name}); err != nil || got != name {
			t.Errorf("%q = %q %v", name, got, err)
		}
	}
}

// A mistyped machine_name fails the load, as the other core daemon keys do,
// rather than run as the hostname.
func TestAMistypedMachineNameFailsTheLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("daemon:\n  machine_name: [desk]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REPOWIRE_CONFIG", path)
	t.Setenv("REPOWIRE_DAEMON__MACHINE_NAME", "")
	if _, err := Load(); err == nil {
		t.Fatal("a mistyped machine_name loaded")
	}
}
