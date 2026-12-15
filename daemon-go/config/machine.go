package config

import (
	"os"
	"regexp"
	"strings"
)

// machineNamePattern is a hostname-style name: it goes into addresses
// (peer_id@machine) and the relay's daemon id, so no separators or spaces.
var machineNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

// machineNameProblem says what is wrong with a configured machine name, or
// "" for none (unset, or valid). It never quotes the value.
func machineNameProblem(name string) string {
	name = strings.TrimSpace(name)
	if name == "" || machineNamePattern.MatchString(name) {
		return ""
	}
	return "it is not a valid machine name (letters, digits, '.', '_' and '-', at most 63, starting with a letter or digit)"
}

// ResolveMachineName is this machine's name on the mesh (#1403):
// daemon.machine_name when set, else the hostname. When machine_name is set
// but could not be used (the load warned), the machine keeps recorded, the
// name it last ran as, so a mistake neither stops the daemon nor renames the
// machine; on a first start, with nothing recorded, that is the hostname.
func ResolveMachineName(d DaemonConfig, recorded string) string {
	if d.MachineNameInvalid && recorded != "" {
		return recorded
	}
	if name := strings.TrimSpace(d.MachineName); name != "" && !d.MachineNameInvalid {
		return name
	}
	if host, err := os.Hostname(); err == nil && host != "" {
		return host
	}
	if recorded != "" {
		return recorded
	}
	return "unknown"
}
