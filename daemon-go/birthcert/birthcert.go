// Package birthcert is where a runtime's birth certificate is kept on disk
// for the processes that prove identity with it. A certificate is bound to
// one agent process: whoever registered that process (its hook, or the daemon
// for a runtime it started itself) writes the certificate here under the
// agent's pid, and the MCP shim the agent starts finds it by its parent pid.
// The file only locates the certificate; the daemon still checks its nonce,
// backend, path and pid before it proves anything.
package birthcert

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Dir is the runtime cache directory the certificates share with the hooks'
// pane files.
func Dir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	dir := filepath.Join(home, ".cache", "repowire", "logs")
	_ = os.MkdirAll(dir, 0o755)
	return dir
}

// Write keeps cert for the agent process agentPID of backend. slot tells
// apart certificates for the same process (a hook names its pane).
func Write(backend string, agentPID int, slot string, cert map[string]any) error {
	if agentPID <= 0 || cert == nil {
		return fmt.Errorf("birthcert: an agent pid and a certificate are required")
	}
	raw, err := json.Marshal(cert)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(Dir(), fmt.Sprintf("birth-%s-%d-%s.json", safe(backend), agentPID, slot)), raw, 0o600)
}

// ForPID returns every certificate kept for the agent process agentPID of
// backend; the caller asks the daemon which, if any, proves it.
func ForPID(backend string, agentPID int) []map[string]any {
	paths, _ := filepath.Glob(filepath.Join(Dir(), "birth-"+safe(backend)+"-"+strconv.Itoa(agentPID)+"-*.json"))
	var out []map[string]any
	for _, path := range paths {
		var cert map[string]any
		if raw, err := os.ReadFile(path); err == nil && json.Unmarshal(raw, &cert) == nil {
			out = append(out, cert)
		}
	}
	return out
}

func safe(backend string) string { return strings.NewReplacer("/", "-", "\\", "-").Replace(backend) }
