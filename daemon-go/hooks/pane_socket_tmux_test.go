package hooks

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/internal/tmuxtest"
	"github.com/repowire/repowire/daemon-go/proto"
)

// Two real tmux servers hand out the same pane id, so a pane id names a pane
// only with its server's socket (#1033). The lifecycle hook runs from
// run-shell, where tmux sets $TMUX to its own server; RunLifecycle sends that
// socket, canonical, so the daemon can tell the two %0 panes apart.
func TestLifecycleNamesTheServerOfARealPane(t *testing.T) {
	// FollowEnv: no PATH shim, so the second sandbox finds the real tmux and
	// not the first one's shim. The test makes no bare tmux call, and TMUX is
	// only ever set to server B's own value.
	a := tmuxtest.New(t, tmuxtest.FollowEnv())
	a.Start()
	b := tmuxtest.New(t, tmuxtest.FollowEnv())
	b.Start()

	paneA, err := a.Run("display-message", "-p", "#{pane_id}")
	if err != nil {
		t.Fatal(err)
	}
	paneB, err := b.Run("display-message", "-p", "#{pane_id}")
	if err != nil {
		t.Fatal(err)
	}
	if paneA != paneB {
		t.Skipf("the servers' first panes differ (%s, %s): nothing collides", paneA, paneB)
	}
	socketA, socketB := proto.CanonicalSocket(a.Socket), proto.CanonicalSocket(b.Socket)
	if socketA == socketB {
		t.Fatalf("two servers share socket %s", socketA)
	}

	// What a lifecycle hook in server B sees.
	out := filepath.Join(b.Dir, "tmux-env")
	if _, err := b.Run("run-shell", `printf %s "$TMUX" > `+out); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if got := proto.SocketFromTMUX(string(raw)); got != socketB {
		t.Fatalf("run-shell $TMUX = %q: socket %q, want server B's %q", raw, got, socketB)
	}
	// The sandbox lives under /tmp; on macOS tmux may spell it /private/tmp.
	if got := proto.SocketFromTMUX(b.TMUX()); got != socketB {
		t.Fatalf("#{socket_path} %q does not canonicalize to %q", got, socketB)
	}

	bodies := make(chan map[string]any, 4)
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if strings.HasSuffix(r.URL.Path, "/pane-died") {
			bodies <- body
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer daemon.Close()
	configureHookTestDaemon(t, daemon.URL)

	t.Setenv("TMUX", string(raw))
	if code := RunLifecycle([]string{"pane-died", paneB}); code != 0 {
		t.Fatalf("RunLifecycle = %d", code)
	}
	body := <-bodies
	if body["pane_id"] != paneB || body["tmux_socket"] != socketB {
		t.Fatalf("pane-died body = %v, want pane %s in %s", body, paneB, socketB)
	}

	// Outside tmux nothing is guessed: the socket is left out.
	t.Setenv("TMUX", "")
	if code := RunLifecycle([]string{"pane-died", paneB}); code != 0 {
		t.Fatalf("RunLifecycle = %d", code)
	}
	if body := <-bodies; body["tmux_socket"] != nil {
		t.Fatalf("outside tmux the body named socket %v", body["tmux_socket"])
	}
}

// A ws-hook that rehook spawns from the daemon has TMUX_PANE but no $TMUX
// (launchd gives the daemon none), so it used to connect with no socket and
// its peer lost the one it had (#1231). It now asks tmux which server holds
// its pane, and its connect names that server.
func TestAHookStartedOutsideTmuxNamesItsPanesServer(t *testing.T) {
	srv := tmuxtest.New(t) // bare tmux reaches only this server; TMUX is cleared
	srv.Start()
	pane, err := srv.Run("display-message", "-p", "#{pane_id}")
	if err != nil {
		t.Fatal(err)
	}
	reset := func() { knownTmuxSocket.pane, knownTmuxSocket.socket = "", "" }
	reset()
	t.Cleanup(reset)
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", pane)
	connect := map[string]any{}
	setTmuxSocket(connect)
	if want := proto.CanonicalSocket(srv.Socket); connect["tmux_socket"] != want {
		t.Fatalf("connect tmux_socket = %v, want the pane's server %s", connect["tmux_socket"], want)
	}
	if q := paneQuery(pane); q.Get("tmux_socket") != proto.CanonicalSocket(srv.Socket) {
		t.Fatalf("pane query = %v", q)
	}

	// A pane no server has: unknown, never another server's socket.
	reset()
	t.Setenv("TMUX_PANE", "%999")
	if got := tmuxSocket(); got != "" {
		t.Fatalf("a pane no server holds: %q", got)
	}
}
