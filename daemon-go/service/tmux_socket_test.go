package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

// fakeTmuxServer puts a tmux on PATH that counts its calls and answers with
// the socket in its answer file, or fails while that file is absent. The
// socket cache and clock are reset, and restored afterwards.
func fakeTmuxServer(t *testing.T) (calls func() int, serve func(socket string), now *time.Time) {
	t.Helper()
	dir := t.TempDir()
	count, answer := filepath.Join(dir, "calls"), filepath.Join(dir, "answer")
	script := "#!/bin/sh\necho x >> " + count + "\n[ -f " + answer + " ] || exit 1\ncat " + answer + "\n"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_TMPDIR", "")

	ownTmuxSocket.Lock()
	saved := struct {
		env, socket string
		at          time.Time
	}{ownTmuxSocket.env, ownTmuxSocket.socket, ownTmuxSocket.unknownAt}
	ownTmuxSocket.env, ownTmuxSocket.socket, ownTmuxSocket.unknownAt = "", "", time.Time{}
	ownTmuxSocket.Unlock()
	clock := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	prevNow := tmuxSocketNow
	tmuxSocketNow = func() time.Time { return clock }
	t.Cleanup(func() {
		tmuxSocketNow = prevNow
		ownTmuxSocket.Lock()
		ownTmuxSocket.env, ownTmuxSocket.socket, ownTmuxSocket.unknownAt = saved.env, saved.socket, saved.at
		ownTmuxSocket.Unlock()
	})

	calls = func() int {
		raw, _ := os.ReadFile(count)
		return strings.Count(string(raw), "x")
	}
	serve = func(socket string) {
		if err := os.WriteFile(answer, []byte(socket+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return calls, serve, &clock
}

// With no server answering, tmux is asked once per tmuxUnknownTTL, not on
// every lookup; a server that starts later is seen once that passes, and its
// socket is then kept (#1120).
func TestTmuxServerSocketCachesAnUnknownAnswerBriefly(t *testing.T) {
	calls, serve, now := fakeTmuxServer(t)

	for i := 0; i < 3; i++ {
		if got := TmuxServerSocket(); got != "" {
			t.Fatalf("socket = %q with no server", got)
		}
	}
	if n := calls(); n != 1 {
		t.Fatalf("tmux asked %d times within the TTL, want 1", n)
	}

	socket := filepath.Join(t.TempDir(), "default")
	serve(socket)
	*now = now.Add(tmuxUnknownTTL - time.Millisecond)
	if got := TmuxServerSocket(); got != "" || calls() != 1 {
		t.Fatalf("asked again inside the TTL: socket %q, %d calls", got, calls())
	}

	*now = now.Add(time.Millisecond)
	want := proto.CanonicalSocket(socket)
	if got := TmuxServerSocket(); got != want {
		t.Fatalf("socket = %q after the TTL, want %q", got, want)
	}
	*now = now.Add(time.Hour)
	if got := TmuxServerSocket(); got != want || calls() != 2 {
		t.Fatalf("known socket not kept: %q, %d calls", got, calls())
	}
}

// A changed environment (another server a bare tmux would pick) asks again
// at once, even inside an unknown answer's TTL.
func TestTmuxServerSocketAsksAgainWhenTheEnvironmentChanges(t *testing.T) {
	calls, _, _ := fakeTmuxServer(t)
	TmuxServerSocket()
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	TmuxServerSocket()
	if n := calls(); n != 2 {
		t.Fatalf("tmux asked %d times across an environment change, want 2", n)
	}
}
