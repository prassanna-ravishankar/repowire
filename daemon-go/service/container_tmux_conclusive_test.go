package service

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/internal/tmuxtest"
	"github.com/repowire/repowire/daemon-go/proto"
)

// exitWith is the error a command that wrote stderr and exited 1 returns.
func exitWith(t *testing.T, stderr string) error {
	t.Helper()
	cmd := exec.Command("sh", "-c", `printf '%s\n' "$1" >&2; exit 1`, "sh", stderr)
	_, err := cmd.Output()
	if err == nil {
		t.Fatal("the command did not fail")
	}
	return err
}

// Only what tmux positively says is gone reads gone: no such pane, or no
// server at the pane's own recorded socket. No server at any other path, a
// socket never recorded, or any other failure is not evidence (#1496).
func TestTmuxSaysGoneOnlyForThePanesOwnSocket(t *testing.T) {
	const sock = "/tmp/rw-own/sock"
	cases := []struct {
		name, stderr, socket string
		want                 bool
	}{
		{"no such pane", "can't find pane: %9", sock, true},
		{"no such window", "can't find window: @3", sock, true},
		{"no such pane, socket unknown", "can't find pane: %9", "", true},
		{"no server at its socket (Linux)", "no server running on " + sock, sock, true},
		{"no server at its socket (macOS)", "error connecting to " + sock + " (No such file or directory)", sock, true},
		{"a dead server's socket", "error connecting to " + sock + " (Connection refused)", sock, true},
		{"no server at another path", "no server running on /tmp/tmux-501/default", sock, false},
		{"no server, socket never recorded", "error connecting to " + sock + " (No such file or directory)", "", false},
		{"not a socket", "error connecting to " + sock + " (Socket operation on non-socket)", sock, false},
		{"no permission", "error connecting to " + sock + " (Permission denied)", sock, false},
		{"anything else", "server exited unexpectedly", sock, false},
	}
	for _, c := range cases {
		if got := tmuxSaysGone(exitWith(t, c.stderr), c.socket); got != c.want {
			t.Errorf("%s: tmuxSaysGone = %v, want %v", c.name, got, c.want)
		}
	}
	if tmuxSaysGone(exec.ErrNotFound, sock) {
		t.Error("an exec error read as gone")
	}
}

// Against a real tmux server, reached only through the sandbox's -S socket:
// a live pane gives the evidence Probe gives; a pane the server lacks, and
// the server killed (that -S server only), read gone for the pane's own
// socket; the killed server is not evidence for a pane whose socket was
// never recorded, or was another one.
func TestTmuxProbeConclusiveOnASandboxServer(t *testing.T) {
	srv := tmuxtest.New(t)
	srv.Start("-s", "work", "sleep 60")
	pane, err := srv.Run("display-message", "-p", "-t", "work", "#{pane_id}")
	if err != nil {
		t.Fatal(err)
	}
	own := proto.PaneOf(srv.Socket, pane)
	c := tmuxContainer{}
	ev, err := c.ProbeConclusive(own)
	if err != nil || ev == nil || !reflect.DeepEqual(ev, realProbeTmuxPane(pane)) {
		t.Fatalf("live pane: %+v %v, want Probe's %+v", ev, err, realProbeTmuxPane(pane))
	}
	if ev, err := c.ProbeConclusive(proto.PaneOf(srv.Socket, "%999")); ev != nil || err != nil {
		t.Fatalf("missing pane: %+v %v, want gone", ev, err)
	}
	if _, err := srv.Run("kill-server"); err != nil && !strings.Contains(err.Error(), "server exited") {
		t.Fatal(err)
	}
	if ev, err := c.ProbeConclusive(own); ev != nil || err != nil {
		t.Fatalf("killed server, own socket: %+v %v, want gone", ev, err)
	}
	for name, socket := range map[string]string{"never recorded": "", "another socket": filepath.Join(srv.Dir, "other")} {
		if _, err := c.ProbeConclusive(proto.Pane{Socket: socket, ID: pane}); err == nil {
			t.Errorf("killed server, socket %s: read as gone", name)
		}
	}
}

// A tmux that answers but not conclusively is an error, never gone: a
// timeout, another failure, or a line Repowire cannot read. The fake tmux
// is on this test process's PATH only.
func TestTmuxProbeConclusiveRefusesAnUnclearAnswer(t *testing.T) {
	cases := map[string]string{
		"busy server":     "echo 'server busy' >&2; exit 1",
		"unreadable line": `printf '%s\t%s\n' "$4" "garbage"`, // tmuxcmd's -u, display-message, -t, the pane
		"not a socket":    "echo \"error connecting to /tmp/rw-own/sock (Socket operation on non-socket)\" >&2; exit 1",
	}
	if !testing.Short() {
		cases["timeout"] = "sleep 30"
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			ev, err := tmuxContainer{}.ProbeConclusive(proto.Pane{Socket: "/tmp/rw-own/sock", ID: "%7"})
			if err == nil {
				t.Fatalf("%s read as %+v, not an error", name, ev)
			}
		})
	}
}

// A destructive proof over a pane tmux did not answer for is a retryable
// tmux_unavailable refusal; the kill route, a session's release and restart
// all keep the peer on it.
func TestAPaneTmuxDidNotAnswerForIsARetryableRefusal(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\necho 'server busy' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	const sock = "/tmp/rw-own/sock"
	prev := LocalServerSocket
	LocalServerSocket = func() string { return sock }
	t.Cleanup(func() { LocalServerSocket = prev })
	svc := NewSpawnService(NewContainer("tmux"), NewFileOwnership("test-host", nil), nil, nil)
	pane, socket := "%7", sock
	proof := svc.DestructivePaneProof(NewProcessControl(), &proto.Peer{PeerID: "repow-1-a", PaneID: &pane, TmuxSocket: &socket})
	if proof.OK || !proof.Retryable || proof.ErrCode != "tmux_unavailable" || proof.PaneID != pane {
		t.Fatalf("proof = %+v, want a retryable tmux_unavailable refusal", proof)
	}
}
