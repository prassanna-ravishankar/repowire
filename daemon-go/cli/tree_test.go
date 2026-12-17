package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/hooks"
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
		"peer ack": "reply ID MESSAGE", "peer decline": "reply ID REASON", "peer messages": "inbox", "jobs list": "advanced jobs list", "config check": "status --check",
		"config path": "advanced config path", "service install": "daemon start", "hooks install": "setup claude",
		"codex uninstall": "uninstall codex", "telegram start": "daemon run telegram", "doctor": "status --check",
		"inbox show": "inbox read --human --peek", "inbox list": "inbox --human", "link": "setup link", "route show": "advanced route show",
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
// asPerson clears the agent-runtime markers and identity this test process
// may inherit from the session running it.
func asPerson(t *testing.T) {
	t.Helper()
	for _, name := range append([]string{"REPOWIRE_PEER_ID"}, agentMarkers...) {
		t.Setenv(name, "")
	}
}

func TestMailOwnerFollowsContext(t *testing.T) {
	asPerson(t)
	t.Setenv("TMUX_PANE", "")
	owner, rest, err := mailOwner(nil, []string{"--unread"})
	if err != nil || !owner.human() || !slices.Equal(rest, []string{"--unread"}) {
		t.Fatalf("plain terminal: %+v %v %v", owner, rest, err)
	}
	owner, _, _ = mailOwner(nil, []string{"--peer", "worker"})
	if owner.id != "worker" {
		t.Fatalf("--peer: %+v", owner)
	}
	t.Setenv("TMUX_PANE", "%1")
	owner, rest, _ = mailOwner(nil, []string{"--human", "--all"})
	if !owner.human() || !slices.Equal(rest, []string{"--all"}) {
		t.Fatalf("--human: %+v %v", owner, rest)
	}
}

// In a rex block the mailbox is the block's agent, looked up on its rex
// server (#1491).
func TestMailOwnerInARexBlockIsItsAgent(t *testing.T) {
	asPerson(t)
	block, _ := inRexBlock(t)
	c, _ := fakeDaemon(t, http.StatusOK)
	owner, _, err := mailOwner(c, nil)
	if err != nil || owner.id != "repow-1-worker" {
		t.Fatalf("mailOwner in %s = %+v, %v", block, owner, err)
	}
}

// A Codex thread in a rex block reads its own mail, not the block's agent's:
// the block may be another agent's that the thread inherited (#1491 review).
func TestMailOwnerIsTheCodexThreadBeforeTheRexBlock(t *testing.T) {
	asPerson(t)
	inRexBlock(t)
	t.Setenv("HOME", t.TempDir())
	if err := hooks.WriteRuntimeIdentity("codex", "thread-a", map[string]any{"birth_certificate": map[string]any{"peer_id": "repow-1-thread", "nonce": "n"}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_THREAD_ID", "thread-a")
	c, _ := fakeDaemon(t, http.StatusOK)
	owner, _, err := mailOwner(c, nil)
	if err != nil || owner.id != "repow-1-thread" {
		t.Fatalf("mailOwner = %+v, %v; want the thread's peer", owner, err)
	}
}

// A failed lookup of the thread's known peer stops the command: falling back
// to the inherited block would act as another agent (#1491 review).
func TestMailOwnerStopsWhenTheCodexThreadLookupFails(t *testing.T) {
	asPerson(t)
	inRexBlock(t)
	t.Setenv("HOME", t.TempDir())
	if err := hooks.WriteRuntimeIdentity("codex", "thread-a", map[string]any{"birth_certificate": map[string]any{"peer_id": "repow-1-thread", "nonce": "n"}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_THREAD_ID", "thread-a")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/peers/repow-1-thread" {
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]any{"detail": "boom"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-1-block"})
	}))
	defer server.Close()
	owner, _, err := mailOwner(&client{base: server.URL, http: server.Client()}, nil)
	if err == nil {
		t.Fatalf("mailOwner = %+v, want an error, not the block's agent", owner)
	}
}

// A Codex thread with no registered peer of its own is the agent of the place
// it inherited only when that agent is this thread: a Codex peer whose
// runtime session is the thread (#1491 review). Mail stays with its owner.
func TestMailOwnerRefusesAnUnresolvedCodexThreadAnotherAgentsPlace(t *testing.T) {
	asPerson(t)
	inRexBlock(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_THREAD_ID", "thread-unregistered")
	for _, tc := range []struct {
		backend, session string
		wantErr          bool
	}{
		{"claude-code", "thread-unregistered", true},
		{"codex", "another-thread", true},
		{"codex", "", true},
		{"codex", "thread-unregistered", false},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-1-block", "backend": tc.backend, "metadata": map[string]any{"runtime_session_id": tc.session}})
		}))
		owner, _, err := mailOwner(&client{base: server.URL, http: server.Client()}, nil)
		server.Close()
		if (err != nil) != tc.wantErr || (!tc.wantErr && owner.id != "repow-1-block") {
			t.Errorf("%s block (session %q): mailOwner = %+v, %v", tc.backend, tc.session, owner, err)
		}
	}
}

// fakeDaemon answers the pane lookup with paneStatus (200 names an agent)
// and records every other request with its body.
func fakeDaemon(t *testing.T, paneStatus int) (*client, *[]string) {
	t.Helper()
	var got []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/peers/by-pane/") {
			if paneStatus != http.StatusOK {
				w.WriteHeader(paneStatus)
				_ = json.NewEncoder(w).Encode(map[string]any{"detail": "pane lookup failed"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-1-worker", "display_name": "app-claude-code"})
			return
		}
		raw, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.RequestURI()+" "+string(raw))
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "items": []any{}, "messages": []any{}, "id": "inb-1"})
	}))
	t.Cleanup(server.Close)
	return &client{base: server.URL, http: server.Client()}, &got
}

// Only a 404 for the pane means a person's terminal, said on stderr; any
// other failure stops the command before it reads or answers anything.
func TestMailOwnerFallsBackToTheHumanOnlyOnA404(t *testing.T) {
	asPerson(t)
	t.Setenv("TMUX_PANE", "%9")
	c, got := fakeDaemon(t, http.StatusInternalServerError)
	_, stderr := captureOutput(t, func() {
		if code := replyAs(c, []string{"inb-1", "yes"}); code == 0 {
			t.Fatal("reply after a failed pane lookup succeeded")
		}
	})
	if len(*got) != 0 || !strings.Contains(stderr, "--peer NAME or --human") {
		t.Fatalf("500: requests %v, stderr %q", *got, stderr)
	}

	c, got = fakeDaemon(t, http.StatusNotFound)
	_, stderr = captureOutput(t, func() {
		if code := replyAs(c, []string{"inb-1", "yes"}); code != 0 {
			t.Fatal("reply as the human failed")
		}
	})
	if !strings.Contains(stderr, "acting as you (human)") || len(*got) != 1 || !strings.HasPrefix((*got)[0], "POST /inbox/inb-1/reply ") {
		t.Fatalf("404: requests %v, stderr %q", *got, stderr)
	}
}

// A registered pane acts as its agent, addressed by peer_id; the header
// names it by display name.
func TestAnAgentPaneUsesThePeerID(t *testing.T) {
	asPerson(t)
	t.Setenv("TMUX_PANE", "%3")
	c, got := fakeDaemon(t, http.StatusOK)
	stdout, _ := captureOutput(t, func() {
		if code := inboxAs(c, nil); code != 0 {
			t.Fatal("inbox failed")
		}
		if code := replyAs(c, []string{"msg-1", "done"}); code != 0 {
			t.Fatal("reply failed")
		}
	})
	if !strings.HasPrefix(stdout, "Inbox: app-claude-code\n") {
		t.Fatalf("stdout = %q", stdout)
	}
	if len(*got) != 2 || !strings.Contains((*got)[0], "peer=repow-1-worker") || !strings.Contains((*got)[1], `"from_peer":"repow-1-worker"`) {
		t.Fatalf("requests = %v", *got)
	}
}

// At a plain terminal, read --peek ID shows the item and leaves it unread,
// and reply --option answers a choice.
func TestHumanReadPeekAndReplyOption(t *testing.T) {
	asPerson(t)
	t.Setenv("TMUX_PANE", "")
	c, got := fakeDaemon(t, http.StatusOK)
	captureOutput(t, func() {
		if code := inboxAs(c, []string{"read", "--peek", "inb-1"}); code != 0 {
			t.Fatal("read --peek failed")
		}
		if code := inboxAs(c, []string{"read", "inb-1", "--peek"}); code != 0 {
			t.Fatal("read ID --peek failed")
		}
		if code := replyAs(c, []string{"inb-1", "--option", "b"}); code != 0 {
			t.Fatal("reply --option failed")
		}
	})
	if len(*got) != 3 || !strings.HasPrefix((*got)[0], "GET /inbox/inb-1 ") || !strings.HasPrefix((*got)[1], "GET /inbox/inb-1 ") ||
		!strings.Contains((*got)[2], `"option_id":"b"`) {
		t.Fatalf("requests = %v", *got)
	}
}

// An agent runtime with no pane (a Codex App Server thread, a container)
// uses REPOWIRE_PEER_ID, or refuses: it never falls back to the human. A
// person at a plain terminal still is the human.
func TestAnAgentWithoutAPaneNeverActsAsTheHuman(t *testing.T) {
	asPerson(t)
	t.Setenv("TMUX_PANE", "")
	c, got := fakeDaemon(t, http.StatusNotFound)
	// Named here, not read from agentMarkers, so dropping one fails: Claude
	// Code, Codex, OpenCode, Pi, and the cross-runtime AI_AGENT (#1035).
	for _, marker := range []string{"CLAUDECODE", "CODEX_CI", "CODEX_THREAD_ID", "CODEX_SESSION_ID", "OPENCODE", "PI_CODING_AGENT", "AI_AGENT"} {
		t.Setenv(marker, "1")
		_, stderr := captureOutput(t, func() {
			if code := replyAs(c, []string{"inb-1", "yes"}); code == 0 {
				t.Fatalf("%s: reply with no identity succeeded", marker)
			}
		})
		if !strings.Contains(stderr, marker) || !strings.Contains(stderr, "--human") {
			t.Fatalf("%s: stderr = %q", marker, stderr)
		}
		t.Setenv(marker, "")
	}
	if len(*got) != 0 {
		t.Fatalf("refused commands still sent %v", *got)
	}

	// The same agent in a pane the daemon does not know refuses too.
	t.Setenv("CODEX_CI", "1")
	t.Setenv("TMUX_PANE", "%4")
	captureOutput(t, func() {
		if code := replyAs(c, []string{"inb-1", "yes"}); code == 0 {
			t.Fatal("agent in an unregistered pane replied as the human")
		}
	})

	// REPOWIRE_PEER_ID names it; --human is an explicit choice.
	t.Setenv("TMUX_PANE", "")
	t.Setenv("REPOWIRE_PEER_ID", "repow-9-thread")
	captureOutput(t, func() {
		if code := replyAs(c, []string{"msg-1", "done"}); code != 0 {
			t.Fatal("reply as REPOWIRE_PEER_ID failed")
		}
		if code := replyAs(c, []string{"--human", "inb-1", "ok"}); code != 0 {
			t.Fatal("--human failed")
		}
	})
	if len(*got) != 2 || !strings.Contains((*got)[0], `"from_peer":"repow-9-thread"`) || !strings.HasPrefix((*got)[1], "POST /inbox/inb-1/reply ") {
		t.Fatalf("requests = %v", *got)
	}
}

// peers alone lists; peers with a word it does not know fails, rather than
// listing as if the word were not there.
func TestPeersRejectsAnUnknownSubcommand(t *testing.T) {
	_, stderr := captureOutput(t, func() {
		if code := executeRoot([]string{"peers", "send", "bob", "hi"}); code == 0 {
			t.Fatal("peers send bob hi succeeded")
		}
	})
	if !strings.Contains(stderr, `unknown peers command "send"`) {
		t.Fatalf("stderr = %q", stderr)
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

// --withdraw asks the daemon to withdraw what the agent sent, the rest of the
// line as the reason; without it a reply never carries withdraw.
func TestReplyWithdrawIsExplicit(t *testing.T) {
	asPerson(t)
	t.Setenv("TMUX_PANE", "%3")
	c, got := fakeDaemon(t, http.StatusOK)
	captureOutput(t, func() {
		if code := replyAs(c, []string{"ask-1", "found", "it", "--withdraw"}); code != 0 {
			t.Fatal("reply --withdraw failed")
		}
		if code := replyAs(c, []string{"ask-1", "--withdraw"}); code != 0 {
			t.Fatal("reply --withdraw without a reason failed")
		}
		if code := replyAs(c, []string{"ask-1", "also", "this"}); code != 0 {
			t.Fatal("plain reply failed")
		}
	})
	if len(*got) != 3 || !strings.Contains((*got)[0], `"message":"found it"`) || !strings.Contains((*got)[0], `"withdraw":true`) ||
		!strings.Contains((*got)[1], `"withdraw":true`) || strings.Contains((*got)[2], "withdraw") {
		t.Fatalf("requests = %v", *got)
	}
}
