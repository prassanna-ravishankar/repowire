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

import "os/exec"

// Args is a tmux command's arguments with -u first.
func Args(args ...string) []string {
	return append([]string{"-u"}, args...)
}

// Command is tmux run with Args.
func Command(args ...string) *exec.Cmd {
	return exec.Command("tmux", Args(args...)...)
}
