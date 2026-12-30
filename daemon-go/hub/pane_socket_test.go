package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/internal/tmuxtest"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/rexcmd"
	"github.com/repowire/repowire/daemon-go/service"
)

// registerSocketPeer registers a peer on pane id of the tmux server at socket.
func registerSocketPeer(t *testing.T, reg *peer.Registry, path, socket, pane string) proto.PeerID {
	t.Helper()
	id, _, err := reg.AllocateAndRegister(context.Background(), peer.AllocateParams{
		Circle: "default", Backend: proto.AgentClaudeCode, Role: proto.RoleAgent, Path: &path,
		PaneID: &pane, TmuxSocket: &socket, Machine: "test",
	})
	if err != nil {
		t.Fatalf("register %s: %v", path, err)
	}
	return id
}

// A pane dying in one tmux server leaves the peer on the same pane id in
// another server alone, and does not touch the daemon's own spawn state for a
// pane that is not in its server (#1033).
func TestPaneDiedInAnotherServerLeavesNamesakeAlone(t *testing.T) {
	// The daemon's own server is a real sandbox, reached the way the daemon
	// reaches tmux (a bare tmux, pinned to the sandbox by tmuxtest's shim).
	own := tmuxtest.New(t)
	own.Start()
	local := service.TmuxServerSocket()
	if local != proto.CanonicalSocket(own.Socket) {
		t.Fatalf("daemon socket %q, want the sandbox's %q", local, proto.CanonicalSocket(own.Socket))
	}

	h := newTestHub(t)
	mux := http.NewServeMux()
	var forgotten, cleared []string
	h.WithLifecycle(NewLifecycleHandler(h.reg, h.transport, fakePaneLister{},
		func(pane proto.Pane) { forgotten = append(forgotten, pane.ID) },
		func(pane proto.Pane) { cleared = append(cleared, pane.ID) }, proto.CircleBoundarySession))
	h.Routes(mux)

	a := registerSocketPeer(t, h.reg, "/w/a", "/srv/a", "%3")
	b := registerSocketPeer(t, h.reg, "/w/b", "/srv/b", "%3")

	if rec := postLifecycle(t, mux, "/hooks/lifecycle/pane-died", paneDiedRequest{PaneID: "%3", TmuxSocket: "/srv/b"}); rec.Code != http.StatusOK {
		t.Fatalf("pane-died: %d %s", rec.Code, rec.Body.String())
	}
	if p, _ := h.reg.GetPeer(a); p.Status == proto.StatusOffline {
		t.Fatal("server A's %3 went offline for a pane that died in server B")
	}
	if p, _ := h.reg.GetPeer(b); p.Status != proto.StatusOffline {
		t.Fatalf("server B's %%3 should be offline, got %s", p.Status)
	}
	if len(forgotten) != 0 || len(cleared) != 0 {
		t.Fatalf("a foreign server's pane touched the daemon's pane state: forgot %v, cleared %v", forgotten, cleared)
	}

	// A pane of the daemon's own server still clears its state.
	c := registerSocketPeer(t, h.reg, "/w/c", local, "%5")
	if rec := postLifecycle(t, mux, "/hooks/lifecycle/pane-died", paneDiedRequest{PaneID: "%5", TmuxSocket: local}); rec.Code != http.StatusOK {
		t.Fatalf("pane-died: %d %s", rec.Code, rec.Body.String())
	}
	if p, _ := h.reg.GetPeer(c); p.Status != proto.StatusOffline {
		t.Fatalf("local %%5 should be offline, got %s", p.Status)
	}
	if len(forgotten) != 1 || forgotten[0] != "%5" || len(cleared) != 1 || cleared[0] != "%5" {
		t.Fatalf("local pane state not cleared: forgot %v, cleared %v", forgotten, cleared)
	}
}

// GET /peers/by-pane/{id}?tmux_socket= resolves the pane in that server.
func TestGetPeerByPaneNamesTheServer(t *testing.T) {
	h := newTestHub(t)
	mux := http.NewServeMux()
	h.Routes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	a := registerSocketPeer(t, h.reg, "/w/a", "/srv/a", "%3")
	b := registerSocketPeer(t, h.reg, "/w/b", "/srv/b", "%3")
	for socket, want := range map[string]proto.PeerID{"/srv/a": a, "/srv/b": b} {
		resp, err := http.Get(srv.URL + "/peers/by-pane/%253?tmux_socket=" + url.QueryEscape(socket))
		if err != nil {
			t.Fatal(err)
		}
		var info PeerInfo
		_ = json.NewDecoder(resp.Body).Decode(&info)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || info.PeerID != want {
			t.Errorf("by-pane in %s: status %d peer %q, want %q", socket, resp.StatusCode, info.PeerID, want)
		}
	}
	resp, err := http.Get(srv.URL + "/peers/by-pane/%253?tmux_socket=" + url.QueryEscape("/srv/c"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a third server's %%3: status %d, want 404", resp.StatusCode)
	}
}

// A closed rex block (the rex events watch reports it as a pane death) takes
// its peer offline and clears its state, like a tmux pane of the daemon's
// own server.
func TestPaneDiedForARexBlock(t *testing.T) {
	h := newTestHub(t)
	var forgotten, cleared []string
	lh := NewLifecycleHandler(h.reg, h.transport, fakePaneLister{},
		func(pane proto.Pane) { forgotten = append(forgotten, pane.ID) },
		func(pane proto.Pane) { cleared = append(cleared, pane.ID) }, proto.CircleBoundarySession)
	const block, server = "block:01a27fc1-1ac3-7c5c-8a72-f44b5339a6d0", "unix:///home/dev/rex/server.sock"
	id := registerSocketPeer(t, h.reg, "/w/rex", server, block)
	lh.HandlePaneDied(context.Background(), server, block)
	if p, _ := h.reg.GetPeer(id); p.Status != proto.StatusOffline {
		t.Fatalf("rex peer status %s, want OFFLINE", p.Status)
	}
	if len(forgotten) != 1 || forgotten[0] != block || len(cleared) != 1 || cleared[0] != block {
		t.Fatalf("rex block state: forgot %v, cleared %v", forgotten, cleared)
	}
}

// A renamed rex tab or session moves its peers' locators and ownership as a
// tmux rename does, with the labels read back from the session; a rename in
// another tab leaves a peer alone (Codex review of #1487: a stale label
// refused the peer's reconnect).
func TestRexRenamesFollowTheSession(t *testing.T) {
	h := newTestHub(t)
	type placed struct{ pane, tmuxSession, circle string }
	var updates []placed
	lh := NewLifecycleHandler(h.reg, h.transport, fakePaneLister{}, func(proto.Pane) {}, func(proto.Pane) {}, proto.CircleBoundarySession).
		WithPlacementUpdater(func(pane proto.Pane, tmuxSession, circle string) {
			updates = append(updates, placed{pane.ID, tmuxSession, circle})
		})
	const server = "unix:///home/dev/rex/server.sock"
	const ours, other = "block:01a27fc1-1ac3-7c5c-8a72-f44b5339a6d0", "block:01a27fc1-0000-7000-8000-000000000002"
	id := registerSocketPeer(t, h.reg, "/w/rex", server, ours)
	h.reg.UpdateTmuxSession(context.Background(), id, "mesh:proj")
	session, windows := "mesh", []rexcmd.Window{{ID: "window:a", Label: "proj", Blocks: []string{ours}}, {ID: "window:b", Label: "other", Blocks: []string{other}}}
	read := func(string) (string, []rexcmd.Window, error) { return session, windows, nil }

	lh.HandleRexEvent(context.Background(), server, rexcmd.Event{Type: rexcmd.WindowLabelEvent, SessionID: "session:1", WindowID: "window:b", Label: "x"}, read)
	if p, _ := h.reg.GetPeer(id); *p.TmuxSession != "mesh:proj" || len(updates) != 0 {
		t.Fatalf("another tab's rename moved the peer: %q %v", *p.TmuxSession, updates)
	}
	windows[0].Label = "renamed"
	lh.HandleRexEvent(context.Background(), server, rexcmd.Event{Type: rexcmd.WindowLabelEvent, SessionID: "session:1", WindowID: "window:a", Label: "renamed"}, read)
	if p, _ := h.reg.GetPeer(id); *p.TmuxSession != "mesh:renamed" || len(updates) != 1 || updates[0] != (placed{ours, "mesh:renamed", "default"}) {
		t.Fatalf("tab rename: %q %v", *p.TmuxSession, updates)
	}
	session = "mesh2"
	lh.HandleRexEvent(context.Background(), server, rexcmd.Event{Type: rexcmd.SessionLabelEvent, SessionID: "session:1", Label: "mesh2"}, read)
	if p, _ := h.reg.GetPeer(id); *p.TmuxSession != "mesh2:renamed" || p.Circle != "mesh2" || len(updates) != 2 || updates[1] != (placed{ours, "mesh2:renamed", "mesh2"}) {
		t.Fatalf("session rename: %q circle %q %v", *p.TmuxSession, p.Circle, updates)
	}
	// A label that is no valid circle id moves its peers to the circle it
	// names (#1493), and keeps the label as their locator.
	session = "Client Work"
	lh.HandleRexEvent(context.Background(), server, rexcmd.Event{Type: rexcmd.SessionLabelEvent, SessionID: "session:1", Label: session}, read)
	if p, _ := h.reg.GetPeer(id); *p.TmuxSession != "Client Work:renamed" || p.Circle != "Client-Work" || updates[2] != (placed{ours, "Client Work:renamed", "Client-Work"}) {
		t.Fatalf("label rename: %q circle %q %v", *p.TmuxSession, p.Circle, updates)
	}
	// A label with no valid character names its hash's circle, as a
	// reconnect derives it; a label holding ":" keeps the tab from the live
	// session, not a split of the old locator.
	session = "日本"
	lh.HandleRexEvent(context.Background(), server, rexcmd.Event{Type: rexcmd.SessionLabelEvent, SessionID: "session:1", Label: session}, read)
	if p, _ := h.reg.GetPeer(id); p.Circle != proto.RexSessionCircle("日本") || !strings.HasPrefix(p.Circle, "rex-") {
		t.Fatalf("unicode label: circle %q", p.Circle)
	}
	session = "Client:Work"
	lh.HandleRexEvent(context.Background(), server, rexcmd.Event{Type: rexcmd.SessionLabelEvent, SessionID: "session:1", Label: session}, read)
	session = "Next"
	lh.HandleRexEvent(context.Background(), server, rexcmd.Event{Type: rexcmd.SessionLabelEvent, SessionID: "session:1", Label: session}, read)
	if p, _ := h.reg.GetPeer(id); *p.TmuxSession != "Next:renamed" {
		t.Fatalf("after a label with a colon the locator is %q, want Next:renamed", *p.TmuxSession)
	}
}
