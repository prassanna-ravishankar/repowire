package proto

import (
	"slices"
	"strings"
)

// Cross-machine identity (rfcs/cross-machine-circles.md).

// SharedCircle reports whether a circle spans the owner's machines. Circles a
// machine generates for itself stay local: empty, "*", "default", an all-digit
// name (an unnamed tmux session), window-<digits> and a rex window's
// window-<uuid>. The rule is lexical, so
// a circle deliberately named "7" is local too.
func SharedCircle(circle string) bool {
	switch {
	case circle == "", circle == "*", circle == "default", allDigits(circle):
		return false
	case strings.HasPrefix(circle, "window-") && allDigits(strings.TrimPrefix(circle, "window-")):
		return false
	case RexWindowOfCircle(circle) != "": // a rex window's circle (window-<uuid>)
		return false
	}
	return true
}

func allDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

const remotePrefix = "remote:"

// RemotePeerID is how a peer on another machine appears in this machine's
// ask records. No local peer may claim a remote: id.
func RemotePeerID(machine, peerID string) PeerID {
	return PeerID(remotePrefix + machine + ":" + peerID)
}

// ParseRemotePeerID splits a remote: id into its machine and peer id.
func ParseRemotePeerID(id PeerID) (machine, peerID string, ok bool) {
	rest, ok := strings.CutPrefix(string(id), remotePrefix)
	if !ok {
		return "", "", false
	}
	machine, peerID, ok = strings.Cut(rest, ":")
	return machine, peerID, ok && machine != "" && peerID != ""
}

// RemoteRef names a peer on another machine in its parts, as every item that
// carries a remote: id also says it (`remote`), so clients never parse ids.
type RemoteRef struct {
	Machine string `json:"machine"`
	PeerID  string `json:"peer_id"`
	// Address is how to send to it: peer_id@machine, which every "to"
	// takes, so clients never build an address either.
	Address string `json:"address"`
}

// Address is how any machine's daemon addresses a peer on machine:
// peer_id@machine. The daemon gives it to clients (a remote ref's address,
// a /peers row's address) so they never build one.
func Address(peerID, machine string) string { return peerID + "@" + machine }

// Remote is id's RemoteRef, nil when id is not a remote: id.
func Remote(id string) *RemoteRef {
	machine, peerID, ok := ParseRemotePeerID(PeerID(id))
	if !ok {
		return nil
	}
	return &RemoteRef{Machine: machine, PeerID: peerID, Address: Address(peerID, machine)}
}

// remoteKeys pairs each wire key that can hold a peer id with the key that
// says it in its parts: peer and peer_id → remote, from_peer_id →
// from_remote, to_peer_id → to_remote.
var remoteKeys = [][2]string{{"peer", "remote"}, {"peer_id", "remote"}, {"from_peer_id", "from_remote"}, {"to_peer_id", "to_remote"}}

// AddRemoteRefs adds, beside every peer id in m that is a remote: id, its
// RemoteRef under the paired key (remoteKeys). Other keys are untouched.
func AddRemoteRefs(m map[string]any) {
	for _, pair := range remoteKeys {
		id, _ := m[pair[0]].(string)
		if ref := Remote(id); ref != nil {
			m[pair[1]] = ref
		}
	}
}

// IsRemotePeerID reports whether id names a peer on another machine.
func IsRemotePeerID(id PeerID) bool { return strings.HasPrefix(string(id), remotePrefix) }

// HomeOfflineHuman is the one sentence every human surface (web, app, CLI)
// shows when the owner's home machine is offline; relative is how long ago
// it was last seen ("5 min ago"), empty when unknown.
func HomeOfflineHuman(home, relative string) string {
	seen := ""
	if relative != "" {
		seen = " (last seen " + relative + ")"
	}
	return "Your home machine, " + home + ", is offline" + seen + ". Your inbox and messages wait there until it is back."
}

// HomeOfflineDetail is the one sentence the relay and every daemon use when
// the owner's home machine is offline (rfcs/machines.md).
func HomeOfflineDetail(home, seenAt string) string {
	if seenAt == "" {
		return "Home machine " + home + " is offline."
	}
	return "Home machine " + home + " is offline (last seen " + seenAt + ")."
}

// machineToolKeys are a machine row's keys, the same in the daemon's MCP
// list_machines and the relay's MCP machines (rfcs/machines.md).
var machineToolKeys = []string{"id", "kind", "backends", "capabilities", "version", "schema", "home", "connected_at"}

// MachineToolKeys is a copy of machineToolKeys, for relay-native's pinned
// copy (relayserver TestRelayMCPGolden).
func MachineToolKeys() []string { return slices.Clone(machineToolKeys) }

// MachineToolRow is a machine descriptor as the daemon's list_machines and
// the relay's machines show it. The daemon's tool adds self on its own row, and nothing else.
func MachineToolRow(desc map[string]any) map[string]any {
	row := map[string]any{}
	for _, key := range machineToolKeys {
		if value, ok := desc[key]; ok {
			row[key] = value
		}
	}
	return row
}
