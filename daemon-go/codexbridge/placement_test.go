package codexbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/hooks"
	"github.com/repowire/repowire/daemon-go/hub"
	"github.com/repowire/repowire/daemon-go/internal/boundedcmd"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// noRexServer is rex's answer when no server runs, as rex 1.0.1 prints it.
const noRexServer = `echo "Error: no Rex server is running at /tmp/rex/server.sock, and autostart is disabled" >&2; exit 4`

// installRex puts a rex running body first in rexcmd's search, so no test
// here reads the host's rex.
func installRex(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "rex"), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REX_BIN_DIR", dir)
}

// rexTab is one block, alone in its tab, of the session labelled session.
type rexTab struct{ session, program, cwd string }

const rexWindow = "01a27fb9-8a2d-7ed8-9da4-aa8b12a6e8"

// fakeRexTabs installs a rex whose server holds tabs, one session each.
// brokenAfter makes every block from that index on fail to answer.
func fakeRexTabs(t *testing.T, tabs []rexTab, brokenAfter ...int) {
	t.Helper()
	dir := t.TempDir()
	put := func(name string, value any) {
		raw, _ := json.Marshal(value)
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The blocks' root process: not this test, whose own path names codex.
	root := exec.Command("sleep", "60")
	if err := root.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Process.Kill(); _ = root.Wait() })
	sessions := []map[string]any{}
	for i, tab := range tabs {
		sessions = append(sessions, map[string]any{"session_id": fmt.Sprintf("session:%d", i), "label": tab.session})
		put(fmt.Sprintf("session:%d", i), map[string]any{
			"session_id": fmt.Sprintf("session:%d", i), "label": tab.session,
			"windows": []any{map[string]any{"window_id": fmt.Sprintf("window:%s%02d", rexWindow, i), "layers": []any{
				map[string]any{"blocks": []any{map[string]any{"block_id": fmt.Sprintf("block:%d", i)}}},
			}}},
		})
		if len(brokenAfter) > 0 && i >= brokenAfter[0] {
			continue
		}
		put(fmt.Sprintf("block:%d", i), map[string]any{
			"last_exit": nil, "child": map[string]any{"pid": root.Process.Pid},
			"foreground": map[string]any{"name": tab.program, "cwd": tab.cwd},
		})
	}
	put("ls", map[string]any{"sessions": sessions})
	installRex(t, `case "$*" in
*" ls --json") cat "`+dir+`/ls" ;;
*"session inspect "*) cat "`+dir+`/$4" ;;
*"block call "*) cat "`+dir+`/$5" 2>/dev/null || { echo "Error: request timed out" >&2; exit 1; } ;;
*) echo "Error: unexpected call: $*" >&2; exit 2 ;;
esac`)
}

type registration struct{ circle, source, pane, server string }

// registers is what a thread discovered in cwd first registers with.
func registers(t *testing.T, cwd string, boundary proto.CircleBoundary) registration {
	t.Helper()
	bodies := make(chan map[string]any, 8)
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		select {
		case bodies <- body:
		default:
		}
		http.Error(w, "only the request matters", http.StatusTeapot)
	}))
	t.Cleanup(daemon.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	b := &Bridge{ctx: ctx, daemonHTTP: daemon.URL, boundary: boundary, threads: map[string]*threadPeer{}}
	b.addThread(map[string]any{"id": "thread-by-hand", "cwd": cwd, "threadSource": "user"}, false)
	select {
	case body := <-bodies:
		metadata, _ := body["metadata"].(map[string]any)
		if evidence, _ := metadata["tmux_evidence"].(map[string]any); strings.HasPrefix(stringValue(evidence, "pane_id"), proto.RexBlockPrefix) {
			t.Fatalf("a scanned rex block registered as evidence: %#v", evidence)
		}
		return registration{stringValue(body, "circle"), stringValue(body, "circle_source"), stringValue(body, "pane_id"), stringValue(body, "tmux_socket")}
	case <-time.After(8 * time.Second):
		t.Fatal("the thread did not register")
		return registration{}
	}
}

// What a thread first registers with: a circle only rex names is offered as a
// fallback, so the daemon keeps any non-default circle it already stored.
func TestAHandStartedCodexJoinsTheCircleItsContainerNames(t *testing.T) {
	cwd := t.TempDir()
	inTmux := tmuxPlacement{circle: "tmux-circle", session: "tmux-circle", windowID: "@9", paneID: "%24", panePID: 4242}
	for name, tc := range map[string]struct {
		tmux     tmuxPlacement
		tabs     []rexTab
		broken   []int
		boundary proto.CircleBoundary
		want     registration
	}{
		"its rex session's": {
			tabs: []rexTab{{"calm-summit", "codex", cwd}, {"other", "claude", cwd}, {"third", "codex", "/elsewhere"}},
			want: registration{circle: "calm-summit", source: "fallback"},
		},
		"a label made a valid circle id": {
			tabs: []rexTab{{"Client Work", "codex", cwd}},
			want: registration{circle: "Client-Work", source: "fallback"},
		},
		"its rex tab's under the window boundary": {
			tabs: []rexTab{{"calm-summit", "codex", cwd}}, boundary: proto.CircleBoundaryWindow,
			want: registration{circle: "window-" + rexWindow + "00", source: "fallback"},
		},
		"two tabs of one circle": {
			tabs: []rexTab{{"calm-summit", "codex", cwd}, {"calm-summit", "codex", cwd}},
			want: registration{circle: "calm-summit", source: "fallback"},
		},
		"no match": {
			tabs: []rexTab{{"calm-summit", "zsh", cwd}},
			want: registration{circle: "default", source: "fallback"},
		},
		"two rex circles": {
			tabs: []rexTab{{"calm-summit", "codex", cwd}, {"other", "codex", cwd}},
			want: registration{circle: "default", source: "fallback"},
		},
		"a match and a block rex did not answer for": {
			tabs: []rexTab{{"calm-summit", "codex", cwd}, {"other", "codex", cwd}}, broken: []int{1},
			want: registration{circle: "default", source: "fallback"},
		},
		"tmux alone": {
			tmux: inTmux, tabs: []rexTab{{"calm-summit", "zsh", cwd}},
			want: registration{circle: "tmux-circle", source: "tmux"},
		},
		"tmux and rex in different circles": {
			tmux: inTmux, tabs: []rexTab{{"calm-summit", "codex", cwd}},
			want: registration{circle: "default", source: "fallback"},
		},
		"tmux and rex in one circle": {
			tmux: inTmux, tabs: []rexTab{{"tmux-circle", "codex", cwd}},
			want: registration{circle: "tmux-circle", source: "tmux"},
		},
		"tmux and rex in one tab's circle": {
			tmux: tmuxPlacement{circle: "window-" + rexWindow + "00"}, tabs: []rexTab{{"calm-summit", "codex", cwd}}, boundary: proto.CircleBoundaryWindow,
			want: registration{circle: "window-" + rexWindow + "00", source: "tmux_window"},
		},
		"rex when tmux is ambiguous": {
			tmux: tmuxPlacement{err: errors.New("two circles")}, tabs: []rexTab{{"calm-summit", "codex", cwd}},
			want: registration{circle: "default", source: "fallback"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			stubTmuxPlacement(t, tc.tmux)
			fakeRexTabs(t, tc.tabs, tc.broken...)
			if tc.boundary == "" {
				tc.boundary = proto.CircleBoundarySession
			}
			if got := registers(t, cwd, tc.boundary); got != tc.want {
				t.Fatalf("registered %+v, want %+v", got, tc.want)
			}
		})
	}
}

// Codex under node is not its block's foreground name; its process tree is.
func TestARexBlockRunningCodexUnderAShellIsFound(t *testing.T) {
	block := func(program string, pid int) bool {
		return blockRunsCodex(program, pid, "100 1 login\n101 100 -zsh\n102 101 node /opt/homebrew/bin/codex\n200 1 zsh\n")
	}
	if !block("node", 100) || !block("codex", 200) || block("zsh", 200) {
		t.Fatal("codex is found by its process tree or its foreground name, and only so")
	}
	if block("", 0) {
		t.Fatal("a block with no program matched every process")
	}
}

func TestRegistrationWithoutRex(t *testing.T) {
	inTmux := tmuxPlacement{circle: "tmux-circle", paneID: "%24"}
	for name, install := range map[string]func(*testing.T){
		"no server": func(t *testing.T) { installRex(t, noRexServer) },
		"no CLI": func(t *testing.T) {
			ps, err := os.Readlink("/bin/ps")
			if err != nil {
				ps = "/bin/ps"
			}
			dir := t.TempDir()
			_ = os.Symlink(ps, filepath.Join(dir, "ps"))
			t.Setenv("PATH", dir)
			t.Setenv("REX_BIN_DIR", "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			install(t)
			stubTmuxPlacement(t, inTmux)
			if got := registers(t, t.TempDir(), proto.CircleBoundarySession); got.circle != "tmux-circle" {
				t.Fatalf("registered %+v, want the tmux circle unchanged", got)
			}
			stubTmuxPlacement(t, tmuxPlacement{})
			if got := registers(t, t.TempDir(), proto.CircleBoundarySession); got != (registration{circle: "default", source: "fallback"}) {
				t.Fatalf("registered %+v, want default", got)
			}
		})
	}
}

// A rex that hangs costs its own thread rexScanBudget, plus the wait for a
// pipe a stray process keeps open, and nobody else anything: addThread, which
// runs on the App Server's read loop, returns.
func TestAHungRexDoesNotHoldUpRegistration(t *testing.T) {
	previous := rexScanBudget
	rexScanBudget = 300 * time.Millisecond
	t.Cleanup(func() { rexScanBudget = previous })
	// Slack for a loaded machine; still under rexcmd.Timeout (5s), so a scan
	// bounded only by that fails here.
	limit := rexScanBudget + boundedcmd.WaitDelay + 1200*time.Millisecond

	for name, body := range map[string]string{
		"rex itself":              "exec sleep 30",
		"a child holding stdout":  "sleep 30 &\nwait",
		"a child rex left behind": "sleep 30 &\nexit 0",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			installRex(t, body)
			stubTmuxPlacement(t, tmuxPlacement{})

			ctx, cancel := context.WithCancel(context.Background())
			b := &Bridge{ctx: ctx, daemonHTTP: "http://127.0.0.1:0", threads: map[string]*threadPeer{}}
			start := time.Now()
			b.addThread(map[string]any{"id": "thread-read-loop", "cwd": t.TempDir(), "threadSource": "user"}, false)
			if took := time.Since(start); took >= rexScanBudget {
				t.Fatalf("addThread waited %s for rex", took)
			}
			cancel()

			start = time.Now()
			got := registers(t, t.TempDir(), proto.CircleBoundarySession)
			if took := time.Since(start); took > limit {
				t.Fatalf("registration took %s, want at most %s", took, limit)
			}
			if got != (registration{circle: "default", source: "fallback"}) {
				t.Fatalf("registered %+v, want default", got)
			}
		})
	}
}

// A bridge restart finds a known thread again. A codex in the thread's
// directory need not be the thread's, so a circle only rex names may lift the
// thread out of default but never out of a circle it was given, whether or
// not the thread's certificate survived. A tmux match decides as it did.
func TestAKnownThreadLeavesOnlyDefaultForARexCircle(t *testing.T) {
	inTmux := func(circle string) tmuxPlacement {
		return tmuxPlacement{circle: circle, session: circle, windowID: "@9", paneID: "%24", panePID: 4242}
	}
	for name, tc := range map[string]struct {
		stored, now tmuxPlacement
		rex, want   string
	}{
		"a given circle is kept":       {stored: inTmux("client-a"), rex: "client-b", want: "client-a"},
		"default is upgraded":          {rex: "client-b", want: "client-b"},
		"default stays with no match":  {want: "default"},
		"tmux still moves the thread":  {stored: inTmux("client-a"), now: inTmux("client-b"), want: "client-b"},
		"tmux and rex agreeing do too": {stored: inTmux("client-a"), now: inTmux("client-b"), rex: "client-b", want: "client-b"},
	} {
		for _, certificate := range []string{"kept", "lost"} {
			t.Run(name+"/certificate "+certificate, func(t *testing.T) {
				t.Setenv("HOME", t.TempDir())
				cwd := t.TempDir()
				newBridge := newDaemon(t)

				installRex(t, noRexServer)
				stubTmuxPlacement(t, tc.stored)
				before := newBridge(cwd)

				if certificate == "lost" {
					if err := hooks.WriteRuntimeIdentity("codex", "thread-known", map[string]any{"birth_certificate": nil}); err != nil {
						t.Fatal(err)
					}
				}
				var tabs []rexTab
				if tc.rex != "" {
					tabs = []rexTab{{tc.rex, "codex", cwd}}
				}
				fakeRexTabs(t, tabs)
				stubTmuxPlacement(t, tc.now)
				after := newBridge(cwd)

				if after.PeerID != before.PeerID {
					t.Fatalf("the thread changed peer: %s, then %s", before.PeerID, after.PeerID)
				}
				if after.Circle != tc.want {
					t.Fatalf("circle %q, then %q, want %q", before.Circle, after.Circle, tc.want)
				}
			})
		}
	}
}

// newDaemon runs a real registry and hub. The returned function connects
// thread-known in cwd through a new bridge, as one that just started, and
// gives the peer the daemon then holds.
func newDaemon(t *testing.T) func(cwd string) proto.Peer {
	t.Helper()
	store, err := state.NewStore(filepath.Join(t.TempDir(), "daemon.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	transport := service.NewWebSocketTransport()
	reg, err := peer.NewRegistry(context.Background(), store, activityNoProcesses{}, transport)
	if err != nil {
		t.Fatal(err)
	}
	reg.WithSessionIndex(store)
	mux := http.NewServeMux()
	hub.NewHubWithTransport(reg, transport, "fixture-secret").WithReadDeps(nil, store).Routes(mux)
	var registrations atomic.Int32
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/peers" {
			registrations.Add(1)
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(daemon.Close)
	if err := hooks.WriteRuntimeIdentity("codex", "thread-known", map[string]any{"mesh_context_injected": true}); err != nil {
		t.Fatal(err)
	}
	return func(cwd string) proto.Peer {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		b := &Bridge{ctx: ctx, daemonHTTP: daemon.URL, daemonWS: "ws" + strings.TrimPrefix(daemon.URL, "http") + "/ws",
			token: "fixture-secret", boundary: proto.CircleBoundarySession, threads: map[string]*threadPeer{}}
		b.addThread(map[string]any{"id": "thread-known", "cwd": cwd, "threadSource": "user"}, false)
		p := b.threads["thread-known"]
		for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			p.mu.Lock()
			id, connected := p.peerID, p.conn != nil
			p.mu.Unlock()
			if !connected {
				continue
			}
			if registered, ok := reg.GetPeer(proto.PeerID(id)); ok {
				if n := registrations.Swap(0); n != 1 {
					t.Fatalf("got %d registrations for one thread, want 1", n)
				}
				return *registered
			}
		}
		t.Fatal("the thread did not connect")
		return proto.Peer{}
	}
}

// A hint, then REPOWIRE_CODEX_CIRCLE, outrank the scan.
func TestTheRexScanYieldsToAHintAndTheConfiguredCircle(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	stubTmuxPlacement(t, tmuxPlacement{})
	fakeRexTabs(t, []rexTab{{"calm-summit", "codex", cwd}})
	t.Setenv("REPOWIRE_CODEX_CIRCLE", "configured")
	if got := registers(t, cwd, proto.CircleBoundarySession); got.circle != "configured" {
		t.Fatalf("registered %+v, want the configured circle", got)
	}
	writeSpawnHint(t, cwd, "%22", "hinted")
	if got := registers(t, cwd, proto.CircleBoundarySession); got.circle != "hinted" || got.source != "spawn_hint" {
		t.Fatalf("registered %+v, want the hint's circle", got)
	}
}

// The scan reads no hint: one queued for another server's pane stays there.
func TestTheRexScanLeavesAnotherSpawnsHintQueued(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	writeSpawnHint(t, cwd, "%24", "daemons", "/tmp/tmux-1/default")
	stubTmuxPlacement(t, tmuxPlacement{circle: "calm-summit", paneID: "%24", socket: "/tmp/tmux-1/other"})
	fakeRexTabs(t, []rexTab{{"calm-summit", "codex", cwd}})
	if got := registers(t, cwd, proto.CircleBoundarySession); got != (registration{circle: "calm-summit", source: "tmux"}) {
		t.Fatalf("registered %+v, want the scanned circle and no pane", got)
	}
	if left := hooks.ConsumeSpawnHint(cwd, "codex", proto.Pane{ID: "%24"}); stringValue(left, "circle") != "daemons" {
		t.Fatalf("the hint must stay queued, got %#v", left)
	}
}
