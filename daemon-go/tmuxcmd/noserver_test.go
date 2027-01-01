package tmuxcmd

import (
	"os/exec"
	"testing"
)

func TestNoServerIsOnlyAnAbsentTmux(t *testing.T) {
	said := func(stderr string) error {
		_, err := exec.Command("sh", "-c", `echo "$1" >&2; exit 1`, "sh", stderr).Output()
		return err
	}
	for stderr, want := range map[string]bool{
		"no server running on /tmp/tmux-1/default":                            true,
		"error connecting to /tmp/tmux-1/default (No such file or directory)": true,
		"error connecting to /tmp/tmux-1/default (Permission denied)":         false,
		"server exited unexpectedly":                                          false,
	} {
		if got := NoServer(said(stderr)); got != want {
			t.Errorf("NoServer(%q) = %v", stderr, got)
		}
	}
	if !NoServer(exec.ErrNotFound) || NoServer(nil) {
		t.Error("a missing tmux has no server; a call that succeeded has one")
	}
}
