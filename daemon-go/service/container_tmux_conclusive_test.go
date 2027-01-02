package service

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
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

// A failure reads gone only when tmux names the pane's own recorded socket
// as having no server. No server at any other path, a socket never
// recorded, a failure that names no server, or any other failure is not
// evidence (#1496).
func TestTmuxSaysGoneOnlyForThePanesOwnSocket(t *testing.T) {
	const sock = "/tmp/rw-own/sock"
	cases := []struct {
		name, stderr, socket string
		want                 bool
	}{
		{"no such pane, server not named", "can't find pane: %9", sock, false},
		{"a socket path that reads like a diagnostic", "error connecting to /tmp/can't find pane/sock (Permission denied)", "/tmp/can't find pane/sock", false},
		{"no server at its socket (Linux)", "no server running on " + sock, sock, true},
		{"no server at its socket (macOS)", "error connecting to " + sock + " (No such file or directory)", sock, true},
		{"a dead server's socket", "error connecting to " + sock + " (Connection refused)", sock, true},
		{"no server at another path", "no server running on /tmp/tmux-501/default", sock, false},
		{"no server, socket never recorded", "error connecting to " + sock + " (No such file or directory)", "", false},
		{"not a socket", "error connecting to " + sock + " (Socket operation on non-socket)", sock, false},
		{"no permission", "error connecting to " + sock + " (Permission denied)", sock, false},
		{"anything else", "server exited unexpectedly", sock, false},
		// A no-server line names its socket on that line: a warning after
		// it does not hide it, and a socket path holding a newline reads
		// unknown, never gone, since the text cannot say where such a path
		// ends (#1513).
		{"a line after a warning", "warning: something\nno server running on " + sock, sock, true},
		{"a warning after the diagnostic (Linux)", "no server running on " + sock + "\nwarning: something", sock, true},
		{"a warning after the diagnostic (macOS)", "error connecting to " + sock + " (Connection refused)\nwarning: something", sock, true},
		{"a newline in its socket", "no server running on /tmp/rw\nown/sock", "/tmp/rw\nown/sock", false},
		{"a socket read through a warning", "no server running on /tmp/a\nwarning: retry", "/tmp/a\nwarning: retry", false},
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
	ev, err := c.Probe(own)
	if err != nil || ev == nil || ev.Kind != "tmux" || ev.PlaceID != pane || ev.SessionName != "work" || ev.RootPID <= 0 || ev.WindowID == "" {
		t.Fatalf("live pane: %+v %v", ev, err)
	}
	// A selector (as a spawn may name its target) is tmux's to resolve.
	if sel, err := c.Probe(proto.PaneOf(srv.Socket, "work:0.0")); err != nil || sel == nil || sel.WindowID != ev.WindowID {
		t.Fatalf("selector work:0.0: %+v %v", sel, err)
	}
	// A pane selector within a window id is a selector too.
	if sel, err := c.Probe(proto.PaneOf(srv.Socket, ev.WindowID+".0")); err != nil || sel == nil || sel.WindowID != ev.WindowID {
		t.Fatalf("selector %s.0: %+v %v", ev.WindowID, sel, err)
	}
	// A window is read by its own id.
	if win, err := c.Probe(proto.PaneOf(srv.Socket, ev.WindowID)); err != nil || win == nil || win.WindowID != ev.WindowID {
		t.Fatalf("live window %s: %+v %v", ev.WindowID, win, err)
	}
	// tmux 3.5a answers a missing pane with its socket and no pane id (gone);
	// older tmux (3.1c) fails "can't find pane", which names no server and so
	// is inconclusive. Either way, never evidence.
	if ev, err := c.Probe(proto.PaneOf(srv.Socket, "%999")); ev != nil || (err != nil && !strings.Contains(err.Error(), "can't find pane")) {
		t.Fatalf("missing pane: %+v %v, want gone, or inconclusive on an older tmux", ev, err)
	}
	// The pane's own recorded server is asked: one this sandbox may not
	// reach (the shim refuses it) is no answer, never gone.
	other := filepath.Join(srv.Dir, "other")
	if ev, err := c.Probe(proto.Pane{Socket: other, ID: pane}); ev != nil || err == nil {
		t.Fatalf("a pane recorded on a server that did not answer: %+v %v, want no answer", ev, err)
	}
	if _, err := c.Probe(proto.Pane{ID: pane}); err == nil || !strings.Contains(err.Error(), "not recorded") {
		t.Fatalf("a pane with no recorded server: %v, want inconclusive, naming why", err)
	}
	if _, err := srv.Run("kill-server"); err != nil && !strings.Contains(err.Error(), "server exited") {
		t.Fatal(err)
	}
	if ev, err := c.Probe(own); ev != nil || err != nil {
		t.Fatalf("killed server, own socket: %+v %v, want gone", ev, err)
	}
	for name, socket := range map[string]string{"never recorded": "", "another socket": filepath.Join(srv.Dir, "other")} {
		if _, err := c.Probe(proto.Pane{Socket: socket, ID: pane}); err == nil {
			t.Errorf("killed server, socket %s: read as gone", name)
		}
	}
}

// A tmux that answers but not conclusively is an error, never gone: a
// timeout, another failure, or a line Repowire cannot read. The fake tmux
// is on this test process's PATH only.
func TestTmuxProbeConclusiveRefusesAnUnclearAnswer(t *testing.T) {
	full := func(socket, id string) string { // a full-width answer, as tmux prints it
		return "printf '" + socket + "\\t" + strings.ReplaceAll(id, "%", "%%") + "\\tw\\t@1\\twin\\t/tmp\\t42\\t1\\t1797516164\\tw\\n'"
	}
	cases := map[string]string{
		"busy server":             "echo 'server busy' >&2; exit 1",
		"not a socket":            "echo \"error connecting to /tmp/rw-own/sock (Socket operation on non-socket)\" >&2; exit 1",
		"no pane, server unnamed": "case \"$*\" in *-t*) echo \"can't find pane: %7\" >&2; exit 1;; *) exit 1;; esac",
		"no pane, another server": "case \"$*\" in *-t*) echo \"can't find pane: %7\" >&2; exit 1;; *) echo /tmp/rw-other/sock;; esac",
		"no output":               "exit 0",
		"truncated, no pane id":   "printf '/tmp/rw-own/sock\\t\\t\\n'",
		"another pane's id":       full("/tmp/rw-own/sock", "%8"),
		"unreadable evidence":     "printf '/tmp/rw-own/sock\\t%%7\\tw\\t@1\\twin\\t/tmp\\tnotapid\\t1\\t1797516164\\tw\\n'",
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
			ev, err := tmuxContainer{}.Probe(proto.Pane{Socket: "/tmp/rw-own/sock", ID: "%7"})
			if err == nil {
				t.Fatalf("%s read as %+v, not an error", name, ev)
			}
		})
	}
}

// A destructive proof over a pane tmux did not answer for is a retryable
// tmux_unavailable refusal naming the way out; so is a live pane while the
// daemon's own server is not identified yet (its kill could not be pinned
// to the pane). A server that answers as another socket leaves the pane on
// another server, refused as before (#1496).
func TestTmuxProofReadsOnlyThePanesOwnServer(t *testing.T) {
	const sock = "/tmp/rw-own/sock"
	answer := func(socket string) string {
		return "printf '" + socket + "\\t%%7\\tw\\t@1\\twin\\t/tmp\\t42\\t1\\t1797516164\\tw\\n'"
	}
	cases := []struct {
		name, tmux, local, code string
		retryable               bool
	}{
		{"no answer", "echo 'server busy' >&2; exit 1", sock, "tmux_unavailable", true},
		{"own server unknown, pane live", answer(sock), "", "tmux_unavailable", true},
		{"another server answered", answer("/tmp/rw-other/sock"), "", "foreign_tmux_server", false},
		{"another server answered, own cached and spawned", answer("/tmp/rw-other/sock"), sock, "foreign_tmux_server", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\n"+c.tmux+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
			prev := LocalServerSocket
			LocalServerSocket = func() string { return c.local }
			t.Cleanup(func() { LocalServerSocket = prev })
			own := NewFileOwnership("test-host", nil)
			own.MarkSpawned(proto.PaneOf(sock, "%7"), 0) // a record the wrong server must not act on
			svc := NewSpawnService(NewContainer("tmux"), own, nil, nil)
			pane, socket := "%7", sock
			proof := svc.DestructivePaneProof(NewProcessControl(), &proto.Peer{PeerID: "repow-1-a", DisplayName: "alpha", PaneID: &pane, TmuxSocket: &socket})
			if proof.OK || proof.Retryable != c.retryable || proof.ErrCode != c.code {
				t.Fatalf("proof = %+v, want %s retryable=%v", proof, c.code, c.retryable)
			}
			if c.retryable && !strings.Contains(proof.Hint, "repowire peers unregister repow-1-a") {
				t.Fatalf("the refusal names no way out: %q", proof.Hint)
			}
		})
	}
}

// A newline in a field (a pane's path may hold one) is field data: the
// answer is read, not refused (Codex review of #1503).
func TestTmuxProbeConclusiveReadsANewlineInAPath(t *testing.T) {
	dir := t.TempDir()
	body := "printf '/tmp/rw-own/sock\\t%%7\\tw\\t@1\\twin\\t/tmp/a\\nb\\t42\\t1\\t1797516164\\tw\\n'"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	ev, err := tmuxContainer{}.Probe(proto.Pane{Socket: "/tmp/rw-own/sock", ID: "%7"})
	if err != nil || ev == nil || ev.CurrentPath != "/tmp/a\nb" || ev.RootPID != 42 {
		t.Fatalf("ProbeConclusive = %+v %v, want the pane with its two-line path", ev, err)
	}
}

// An older tmux (3.1c) answers a missing pane "can't find pane", naming no
// server: the server is then asked which socket it is, and the pane reads
// gone only when it names the pane's own (Codex review of #1503).
func TestTmuxProbeConclusiveAsksAnOlderTmuxWhichServerItIs(t *testing.T) {
	dir := t.TempDir()
	body := "case \"$*\" in *-t*) echo \"can't find pane: %7\" >&2; exit 1;; *) echo /tmp/rw-own/sock;; esac"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if ev, err := (tmuxContainer{}).Probe(proto.Pane{Socket: "/tmp/rw-own/sock", ID: "%7"}); ev != nil || err != nil {
		t.Fatalf("ProbeConclusive = %+v %v, want gone", ev, err)
	}
	if _, err := (tmuxContainer{}).Probe(proto.Pane{Socket: "/tmp/rw-else/sock", ID: "%7"}); !errors.Is(err, ErrOtherTmuxServer) {
		t.Fatalf("another server's can't-find: %v, want ErrOtherTmuxServer", err)
	}
}

// A tab in a field (a socket path or a window name may hold one) cannot be
// framed: tmux's own length modifier counts display width, not bytes. The
// answer then reads unclear, a retryable refusal, and never gone or another
// server (Codex review of #1503).
func TestATabInAFieldReadsUnclearNeverGoneOrForeign(t *testing.T) {
	cases := map[string]struct{ socket, body string }{
		"a tab in the socket":      {"/tmp/rw\town/sock", "printf '/tmp/rw\\town/sock\\t%%7\\tw\\t@1\\twin\\t/tmp\\t42\\t1\\t1797516164\\tw\\n'"},
		"a tab in the window name": {"/tmp/rw-own/sock", "printf '/tmp/rw-own/sock\\t%%7\\tw\\t@1\\twi\\tn\\t/tmp\\t42\\t1\\t1797516164\\tw\\n'"},
		"a tab, pane gone":         {"/tmp/rw\town/sock", "printf '/tmp/rw\\town/sock\\t\\t\\t\\t\\t\\t\\t\\t1797516164\\t\\n'"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\n"+c.body+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			ev, err := tmuxContainer{}.Probe(proto.Pane{Socket: c.socket, ID: "%7"})
			if err == nil || errors.Is(err, ErrOtherTmuxServer) {
				t.Fatalf("read as %+v, %v: want an unclear answer", ev, err)
			}
		})
	}
}
