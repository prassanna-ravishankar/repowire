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
	if name := ResolveMachineName(cfg.Daemon, "old", true).Name; name != "desk-2" || hasMachineWarning(cfg) {
		t.Fatalf("configured name = %q, warnings %v", name, cfg.Warnings)
	}
	t.Setenv("REPOWIRE_DAEMON__MACHINE_NAME", "native-b")
	if cfg, _ = Load(); ResolveMachineName(cfg.Daemon, "", true).Name != "native-b" {
		t.Fatalf("env override = %q", cfg.Daemon.MachineName)
	}
	host, _ := os.Hostname()
	if name := ResolveMachineName(DaemonConfig{}, "old", true).Name; name != host {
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
		if name := ResolveMachineName(cfg.Daemon, "desk-1", true).Name; name != "desk-1" {
			t.Fatalf("%q: with a recorded name = %q, want it kept", yaml, name)
		}
		if name := ResolveMachineName(cfg.Daemon, "", true).Name; name != host {
			t.Fatalf("%q: on a first start = %q, want the hostname", yaml, name)
		}
	}
	t.Setenv("REPOWIRE_DAEMON__MACHINE_NAME", "desk-3")
	if cfg := loadMachineConfig(t, "daemon:\n  machine_name: [desk]\n"); ResolveMachineName(cfg.Daemon, "desk-1", true).Name != "desk-3" {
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

// With an unusable machine_name and a recorded name that could not be read
// (a transient store error), the start cannot tell a first start from a
// rename: it runs as the hostname and moves nothing, so a bad value never
// renames the machine (#1409). A usable name still settles.
func TestAnUnreadRecordedNameWithABadValueRenamesNothing(t *testing.T) {
	host, _ := os.Hostname()
	bad := DaemonConfig{MachineName: "", MachineNameInvalid: true}
	id := ResolveMachineName(bad, "", false)
	if id.Settle || id.Name != host || !strings.Contains(id.Warning, "renames nothing") {
		t.Fatalf("invalid name, unread record = %+v", id)
	}
	if id := ResolveMachineName(DaemonConfig{MachineName: "desk-2"}, "", false); !id.Settle || id.Name != "desk-2" || id.Warning != "" {
		t.Fatalf("valid name, unread record = %+v", id)
	}
	if id := ResolveMachineName(bad, "desk-1", true); !id.Settle || id.Name != "desk-1" || id.Warning != "" {
		t.Fatalf("invalid name, recorded desk-1 = %+v", id)
	}
}

// With no hostname, nothing recorded and no usable name, the machine runs as
// "unknown", a name two machines could share: it says so (#1409).
func TestTheUnknownFallbackWarns(t *testing.T) {
	saved := hostname
	t.Cleanup(func() { hostname = saved })
	hostname = func() (string, error) { return "", os.ErrNotExist }
	if id := ResolveMachineName(DaemonConfig{}, "", true); id.Name != "unknown" || !strings.Contains(id.Warning, "daemon.machine_name") {
		t.Fatalf("no hostname = %+v", id)
	}
	if id := ResolveMachineName(DaemonConfig{}, "desk-1", true); id.Name != "desk-1" || id.Warning != "" {
		t.Fatalf("no hostname, recorded desk-1 = %+v", id)
	}
}
