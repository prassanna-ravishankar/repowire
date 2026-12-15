package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func loadMachineConfig(t *testing.T, yaml string) Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REPOWIRE_CONFIG", path)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return cfg
}

func hasMachineWarning(cfg Config) bool {
	return slices.ContainsFunc(cfg.Warnings, func(w string) bool { return strings.Contains(w, "daemon.machine_name") })
}

// daemon.machine_name names the machine in place of its hostname; the env
// var overrides the file; unset is the hostname (#1403).
func TestMachineNameTakesPrecedenceOverTheHostname(t *testing.T) {
	t.Setenv("REPOWIRE_DAEMON__MACHINE_NAME", "")
	cfg := loadMachineConfig(t, "daemon:\n  machine_name: desk-2\n")
	if name := ResolveMachineName(cfg.Daemon, "old"); name != "desk-2" || hasMachineWarning(cfg) {
		t.Fatalf("configured name = %q, warnings %v", name, cfg.Warnings)
	}
	t.Setenv("REPOWIRE_DAEMON__MACHINE_NAME", "native-b")
	if cfg, _ = Load(); ResolveMachineName(cfg.Daemon, "") != "native-b" {
		t.Fatalf("env override = %q", cfg.Daemon.MachineName)
	}
	host, _ := os.Hostname()
	if name := ResolveMachineName(DaemonConfig{}, "old"); name != host {
		t.Fatalf("unset = %q, want the hostname %q", name, host)
	}
}

// A machine_name that cannot be used, a bad string or a YAML type error, does
// not stop the daemon (a KeepAlive service would crash-loop) and does not
// rename the machine: the load warns, naming the key and not the value, and
// the machine keeps the name it ran as, or its hostname on a first start.
func TestAnUnusableMachineNameKeepsTheRecordedName(t *testing.T) {
	t.Setenv("REPOWIRE_DAEMON__MACHINE_NAME", "")
	host, _ := os.Hostname()
	for _, yaml := range []string{
		"daemon:\n  machine_name: \"bob@desk\"\n",
		"daemon:\n  machine_name: [desk]\n",
		"daemon:\n  machine_name: \"" + strings.Repeat("x", 64) + "\"\n",
	} {
		cfg := loadMachineConfig(t, yaml)
		if !cfg.Daemon.MachineNameInvalid || !hasMachineWarning(cfg) {
			t.Fatalf("%q: invalid %v, warnings %v", yaml, cfg.Daemon.MachineNameInvalid, cfg.Warnings)
		}
		for _, w := range cfg.Warnings {
			if strings.Contains(w, "bob@desk") {
				t.Fatalf("the warning quotes the value: %q", w)
			}
		}
		if name := ResolveMachineName(cfg.Daemon, "desk-1"); name != "desk-1" {
			t.Fatalf("%q: with a recorded name = %q, want it kept", yaml, name)
		}
		if name := ResolveMachineName(cfg.Daemon, ""); name != host {
			t.Fatalf("%q: on a first start = %q, want the hostname", yaml, name)
		}
	}
	t.Setenv("REPOWIRE_DAEMON__MACHINE_NAME", "desk-3")
	if cfg := loadMachineConfig(t, "daemon:\n  machine_name: [desk]\n"); ResolveMachineName(cfg.Daemon, "desk-1") != "desk-3" {
		t.Fatal("a valid env override did not win over a mistyped file value")
	}
}

func TestMachineNamesAreHostnameStyle(t *testing.T) {
	for _, name := range []string{"bob@desk", "has space", "a/b", "-lead", strings.Repeat("x", 64)} {
		if machineNameProblem(name) == "" {
			t.Errorf("%q accepted", name)
		}
	}
	for _, name := range []string{"", "desk", "Prass-MacBook.local", "native_b", strings.Repeat("x", 63)} {
		if p := machineNameProblem(name); p != "" {
			t.Errorf("%q refused: %s", name, p)
		}
	}
}
