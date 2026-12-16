package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/internal/acptest"
)

func ctxFor(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestATurnStreamsItsUpdatesBeforeItEnds(t *testing.T) {
	var tr transcript
	c := pipedClient(t, Handler{Update: tr.add})
	init, err := c.Initialize(ctxFor(t))
	if err != nil || init.ProtocolVersion != 1 || !init.AgentCapabilities.LoadSession || len(init.AuthMethods) != 1 {
		t.Fatalf("initialize %+v %v", init, err)
	}
	session, err := c.NewSession(ctxFor(t), "/work", []MCPServer{{Name: "repowire", Command: "repowire"}})
	// The fake names the session after the servers it was sent: args and env
	// go as empty lists, never null.
	if err != nil || !strings.HasSuffix(session, `-[{"args":[],"command":"repowire","env":[],"name":"repowire"}]`) {
		t.Fatalf("session %q %v", session, err)
	}
	stop, err := c.Prompt(ctxFor(t), session, "pong")
	if err != nil || stop != "end_turn" {
		t.Fatalf("prompt %q %v", stop, err)
	}
	if want := session + ":agent_message_chunk:po|" + session + ":agent_message_chunk:ng"; tr.String() != want {
		t.Fatalf("updates %q, want %q", tr.String(), want)
	}
}

func TestLoadingASessionReplaysItsHistory(t *testing.T) {
	var tr transcript
	c := pipedClient(t, Handler{Update: tr.add})
	if err := c.LoadSession(ctxFor(t), "s-old", "/work", nil); err != nil {
		t.Fatal(err)
	}
	if tr.String() != "s-old:agent_message_chunk:history" {
		t.Fatalf("updates %q", tr.String())
	}
	if err := c.CloseSession(ctxFor(t), "s-old"); err != nil {
		t.Fatal(err)
	}
}

// FindSession reads every page of the agent's list: a session on a later page
// is found with its cwd, and an id the agent does not know is not.
func TestFindSessionReadsEveryPage(t *testing.T) {
	t.Setenv(acptest.SessionsEnv, "s-a=/work/a;s-b=/work/b;s-c=/work/c")
	c := pipedClient(t, Handler{})
	info, ok, err := c.FindSession(ctxFor(t), "s-c")
	if err != nil || !ok || info.CWD != "/work/c" || info.Title != "outside s-c" {
		t.Fatalf("s-c on the last page: %+v %v %v", info, ok, err)
	}
	if _, ok, err := c.FindSession(ctxFor(t), "s-nope"); err != nil || ok {
		t.Fatalf("an unknown id was found: %v %v", ok, err)
	}
}

// A list FindSession cannot read to its end is not a miss: the id's
// absence is not established, so the caller must not report it not found.
func TestAFindSessionThatCannotFinishIsAnError(t *testing.T) {
	t.Setenv(acptest.SessionsEnv, "s-a=/work/a;s-b=/work/b")
	t.Setenv(acptest.ListStuckEnv, "1")
	c := pipedClient(t, Handler{})
	if _, ok, err := c.FindSession(ctxFor(t), "s-nope"); ok || !errors.Is(err, ErrSessionListIncomplete) {
		t.Fatalf("a list stuck on its cursor: %v %v", ok, err)
	}
}

func TestAnAgentThatNeedsASignInSaysSo(t *testing.T) {
	c := pipedClient(t, Handler{})
	_, err := c.NewSession(ctxFor(t), "/needs-auth", nil)
	if !IsAuthRequired(err) {
		t.Fatalf("err %v, want auth_required", err)
	}
	if IsAuthRequired(context.Canceled) || IsAuthRequired(&Error{Code: CodeMethodNotFound}) {
		t.Fatal("any error is not auth_required")
	}
}

func TestAPermissionIsAnsweredWithTheChosenOption(t *testing.T) {
	var tr transcript
	var asked PermissionRequest
	c := pipedClient(t, Handler{Update: tr.add, Permission: func(_ context.Context, req PermissionRequest) PermissionOutcome {
		asked = req
		return PermissionOutcome{OptionID: "yes"}
	}})
	if _, err := c.Prompt(ctxFor(t), "s1", "permission"); err != nil {
		t.Fatal(err)
	}
	if asked.SessionID != "s1" || asked.ToolCall.Title != "go test ./..." || asked.ToolCall.Name != "run_command" || !strings.Contains(string(asked.ToolCall.RawInput), "CommandLine") || len(asked.Options) != 2 || asked.Options[1].Kind != "reject_once" {
		t.Fatalf("asked %+v", asked)
	}
	if !strings.Contains(tr.String(), `{"outcome":{"optionId":"yes","outcome":"selected"}}`) {
		t.Fatalf("agent got %q", tr.String())
	}
}

func TestWithNoPermissionHandlerEveryRequestIsCancelled(t *testing.T) {
	var tr transcript
	c := pipedClient(t, Handler{Update: tr.add})
	if _, err := c.Prompt(ctxFor(t), "s1", "permission"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tr.String(), `{"outcome":{"outcome":"cancelled"}}`) {
		t.Fatalf("agent got %q", tr.String())
	}
}

// A slow permission answer runs off the reader: other traffic flows, and a
// cancel answers it cancelled at once, once.
func TestCancellingATurnAnswersItsOpenPermissionCancelled(t *testing.T) {
	var tr transcript
	asked := make(chan struct{})
	released := make(chan struct{})
	c := pipedClient(t, Handler{Update: tr.add, Permission: func(ctx context.Context, _ PermissionRequest) PermissionOutcome {
		close(asked)
		<-ctx.Done() // the human never answers; the cancel ends the wait
		close(released)
		return PermissionOutcome{OptionID: "yes"} // too late: dropped
	}})
	done := make(chan string, 1)
	go func() {
		stop, _ := c.Prompt(ctxFor(t), "s1", "permission")
		done <- stop
	}()
	<-asked
	// The reader is free while the permission waits.
	if stop, err := c.Prompt(ctxFor(t), "s2", "ok"); err != nil || stop != "end_turn" {
		t.Fatalf("second session %q %v", stop, err)
	}
	if err := c.Cancel("s1"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-released:
	case <-time.After(3 * time.Second):
		t.Fatal("the cancel did not end the permission's wait")
	}
	if stop := <-done; stop != "end_turn" {
		t.Fatalf("stop %q", stop)
	}
	if got := tr.String(); !strings.Contains(got, `s1:agent_message_chunk:{"outcome":{"outcome":"cancelled"}}`) || strings.Contains(got, "selected") {
		t.Fatalf("agent got %q", got)
	}
}

func TestCancelEndsAHangingTurn(t *testing.T) {
	c := pipedClient(t, Handler{})
	done := make(chan string, 1)
	go func() {
		stop, _ := c.Prompt(ctxFor(t), "s1", "hang")
		done <- stop
	}()
	time.Sleep(50 * time.Millisecond)
	if err := c.Cancel("s1"); err != nil {
		t.Fatal(err)
	}
	if stop := <-done; stop != "cancelled" {
		t.Fatalf("stop %q", stop)
	}
}

func TestTheClientRefusesFileSystemRequests(t *testing.T) {
	var tr transcript
	c := pipedClient(t, Handler{Update: tr.add})
	if _, err := c.Prompt(ctxFor(t), "s1", "fs"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tr.String(), `"code":-32601`) {
		t.Fatalf("agent got %q", tr.String())
	}
}

func TestACallEndsWhenTheAgentGoes(t *testing.T) {
	clientIn, agentOut, _ := os.Pipe()
	agentIn, clientOut, _ := os.Pipe()
	c := NewClient(clientIn, clientOut, Handler{})
	go func() {
		buf := make([]byte, 4096)
		_, _ = agentIn.Read(buf) // read the request, then go away
		_ = agentOut.Close()
	}()
	_, err := c.Initialize(ctxFor(t))
	if err != ErrClosed {
		t.Fatalf("err %v, want ErrClosed", err)
	}
	if _, err := c.NewSession(ctxFor(t), "/work", nil); err != ErrClosed {
		t.Fatalf("after close: %v", err)
	}
	select {
	case <-c.Done():
	default:
		t.Fatal("Done not closed")
	}
}

// brokenStream fails every read, as a stdout the agent broke would.
type brokenStream struct{}

func (brokenStream) Read([]byte) (int, error) { return 0, errors.New("stream broke") }

func TestAStreamThatBreaksStillReadsAsClosed(t *testing.T) {
	c := NewClient(brokenStream{}, io.Discard, Handler{})
	_, err := c.Initialize(ctxFor(t))
	if !errors.Is(err, ErrClosed) || !strings.Contains(fmt.Sprint(err), "stream broke") {
		t.Fatalf("err %v, want ErrClosed wrapping the read error", err)
	}
}

func startFake(t *testing.T, mode string) *Process {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p, err := Start(Command{Path: exe, Env: append(os.Environ(), "ACP_FAKE_AGENT="+mode)}, Handler{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Stop(time.Second) })
	return p
}

func TestAStartedAgentRunsInItsOwnProcessGroup(t *testing.T) {
	p := startFake(t, "plain")
	if _, err := p.Initialize(ctxFor(t)); err != nil {
		t.Fatal(err)
	}
	pgid, err := syscall.Getpgid(p.PID())
	if err != nil || pgid != p.PID() || pgid == syscall.Getpgrp() {
		t.Fatalf("pgid %d (pid %d, ours %d) %v", pgid, p.PID(), syscall.Getpgrp(), err)
	}
	if err := p.Stop(time.Second); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.Exited():
	default:
		t.Fatal("not reaped")
	}
}

// Stop ends the agent's whole group: a tool it started does not outlive it.
func TestStoppingAnAgentEndsWhatItStarted(t *testing.T) {
	exe, _ := os.Executable()
	cmd := Command{Path: exe, Env: append(os.Environ(), "ACP_FAKE_AGENT=with-child")}
	r, w, _ := os.Pipe()
	cmd.Stderr = w
	p, err := Start(cmd, Handler{})
	_ = w.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Initialize(ctxFor(t)); err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(r)
	scanner.Scan()
	child, err := strconv.Atoi(strings.TrimPrefix(scanner.Text(), "child="))
	if err != nil {
		t.Fatalf("child pid from %q: %v", scanner.Text(), err)
	}
	if err := p.Stop(300 * time.Millisecond); err != nil {
		t.Fatal(err)
	}
	// The grandchild is not ours to reap; it is gone once kill 0 fails.
	deadline := time.Now().Add(3 * time.Second)
	for syscall.Kill(child, 0) == nil {
		if time.Now().After(deadline) {
			_ = exec.Command("kill", "-9", strconv.Itoa(child)).Run()
			t.Fatalf("grandchild %d outlived Stop", child)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A request is answered once, however often its handler replies.
func TestARequestIsAnsweredOnce(t *testing.T) {
	clientIn, agentOut, _ := os.Pipe()
	agentIn, clientOut, _ := os.Pipe()
	t.Cleanup(func() { _ = agentOut.Close(); _ = agentIn.Close() })
	newConn(clientIn, clientOut, nil, func(_ context.Context, _ string, _ json.RawMessage, reply func(any, *Error)) {
		reply(map[string]any{"n": 1}, nil)
		reply(map[string]any{"n": 2}, nil)
	})
	_, _ = agentOut.WriteString(`{"jsonrpc":"2.0","id":"r1","method":"x/y","params":{}}` + "\n")
	_, _ = agentOut.WriteString(`{"jsonrpc":"2.0","id":"r2","method":"x/y","params":{}}` + "\n")
	lines := make(chan string, 4)
	go func() {
		scanner := bufio.NewScanner(agentIn)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()
	var got []string
	timeout := time.After(300 * time.Millisecond)
	for collecting := true; collecting; {
		select {
		case line := <-lines:
			got = append(got, line)
		case <-timeout:
			collecting = false
		}
	}
	if len(got) != 2 || !strings.Contains(got[0], `"n":1`) || !strings.Contains(got[1], `"n":1`) {
		t.Fatalf("answers %q, want one {n:1} per request", got)
	}
}

// Stop asks the whole group to terminate first, so a tool can shut down
// cleanly before anything is killed.
func TestStoppingAnAgentLetsItsToolsShutDown(t *testing.T) {
	exe, _ := os.Executable()
	r, w, _ := os.Pipe()
	p, err := Start(Command{Path: exe, Env: append(os.Environ(), "ACP_FAKE_AGENT=graceful-child"), Stderr: w}, Handler{})
	_ = w.Close()
	if err != nil {
		t.Fatal(err)
	}
	lines := make(chan string, 4)
	go func() {
		scanner := bufio.NewScanner(r)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		close(lines)
	}()
	if first := <-lines; !strings.HasPrefix(first, "child=") {
		t.Fatalf("first line %q", first)
	}
	if err := p.Stop(2 * time.Second); err != nil {
		t.Fatal(err)
	}
	for line := range lines {
		if line == "bye" {
			return
		}
	}
	t.Fatal("the tool never got SIGTERM")
}

// A session/list reply that is not a page (no sessions array) is an error,
// never a miss: the id's absence is not established (#1197 review).
func TestASessionListReplyWithoutSessionsIsAnError(t *testing.T) {
	t.Setenv(acptest.SessionsEnv, "s-a=/work/a")
	t.Setenv(acptest.ListEmptyEnv, "1")
	c := pipedClient(t, Handler{})
	if _, ok, err := c.FindSession(ctxFor(t), "s-a"); ok || !errors.Is(err, ErrSessionListIncomplete) {
		t.Fatalf("a reply with no sessions: %v %v", ok, err)
	}
}
