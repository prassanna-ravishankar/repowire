package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/repowire/repowire/daemon-go/state"
)

// serviceStateDB is the state database the daemon's user service serves,
// read from the service's own definition (the launchd plist, or systemd's
// view of the unit with its drop-ins), not from this shell's environment.
// ok is false when that cannot be told: no service, an environment file, or
// a database chosen on the command line. A restart is then left to the
// operator, since it bounces the whole mesh.
func serviceStateDB() (path string, ok bool) {
	if runtime.GOOS == "darwin" {
		plist := home("Library", "LaunchAgents", serviceLabel()+".plist")
		out, err := exec.Command("/usr/bin/plutil", "-convert", "json", "-o", "-", plist).Output()
		if err != nil {
			return "", false
		}
		return launchdStateDB(out)
	}
	out, err := exec.Command("systemctl", "--user", "show", "repowire.service", "-p", "LoadState", "-p", "Environment", "-p", "EnvironmentFiles", "-p", "ExecStart").Output()
	if err != nil {
		return "", false
	}
	return systemdStateDB(string(out))
}

// launchdStateDB reads the database from a launchd plist, as JSON.
func launchdStateDB(plistJSON []byte) (string, bool) {
	var job struct {
		ProgramArguments     []string
		EnvironmentVariables map[string]string
	}
	if err := json.Unmarshal(plistJSON, &job); err != nil || len(job.ProgramArguments) == 0 || choosesDB(job.ProgramArguments) {
		return "", false
	}
	return state.PathFor(job.EnvironmentVariables["REPOWIRE_STATE_DB"]), true
}

// systemdStateDB reads the database from `systemctl show` of the unit.
func systemdStateDB(show string) (string, bool) {
	props := map[string]string{}
	for _, line := range strings.Split(show, "\n") {
		if k, v, found := strings.Cut(line, "="); found {
			props[k] = v
		}
	}
	if props["LoadState"] != "loaded" || props["EnvironmentFiles"] != "" || choosesDB(strings.Fields(props["ExecStart"])) {
		return "", false
	}
	env := ""
	for _, kv := range strings.Fields(props["Environment"]) {
		if v, found := strings.CutPrefix(kv, "REPOWIRE_STATE_DB="); found {
			env = v
		}
	}
	return state.PathFor(env), true
}

func choosesDB(args []string) bool {
	for _, a := range args {
		if a == "-db" || a == "--db" || strings.HasPrefix(a, "-db=") || strings.HasPrefix(a, "--db=") {
			return true
		}
	}
	return false
}

// sameDB tells whether a and b name one database file.
func sameDB(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ai, errA := os.Stat(a)
	bi, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ai, bi)
}
