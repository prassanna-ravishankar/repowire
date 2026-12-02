package proto

import "strings"

// Cross-machine identity (rfcs/cross-machine-circles.md).

// SharedCircle reports whether a circle spans the owner's machines. Circles a
// machine generates for itself stay local: empty, "*", "default", an all-digit
// name (an unnamed tmux session) and window-<digits>. The rule is lexical, so
// a circle deliberately named "7" is local too.
func SharedCircle(circle string) bool {
	switch {
	case circle == "", circle == "*", circle == "default", allDigits(circle):
		return false
	case strings.HasPrefix(circle, "window-") && allDigits(strings.TrimPrefix(circle, "window-")):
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
