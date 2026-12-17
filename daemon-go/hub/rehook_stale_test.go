package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// staleStack is an inbox stack whose daemon is build 0.23.8, with spawn
// wired over a tmux probe that knows panes (pane -> its current path) and
// the pane-side apply stubbed: replaced records each pane it was asked to
// replace. spawned panes carry durable spawn ownership.
func staleStack(t *testing.T, panes map[string]string, spawned ...string) (*inboxStack, *[]string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir()) // the ownership file is per HOME: never the live one
	s := newInboxStack(t)
	tmux := &fakeTmux{evidence: map[string]*service.PlaceEvidence{}}
	for pane, path := range panes {
		tmux.evidence[pane] = &service.PlaceEvidence{PlaceID: pane, SessionName: "1", Label: "1:repowire", CurrentPath: path}
	}
	probe := tmux.Probe
	host, _ := os.Hostname() // the machine peers here register with
	ownership := service.NewFileOwnership(host, probe)
	s.h.WithSpawn(service.NewSpawnService(tmux, ownership, nil, nil), s.h.reg, nil, host, proto.CircleBoundarySession).WithBuild("0.23.8")
	var replaced []string
	old := replacePane
	replacePane = func(pane proto.Pane, _, _, _, _ string, _ int, _ string) (bool, error) {
		replaced = append(replaced, pane.ID)
		return true, nil
	}
	t.Cleanup(func() { replacePane = old })
	for _, pane := range spawned {
		ownership.MarkSpawned(service.LocalPane(pane), 0)
	}
	return s, &replaced
}

func hookFrame(name, pane string, build any) map[string]any {
	f := map[string]any{"display_name": name, "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/" + name, "pane_id": pane, "hook_version": 2}
	if build != nil {
		f["hook_build"] = build
	}
	return f
}

// A healthy ws-hook on another build, or on one that predates build
// reporting, is stale_binary; one on the daemon's build is healthy, and a
// socket that is no ws-hook is never stale (#703).
func TestRehookFindsHooksOnAnotherBuild(t *testing.T) {
	s, replaced := staleStack(t, map[string]string{"%1": "/work/old", "%2": "/work/none", "%3": "/work/current", "%4": "/work/plain"}, "%1", "%2", "%3", "%4")
	old := s.connect(t, hookFrame("old", "%1", "0.23.7"), nil)
	none := s.connect(t, hookFrame("none", "%2", nil), nil)
	current := s.connect(t, hookFrame("current", "%3", "0.23.8"), nil)
	plain := hookFrame("plain", "%4", nil)
	delete(plain, "hook_version") // a socket that is no ws-hook
	bridge := s.connect(t, plain, nil)
	ctx := context.Background()
	check := func(c *wsClient, reason, build string) {
		t.Helper()
		p, _ := s.h.reg.GetPeer(c.id)
		resp, err := s.h.rehookPeer(ctx, p, false)
		if err != nil || resp.Reason != reason || resp.HookBuild != build || resp.Acted {
			t.Fatalf("rehook %s = %+v, %v; want %s (hook build %q)", p.DisplayName, resp, err, reason, build)
		}
	}
	check(old, "stale_binary", "0.23.7")
	check(none, "stale_binary", "")
	check(current, "already_healthy", "0.23.8")
	check(bridge, "already_healthy", "")
	if len(*replaced) != 0 {
		t.Fatalf("a dry run replaced %v", *replaced)
	}

	// The bulk route: a dry run lists the two, apply replaces exactly them.
	stale := func(apply bool) RehookStaleResponse {
		t.Helper()
		w := httptest.NewRecorder()
		s.h.handleRehookStale(w, httptest.NewRequest(http.MethodPost, "/peers/rehook", strings.NewReader(`{"apply":`+map[bool]string{true: "true", false: "false"}[apply]+`}`)))
		var out RehookStaleResponse
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatalf("rehook stale = %d %s", w.Code, w.Body)
		}
		return out
	}
	dry := stale(false)
	if dry.DaemonBuild != "0.23.8" || len(dry.Peers) != 2 || dry.Peers[0].Reason != "stale_binary" || dry.Peers[1].Reason != "stale_binary" {
		t.Fatalf("dry run = %+v", dry)
	}
	applied := stale(true)
	if len(applied.Peers) != 2 || applied.Peers[0].Reason != "stale_binary_replaced" || !applied.Peers[0].Acted {
		t.Fatalf("apply = %+v", applied)
	}
	if got := strings.Join(*replaced, ","); got != "%2,%1" && got != "%1,%2" {
		t.Fatalf("replaced panes %q, want the two stale ones", got)
	}
}

// A stale hook whose pane tmux did not answer for is reported, never
// replaced; one the spawned set proves needs no tmux reading (#1496).
func TestRehookStaleReplacesNothingTmuxDidNotAnswerFor(t *testing.T) {
	s, replaced := staleStack(t, map[string]string{"%7": "/work/a", "%8": "/work/b"}, "%8")
	s.connect(t, hookFrame("a", "%7", "0.23.7"), nil)
	s.connect(t, hookFrame("b", "%8", "0.23.7"), nil)
	s.h.spawn.svc.Container().(*fakeTmux).unanswered = errors.New("tmux did not answer: signal: killed")
	w := httptest.NewRecorder()
	s.h.handleRehookStale(w, httptest.NewRequest(http.MethodPost, "/peers/rehook", strings.NewReader(`{"apply":true}`)))
	var out RehookStaleResponse
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if len(out.Peers) != 2 || len(*replaced) != 1 || (*replaced)[0] != "%8" {
		t.Fatalf("stale = %+v, replaced %v: want only the spawned %%8", out, *replaced)
	}
	for _, p := range out.Peers {
		if strings.HasPrefix(p.DisplayName, "a-") && (p.OK || p.Acted || p.Error == nil || !strings.Contains(fmt.Sprint(p.Error), "tmux_unavailable")) {
			t.Fatalf("%s = %+v, want tmux_unavailable and no action", p.DisplayName, p)
		}
	}
}

// With the daemon's own server not identified because tmux did not answer,
// rehook refuses retryably; only tmux saying no server runs is pane_not_live
// (#1496 review).
func TestRehookTellsAnUnknownServerFromNone(t *testing.T) {
	for unread, want := range map[error]string{errors.New("tmux did not say: signal: killed"): "tmux_unavailable", nil: "pane_not_live"} {
		t.Run(want, func(t *testing.T) { rehookWithUnknownServer(t, unread, want) })
	}
}

func rehookWithUnknownServer(t *testing.T, unread error, want string) {
	{
		s, replaced := staleStack(t, map[string]string{"%7": "/work/a"}, "")
		s.connect(t, hookFrame("a", "%7", "0.23.7"), nil)
		socket, prev := service.LocalServerSocket, service.LocalServerUnread
		service.LocalServerSocket = func() string { return "" }
		service.LocalServerUnread = func() error { return unread }
		w := httptest.NewRecorder()
		s.h.handleRehookStale(w, httptest.NewRequest(http.MethodPost, "/peers/rehook", strings.NewReader(`{"apply":true}`)))
		service.LocalServerSocket, service.LocalServerUnread = socket, prev
		var out RehookStaleResponse
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if len(out.Peers) != 1 || len(*replaced) != 0 || out.Peers[0].Acted || !strings.Contains(fmt.Sprint(out.Peers[0].Error), want) {
			t.Fatalf("unread %v: %+v replaced %v, want %s and no action", unread, out, *replaced, want)
		}
	}
}

// A stale hook whose pane cannot be proven this peer's is reported, never
// replaced, and the others go on.
func TestRehookStaleNeedsPaneProof(t *testing.T) {
	s, replaced := staleStack(t, map[string]string{"%7": "/work/unproven", "%8": "/work/proven"}, "%8")
	s.connect(t, hookFrame("unproven", "%7", "0.23.7"), nil)
	s.connect(t, hookFrame("proven", "%8", "0.23.7"), nil)
	// %7's pane now runs elsewhere, and it has no spawn ownership: unproven.
	s.h.spawn.svc.Container().(*fakeTmux).evidence["%7"].CurrentPath = "/work/someone-else"
	w := httptest.NewRecorder()
	s.h.handleRehookStale(w, httptest.NewRequest(http.MethodPost, "/peers/rehook", strings.NewReader(`{"apply":true}`)))
	var out RehookStaleResponse
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if len(out.Peers) != 2 {
		t.Fatalf("stale = %+v", out)
	}
	byName := map[string]RehookStaleOutcome{}
	for _, p := range out.Peers {
		byName[strings.SplitN(p.DisplayName, "-", 2)[0]] = p
	}
	if p := byName["unproven"]; p.OK || p.Acted || p.Error == nil {
		t.Fatalf("unproven = %+v, want an error and no action", p)
	}
	if p := byName["proven"]; !p.Acted {
		t.Fatalf("proven = %+v, want replaced", p)
	}
	if len(*replaced) != 1 || (*replaced)[0] != "%8" {
		t.Fatalf("replaced %v, want only %%8", *replaced)
	}
}
