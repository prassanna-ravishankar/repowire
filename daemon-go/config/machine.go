package config

import (
	"fmt"
	"os"
	"regexp"
	"strings"
)

// machineNamePattern is a hostname-style name: it goes into addresses
// (peer_id@machine) and the relay's daemon id, so no separators or spaces.
var machineNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

// ResolveMachineName is this machine's name on the mesh: daemon.machine_name
// when set, else the hostname (#1403). A configured name that is not a valid
// machine name is an error, never a fallback to the hostname: the machine's
// identity must not change silently.
func ResolveMachineName(d DaemonConfig) (string, error) {
	if name := strings.TrimSpace(d.MachineName); name != "" {
		if !machineNamePattern.MatchString(name) {
			return "", fmt.Errorf("daemon.machine_name %q is not a valid machine name: use letters, digits, '.', '_' and '-' (at most 63, starting with a letter or digit)", name)
		}
		return name, nil
	}
	host, err := os.Hostname()
	if err != nil || host == "" {
		return "", fmt.Errorf("this machine has no hostname; set daemon.machine_name (%v)", err)
	}
	return host, nil
}
