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

// MachineIdentity is the name this start runs as, whether it may move the
// machine's records to that name (SettleMachineName), and a warning for
// /health and the startup log when the choice needs one.
type MachineIdentity struct {
	Name    string
	Settle  bool
	Warning string
}

// ResolveMachineName is this machine's name on the mesh (#1403):
// daemon.machine_name when set, else the hostname. When machine_name is set
// but could not be used (the load warned), the machine keeps recorded, the
// name it last ran as, so a mistake neither stops the daemon nor renames the
// machine; on a first start, with nothing recorded, that is the hostname.
// recordedKnown is false when the recorded name could not be read: with an
// unusable machine_name the start then runs as the hostname without moving
// any record, since it cannot tell a first start from a rename (#1409).
func ResolveMachineName(d DaemonConfig, recorded string, recordedKnown bool) MachineIdentity {
	configured := strings.TrimSpace(d.MachineName)
	switch {
	case d.MachineNameInvalid && !recordedKnown:
		return MachineIdentity{Name: hostnameOr(recorded), Warning: "machine name: daemon.machine_name could not be used and the recorded name could not be read, so this start renames nothing; the next start settles it"}
	case d.MachineNameInvalid && recorded != "":
		return MachineIdentity{Name: recorded, Settle: true}
	case configured != "" && !d.MachineNameInvalid:
		return MachineIdentity{Name: configured, Settle: true}
	}
	id := MachineIdentity{Name: hostnameOr(recorded), Settle: true}
	if id.Name == unknownMachine {
		id.Warning = "machine name: no hostname and no recorded name, so this machine runs as \"unknown\", a name other machines could share; set daemon.machine_name"
	}
	return id
}

const unknownMachine = "unknown"

// hostname is os.Hostname, replaceable in tests.
var hostname = os.Hostname

func hostnameOr(recorded string) string {
	if host, err := hostname(); err == nil && host != "" {
		return host
	}
	if recorded != "" {
		return recorded
	}
	return unknownMachine
}
