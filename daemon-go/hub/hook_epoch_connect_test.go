package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// registerOnPane registers a hook's peer on %40 of the daemon's own server,
// as SessionStart does (claiming claim, when given), and returns its id and
// the epoch for the hook.
func (s *paneConnectHub) registerOnPane(t *testing.T, mux *http.ServeMux, claim proto.PeerID) (proto.PeerID, string) {
	t.Helper()
	pane, socket, circle := "%40", service.TestDaemonSocket, "1"
	req := RegisterPeerRequest{Name: "work", Path: &s.path, PaneID: &pane,
		TmuxSocket: &socket, Backend: proto.AgentClaudeCode, Circle: &circle}
	if claim != "" {
		id := string(claim)
		req.PeerID = &id
	}
	rec := postLifecycleJSON(t, mux, "/peers", req)
	var registered RegisterResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &registered) != nil {
		t.Fatalf("register: %d %s", rec.Code, rec.Body.String())
	}
	if registered.HookEpoch == "" {
		t.Fatalf("a pane-backed registration returned no hook epoch: %+v", registered)
	}
	return proto.PeerID(registered.PeerID), registered.HookEpoch
}

func hookFields(epoch *string) map[string]any {
	fields := map[string]any{"tmux_socket": service.TestDaemonSocket}
	if epoch != nil {
		fields["hook_epoch"] = *epoch
	}
	return fields
}

// reading keeps reading conn, as a hook does (a close handshake waits for
// the client), and returns a channel closed once the connection ends.
func reading(conn *websocket.Conn) <-chan struct{} {
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for {
			if _, _, err := conn.Read(context.Background()); err != nil {
				return
			}
		}
	}()
	return ended
}

func endsWithin(ended <-chan struct{}) bool {
	select {
	case <-ended:
		return true
	case <-time.After(2 * time.Second):
		return false
	}
}

// The handover end to end (#1399): a re-registration mints an epoch; until
// its hook connects the old one keeps working; the new hook's connect ends
// the old connection; the old hook's reconnect is refused for good, with the
// peer left online on the new hook; and the old hook's report that its agent
// exited does not take the peer offline.
func TestAHandoverRetiresTheHookItReplaces(t *testing.T) {
	s := newPaneConnectHub(t, paneProcs{alive: map[int]bool{901: true}, root: map[int]int{901: 900}})
	mux := http.NewServeMux()
	s.h.Routes(mux)

	id, first := s.registerOnPane(t, mux, "")
	resp, firstConn := s.connect(t, "%40", 901, string(id), hookFields(&first))
	if resp["type"] != "connected" || resp["hook_epoch"] != first {
		t.Fatalf("first hook = %v", resp)
	}
	reading(firstConn)
	again, next := s.registerOnPane(t, mux, id)
	if again != id || next == first {
		t.Fatalf("re-registration = %s with %q", again, next)
	}
	resp, old := s.connect(t, "%40", 901, string(id), hookFields(&first))
	if resp["type"] != "connected" {
		t.Fatalf("the old hook was refused before the new one connected: %v", resp)
	}
	oldEnded := reading(old)

	resp, newConn := s.connect(t, "%40", 901, string(id), hookFields(&next))
	if resp["type"] != "connected" || resp["hook_epoch"] != next {
		t.Fatalf("new hook = %v", resp)
	}
	reading(newConn)
	if !endsWithin(oldEnded) {
		t.Fatal("the handover left the old hook's connection open")
	}
	for name, epoch := range map[string]*string{"its old epoch": &first, "no epoch (an older hook)": nil} {
		resp, _ := s.connect(t, "%40", 901, string(id), hookFields(epoch))
		if resp["type"] != "error" || resp["code"] != codeUnprovenTakeover || resp["final"] != true {
			t.Fatalf("old hook with %s = %v", name, resp)
		}
	}
	if p, ok := s.h.reg.GetPeer(id); !ok || p.Status == proto.StatusOffline || !s.h.transport.IsConnected(id) {
		t.Fatalf("after refusing the old hook the peer is %+v, connected %v", p, s.h.transport.IsConnected(id))
	}

	stale := postLifecycleJSON(t, mux, "/peers/"+string(id)+"/offline", map[string]any{
		"reason": "agent_exited", "source": "ws_hook", "terminal": true, "pane_id": "%40", "hook_epoch": first})
	if p, _ := s.h.reg.GetPeer(id); stale.Code != http.StatusOK || p.Status == proto.StatusOffline {
		t.Fatalf("the replaced hook's offline report took the peer offline: %d %+v", stale.Code, p)
	}
	current := postLifecycleJSON(t, mux, "/peers/"+string(id)+"/offline", map[string]any{
		"reason": "agent_exited", "source": "ws_hook", "terminal": false, "pane_id": "%40", "hook_epoch": next})
	if p, _ := s.h.reg.GetPeer(id); current.Code != http.StatusOK || p.Status != proto.StatusOffline {
		t.Fatalf("the current hook's offline report was ignored: %d %+v", current.Code, p)
	}
}

// A handover ends the hooks on its own server's pane only: a connection
// from another server's %40, or from a %40 whose server is not known, is
// left alone, as is one on another pane (mutation: close on a bare pane-id
// match). A connection is placed by the pane it connected from.
func TestAHandoverEndsOnlyHooksOnTheSameServersPane(t *testing.T) {
	h := newTestHub(t)
	ctx := context.Background()
	sock := service.TestDaemonSocket
	// Each record names its own pane, so no registration displaces another
	// (the registry's legacy rule matches an unknown socket by id, #1033);
	// every connection but elsewhere's comes from %40.
	same := registerSocketPeer(t, h.reg, "/w/same", sock, "%49") // its record moved; it connected from %40
	other := registerSocketPeer(t, h.reg, "/w/other", "/nonexistent-repowire-test/other/default", "%50")
	unknown := registerSocketPeer(t, h.reg, "/w/unknown", "", "%51")
	elsewhere := registerSocketPeer(t, h.reg, "/w/elsewhere", sock, "%41")
	holder := registerSocketPeer(t, h.reg, "/w/holder", sock, "%40")
	if p, _ := h.reg.GetPeer(other); p.TmuxSocket == nil {
		t.Fatal("fixture: the other server's peer lost its socket")
	}
	connFrom := map[proto.PeerID]string{same: "%40", other: "%40", unknown: "%40", elsewhere: "%41", holder: "%40"}
	for id, pane := range connFrom {
		h.transport.Connect(ctx, &service.ConnectionInfo{SessionID: id, PaneID: &pane, ConnectedAt: time.Now()})
	}

	h.endOtherHooksOnPane(holder, proto.PaneOf(sock, "%40"))
	if h.transport.IsConnected(same) {
		t.Fatal("another peer's hook on the same server's %40 was left connected")
	}
	for _, id := range []proto.PeerID{other, unknown, elsewhere, holder} {
		if !h.transport.IsConnected(id) {
			t.Fatalf("%s (connected from %s) was ended", id, connFrom[id])
		}
	}
}

// A new hook that has not connected 30 s after its epoch was minted shows in
// the peer's row (handover_pending_since) and in peers doctor
// (HOOK_HANDOVER_STALLED); once it connects, neither does.
func TestAStalledHandoverShowsInThePeersRowAndDoctor(t *testing.T) {
	s := newPaneConnectHub(t, paneProcs{alive: map[int]bool{901: true}, root: map[int]int{901: 900}})
	mux := http.NewServeMux()
	s.h.Routes(mux)
	id, epoch := s.registerOnPane(t, mux, "")
	row := func() map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/peers", nil))
		var out struct {
			Peers []map[string]any `json:"peers"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		for _, p := range out.Peers {
			if p["peer_id"] == string(id) {
				return p
			}
		}
		t.Fatalf("no row for %s in %s", id, rec.Body.String())
		return nil
	}
	doctor := func() string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/peers/"+string(id)+"/doctor", nil)
		req.SetPathValue("identifier", string(id))
		rec := httptest.NewRecorder()
		s.h.getPeerDoctor(rec, req)
		return rec.Body.String()
	}
	if _, shown := row()["handover_pending_since"]; shown || strings.Contains(doctor(), "HOOK_HANDOVER_STALLED") {
		t.Fatal("a fresh handover is reported as stalled")
	}

	s.h.epochs.mu.Lock()
	minted := s.h.epochs.peers[id].pendingSince.Add(-handoverStallAfter - time.Second)
	s.h.epochs.peers[id].pendingSince = minted
	s.h.epochs.mu.Unlock()
	if got := row()["handover_pending_since"]; got != minted.UTC().Format(time.RFC3339) {
		t.Fatalf("handover_pending_since = %v, want %s", got, minted.UTC().Format(time.RFC3339))
	}
	if !strings.Contains(doctor(), "HOOK_HANDOVER_STALLED") {
		t.Fatalf("peers doctor = %s", doctor())
	}

	resp, conn := s.connect(t, "%40", 901, string(id), hookFields(&epoch))
	if resp["type"] != "connected" {
		t.Fatalf("connect = %v", resp)
	}
	reading(conn)
	if _, shown := row()["handover_pending_since"]; shown || strings.Contains(doctor(), "HOOK_HANDOVER_STALLED") {
		t.Fatal("a completed handover is still reported as stalled")
	}
}

// A socket blip, and a plain offline, are not evidence the hook is gone
// (#1399, rev 3): only its agent's exit, its pane's death or the peer's
// retirement or removal end the hold. So a hook that reconnects first
// without the current epoch (an older one for the peer, or one with none) is
// refused, and the current hook gets its socket back (mutation: lapse the
// hold on offline alone). The teardown leaves a pane-backed peer's status to
// lazy repair, which demotes it only without runtime evidence; the plain
// offline here stands for any other non-terminal one.
func TestASocketBlipKeepsTheHold(t *testing.T) {
	s := newPaneConnectHub(t, paneProcs{alive: map[int]bool{901: true}, root: map[int]int{901: 900}})
	mux := http.NewServeMux()
	s.h.Routes(mux)

	id, current := s.registerOnPane(t, mux, "")
	resp, conn := s.connect(t, "%40", 901, string(id), hookFields(&current))
	if resp["type"] != "connected" || resp["hook_epoch"] != current {
		t.Fatalf("hook = %v", resp)
	}
	_ = conn.Close(websocket.StatusGoingAway, "blip")
	deadline := time.Now().Add(2 * time.Second)
	for s.h.transport.IsConnected(id) {
		if time.Now().After(deadline) {
			t.Fatal("the dropped connection kept the peer's socket")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := s.h.reg.MarkOffline(context.Background(), id, false); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.h.reg.GetPeer(id); p.Status != proto.StatusOffline {
		t.Fatalf("fixture: the peer is %s, not offline", p.Status)
	}

	stale := "an-older-epoch"
	for name, epoch := range map[string]*string{"an older epoch": &stale, "an empty one": presents(""), "none (an older hook)": nil} {
		resp, _ := s.connect(t, "%40", 901, string(id), hookFields(epoch))
		if resp["type"] != "error" || resp["code"] != codeUnprovenTakeover {
			t.Fatalf("a hook presenting %s took the socket in the blip: %v", name, resp)
		}
	}
	resp, back := s.connect(t, "%40", 901, string(id), hookFields(&current))
	if resp["type"] != "connected" || resp["hook_epoch"] != current {
		t.Fatalf("the current hook's reconnect = %v", resp)
	}
	reading(back)
	if !s.h.transport.IsConnected(id) {
		t.Fatal("the current hook is not the peer's socket after the blip")
	}
}

// A pane on another tmux server is refused at registration, and the refusal
// says what to do (#1399): the daemon registers panes only on its own server.
func TestRegistrationFromAnotherServerSaysWhatToDo(t *testing.T) {
	s := newPaneConnectHub(t, paneProcs{alive: map[int]bool{901: true}, root: map[int]int{901: 900}})
	mux := http.NewServeMux()
	s.h.Routes(mux)
	pane, socket, circle := "%40", "/nonexistent-repowire-test/other/default", "1"
	rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{Name: "work", Path: &s.path, PaneID: &pane,
		TmuxSocket: &socket, Backend: proto.AgentClaudeCode, Circle: &circle})
	body := rec.Body.String()
	if rec.Code != http.StatusForbidden || !strings.Contains(body, "foreign_tmux_server") ||
		!strings.Contains(body, "run the agent in the daemon's tmux server, or see #1400") {
		t.Fatalf("registration from another server = %d %s", rec.Code, body)
	}
}

// A pane-backed hook reconnecting with the circle it last knew, stale after
// a rename or no valid circle id (a rex label such as "Client Work" from an
// older hook), lands in its pane's circle from live evidence instead of
// being refused (#1493).
func TestAPaneHookReconnectsIntoItsPanesCircle(t *testing.T) {
	s := newPaneConnectHub(t, paneProcs{alive: map[int]bool{901: true}, root: map[int]int{901: 900}})
	mux := http.NewServeMux()
	s.h.Routes(mux)
	id, epoch := s.registerOnPane(t, mux, "")
	for _, remembered := range []string{"old-name", "Client Work"} {
		fields := hookFields(&epoch)
		fields["circle"] = remembered
		fields["tmux_session"] = remembered + ":old-tab" // the locator it cached
		resp, conn := s.connect(t, "%40", 901, string(id), fields)
		if resp["type"] != "connected" {
			t.Fatalf("reconnect remembering %q = %v", remembered, resp)
		}
		if p, _ := s.h.reg.GetPeer(id); p.Circle != "1" || p.TmuxSession == nil || *p.TmuxSession != "1:work" {
			t.Fatalf("reconnect remembering %q: circle %q, locator %v; want the pane's live ones", remembered, p.Circle, p.TmuxSession)
		}
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}
}
