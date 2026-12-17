package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTheServiceDatabaseComesFromTheServicesOwnDefinition(t *testing.T) {
	home, _ := os.UserHomeDir()
	def := filepath.Join(home, ".repowire", "state.db")
	t.Setenv("REPOWIRE_STATE_DB", "/shell/only.db") // the shell's, never the service's
	for name, tc := range map[string]struct {
		got  func() (string, bool)
		want string
		ok   bool
	}{
		"launchd default": {func() (string, bool) { return launchdStateDB([]byte(`{"ProgramArguments":["/bin/repowire","serve"]}`)) }, def, true},
		"launchd env": {func() (string, bool) {
			return launchdStateDB([]byte(`{"ProgramArguments":["/bin/repowire","serve"],"EnvironmentVariables":{"REPOWIRE_STATE_DB":"/srv/a.db"}}`))
		}, "/srv/a.db", true},
		"launchd flag": {func() (string, bool) {
			return launchdStateDB([]byte(`{"ProgramArguments":["/bin/repowire","serve","-db","/x.db"]}`))
		}, "", false},
		"launchd garbage": {func() (string, bool) { return launchdStateDB([]byte(`nope`)) }, "", false},
		"systemd default": {func() (string, bool) {
			return systemdStateDB("LoadState=loaded\nEnvironment=\nEnvironmentFiles=\nExecStart={ path=/bin/repowire ; argv[]=/bin/repowire serve ; }\n")
		}, def, true},
		"systemd drop-in": {func() (string, bool) {
			return systemdStateDB("LoadState=loaded\nEnvironment=A=b REPOWIRE_STATE_DB=/srv/b.db\nEnvironmentFiles=\nExecStart={ argv[]=/bin/repowire serve ; }\n")
		}, "/srv/b.db", true},
		"systemd env file": {func() (string, bool) {
			return systemdStateDB("LoadState=loaded\nEnvironment=\nEnvironmentFiles=/etc/rw (ignore_errors=no)\nExecStart={ argv[]=/bin/repowire serve ; }\n")
		}, "", false},
		"systemd flag": {func() (string, bool) {
			return systemdStateDB("LoadState=loaded\nEnvironment=\nEnvironmentFiles=\nExecStart={ argv[]=/bin/repowire serve --db=/x.db ; }\n")
		}, "", false},
		"systemd not found": {func() (string, bool) { return systemdStateDB("LoadState=not-found\n") }, "", false},
	} {
		got, ok := tc.got()
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s: got (%q, %v), want (%q, %v)", name, got, ok, tc.want, tc.ok)
		}
	}
}

func TestSameDBFollowsLinks(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "state.db")
	if err := os.WriteFile(db, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.db")
	if err := os.Symlink(db, link); err != nil {
		t.Fatal(err)
	}
	if !sameDB(db, dir+"/./state.db") || !sameDB(link, db) || sameDB(db, filepath.Join(dir, "other.db")) {
		t.Fatal("sameDB")
	}
}
