// Package tmuxcmd is how Repowire's own code calls tmux.
//
// Every call passes -u. Without it a tmux client decides from LC_ALL,
// LC_CTYPE or LANG whether its output may hold UTF-8, and under an unset,
// C or POSIX locale it prints each tab and each non-ASCII byte as "_" (#1402).
// The daemon's probes ask for tab-separated fields, and a systemd user unit
// often runs with no locale, so every probe would parse as nothing and every
// pane-backed agent read as not live. -u keeps tabs and UTF-8 paths as they
// are, whatever the caller's locale, and changes nothing else: it is a client
// flag, so the server, its sessions and their environments are untouched.
package tmuxcmd

import (
	"errors"
	"os/exec"
	"strings"
)

// Args is a tmux command's arguments with -u first.
func Args(args ...string) []string {
	return append([]string{"-u"}, args...)
}

// Command is tmux run with Args.
func Command(args ...string) *exec.Cmd {
	return exec.Command("tmux", Args(args...)...)
}

// NoServer reports that err, a tmux call's, says there is no tmux to ask: no
// tmux installed, or no server running. Then no pane exists either; any other
// failure says nothing about that.
func NoServer(err error) bool {
	if errors.Is(err, exec.ErrNotFound) {
		return true
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return false
	}
	_, none := NoServerAt(strings.TrimSpace(string(exit.Stderr)))
	return none
}

// NoServerAt is the socket path tmux found no server at, from its
// diagnostic: "no server running on <path>" (Linux), or "error connecting
// to <path> (No such file or directory)" or "(Connection refused)" (a socket
// with no server). Any other connect error (a path that is not a socket, no
// permission) is not one.
func NoServerAt(stderr string) (string, bool) {
	for _, line := range strings.Split(stderr, "\n") {
		if path, ok := strings.CutPrefix(line, "no server running on "); ok {
			return strings.TrimSpace(path), true
		}
		rest, ok := strings.CutPrefix(line, "error connecting to ")
		if !ok {
			continue
		}
		for _, why := range []string{" (No such file or directory)", " (Connection refused)"} {
			if path, ok := strings.CutSuffix(strings.TrimSpace(rest), why); ok {
				return path, true
			}
		}
	}
	return "", false
}
