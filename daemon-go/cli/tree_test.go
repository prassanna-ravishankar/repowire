package cli

import (
	"bytes"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
)

// The CLI has thirteen visible commands; everything else is hidden.
func TestTopLevelIsThirteenCommands(t *testing.T) {
	var names []string
	for _, cmd := range newRootCommand().Commands() {
		if cmd.IsAvailableCommand() {
			names = append(names, cmd.Name())
		}
	}
	want := []string{"advanced", "daemon", "inbox", "machines", "orchestrator", "peers", "reply", "send", "setup", "spawn", "status", "uninstall", "update"}
	if !slices.Equal(names, want) {
		t.Fatalf("visible commands = %v, want %v", names, want)
	}
}

func TestOldNamesMapToTheirReplacements(t *testing.T) {
	for old, want := range map[string]string{
		"peer send": "send", "peer list": "peers list", "peer new": "spawn", "peer forward": "send --forward",
		"peer ack": "reply", "peer messages": "inbox", "jobs list": "advanced jobs list", "config check": "status --check",
		"config path": "advanced config path", "service install": "daemon start", "hooks install": "setup claude",
		"codex uninstall": "uninstall codex", "telegram start": "daemon run telegram", "doctor": "status --check",
		"inbox show": "inbox read --peek", "link": "setup link", "route show": "advanced route show",
	} {
		if got := replacement(old); got != want {
			t.Errorf("replacement(%q) = %q, want %q", old, got, want)
		}
	}
}

// An old name is hidden, runs as before, and says on stderr what replaces it.
func TestAnOldNameRunsAndNamesItsReplacement(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG", "/tmp/repowire-alias-test/config.yaml")
	root := newRootCommand()
	if cmd, _, err := root.Find([]string{"config", "path"}); err != nil || !cmd.Parent().Hidden {
		t.Fatalf("config is not a hidden alias: %v", err)
	}
	stdout, stderr := captureOutput(t, func() {
		if code := executeRoot([]string{"config", "path"}); code != 0 {
			t.Fatalf("config path exited %d", code)
		}
	})
	if strings.TrimSpace(stdout) != "/tmp/repowire-alias-test/config.yaml" {
		t.Fatalf("stdout = %q", stdout)
	}
	if !strings.Contains(stderr, "`repowire config path` is now `repowire advanced config path`") {
		t.Fatalf("stderr = %q", stderr)
	}
	// The new name says nothing extra.
	_, stderr = captureOutput(t, func() { executeRoot([]string{"advanced", "config", "path"}) })
	if stderr != "" {
		t.Fatalf("advanced config path wrote to stderr: %q", stderr)
	}
}

func TestSendForwardBecomesTheForwardHandler(t *testing.T) {
	for _, tc := range []struct{ in, want []string }{
		{[]string{"bob", "hi", "--wait"}, []string{"send", "bob", "hi", "--wait"}},
		{[]string{"--forward", "msg-1", "bob", "--note", "yours"}, []string{"forward", "msg-1", "bob", "--note", "yours"}},
		{[]string{"bob", "--forward=msg-2"}, []string{"forward", "msg-2", "bob"}},
	} {
		if got := sendArgv(tc.in); !slices.Equal(got, tc.want) {
			t.Errorf("sendArgv(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// At a terminal no agent runs in, mail is the human's; --peer names an
// agent, and --human is dropped before the handler sees it.
func TestMailOwnerFollowsContext(t *testing.T) {
	t.Setenv("TMUX_PANE", "")
	owner, rest, err := mailOwner(nil, []string{"--unread"})
	if err != nil || owner != "" || !slices.Equal(rest, []string{"--unread"}) {
		t.Fatalf("plain terminal: %q %v %v", owner, rest, err)
	}
	owner, _, _ = mailOwner(nil, []string{"--peer", "worker"})
	if owner != "worker" {
		t.Fatalf("--peer: %q", owner)
	}
	t.Setenv("TMUX_PANE", "%1")
	owner, rest, _ = mailOwner(nil, []string{"--human", "--all"})
	if owner != "" || !slices.Equal(rest, []string{"--all"}) {
		t.Fatalf("--human: %q %v", owner, rest)
	}
}

func TestUninstallRefusesAnUnknownRuntime(t *testing.T) {
	_, stderr := captureOutput(t, func() {
		if code := executeRoot([]string{"uninstall", "zork"}); code == 0 {
			t.Fatal("uninstall zork succeeded")
		}
	})
	if !strings.Contains(stderr, "uninstall [claude|codex|opencode|pi]") {
		t.Fatalf("stderr = %q", stderr)
	}
}

func captureOutput(t *testing.T, run func()) (string, string) {
	t.Helper()
	read := func(target **os.File) (func() string, error) {
		r, w, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		old := *target
		*target = w
		var buf bytes.Buffer
		done := make(chan struct{})
		go func() { _, _ = io.Copy(&buf, r); close(done) }()
		return func() string { w.Close(); <-done; *target = old; return buf.String() }, nil
	}
	stopOut, err := read(&os.Stdout)
	if err != nil {
		t.Fatal(err)
	}
	stopErr, err := read(&os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	run()
	return stopOut(), stopErr()
}
