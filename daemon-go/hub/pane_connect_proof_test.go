package hub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// These pin today's pane-backed connect (#1200) before the agent-in-pane
// check is added: a live pane is required, nothing yet checks that the
// claimed agent still runs in it, and the newest socket for an id wins.

// paneProcs is the process table a pane-backed connect is judged against:
// which pids are alive and which pane root each sits under.
type paneProcs struct {
	alive map[int]bool
	root  map[int]int
}

func (p paneProcs) Args(int) ([]string, bool) { return nil, false }
func (p paneProcs) Alive(pid int) bool        { return p.alive[pid] }
func (p paneProcs) InTree(pid, root int) bool { return p.root[pid] == root }
func (p paneProcs) Terminate(int) error       { return nil }

// paneConnectHub serves /ws with one live pane %40 (root pid 900, in path)
// and the given process table.
type paneConnectHub struct {
	h    *Hub
	srv  *httptest.Server
	path string
}

func newPaneConnectHub(t *testing.T, procs paneProcs) *paneConnectHub {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	path := t.TempDir()
	transport := service.NewWebSocketTransport()
	reg, err := peer.NewRegistry(context.Background(), memStore{}, procs, transport)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHubWithTransport(reg, transport, "")
	tmux := &fakeTmux{evidence: map[string]*service.TmuxPaneEvidence{
		"%40": {PaneID: "%40", SessionName: "1", TmuxSession: "1:work", CurrentPath: path, PanePID: "900"}}}
	h.WithSpawn(service.NewSpawnService(tmux, service.NewFileOwnership("test-host", tmux.Probe), nil, nil), reg, nil, "test-host", proto.CircleBoundarySession)
	h.spawn.proc = procs
	srv := httptest.NewServer(http.HandlerFunc(h.HandleWS))
	t.Cleanup(srv.Close)
	return &paneConnectHub{h: h, srv: srv, path: path}
}

func (p paneProcs) PIDAlive(pid int) bool { return p.alive[pid] }

// connect sends a ws-hook connect frame for pane, claiming id when given, and
// returns the daemon's reply and the socket.
func (s *paneConnectHub) connect(t *testing.T, pane string, agentPID int, id string, extra ...map[string]any) (map[string]any, *websocket.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(s.srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	frame := map[string]any{"type": "connect", "display_name": "work-claude-code", "circle": "1",
		"backend": "claude-code", "path": s.path, "pane_id": pane, "hook_version": proto.CurrentHookVersion}
	if agentPID > 0 {
		frame["agent_pid"] = agentPID
	}
	if id != "" {
		frame["peer_id"] = id
	}
	for _, fields := range extra {
		for k, v := range fields {
			frame[k] = v
		}
	}
	if err := wsjson.Write(ctx, conn, frame); err != nil {
		t.Fatal(err)
	}
	var resp map[string]any
	if err := wsjson.Read(ctx, conn, &resp); err != nil {
		t.Fatal(err)
	}
	return resp, conn
}

func TestPaneConnectWithItsAgentInThePaneConnects(t *testing.T) {
	s := newPaneConnectHub(t, paneProcs{alive: map[int]bool{901: true}, root: map[int]int{901: 900}})
	if resp, _ := s.connect(t, "%40", 901, ""); resp["type"] != "connected" {
		t.Fatalf("connect = %v", resp)
	}
}

func TestPaneConnectToADeadPaneIsRefused(t *testing.T) {
	s := newPaneConnectHub(t, paneProcs{alive: map[int]bool{901: true}, root: map[int]int{901: 900}})
	resp, _ := s.connect(t, "%41", 901, "")
	if resp["type"] != "error" || !strings.Contains(resp["error"].(string), "pane_not_live") {
		t.Fatalf("connect to a dead pane = %v", resp)
	}
}

// Today a hook whose agent is gone still connects while its pane lives
// (#1200). Shadow mode keeps this; enforcement turns it into a refusal.
func TestPaneConnectWhoseAgentIsGoneConnectsToday(t *testing.T) {
	s := newPaneConnectHub(t, paneProcs{alive: map[int]bool{}, root: map[int]int{}})
	if resp, _ := s.connect(t, "%40", 901, ""); resp["type"] != "connected" {
		t.Fatalf("connect = %v", resp)
	}
}

// The newest socket claiming an id takes it, and the older one is closed.
func TestASecondHookClaimingTheIdSupersedesTheFirst(t *testing.T) {
	s := newPaneConnectHub(t, paneProcs{alive: map[int]bool{901: true}, root: map[int]int{901: 900}})
	first, old := s.connect(t, "%40", 901, "")
	id, _ := first["session_id"].(string)
	// The first hook keeps reading, as a real one does, so it answers the
	// close handshake of its supersession.
	ended := make(chan error, 1)
	go func() {
		for {
			var frame map[string]any
			if err := wsjson.Read(context.Background(), old, &frame); err != nil {
				ended <- err
				return
			}
		}
	}()
	second, _ := s.connect(t, "%40", 901, id)
	if second["type"] != "connected" || second["session_id"] != id {
		t.Fatalf("second connect = %v; want %s", second, id)
	}
	select {
	case err := <-ended:
		if websocket.CloseStatus(err) != websocket.StatusNormalClosure {
			t.Fatalf("the first socket ended with %v; want a normal close (superseded)", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the first socket is still open after a second hook took its id")
	}
}

// paneClaimEvents are the journaled pane_claim_rejected events.
func paneClaimEvents(h *Hub) []map[string]any {
	var out []map[string]any
	for _, e := range h.reg.GetEvents() {
		if e["type"] == "pane_claim_rejected" {
			out = append(out, e)
		}
	}
	return out
}

// In shadow mode (#1200) a hook whose agent is not in its pane still
// connects, and the would-be refusal is journaled and counted for doctor.
func TestShadowModeJournalsAWouldBeRefusal(t *testing.T) {
	s := newPaneConnectHub(t, paneProcs{alive: map[int]bool{}, root: map[int]int{}})
	if resp, _ := s.connect(t, "%40", 901, ""); resp["type"] != "connected" {
		t.Fatalf("connect = %v", resp)
	}
	rec := httptest.NewRecorder()
	s.h.health(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if body := rec.Body.String(); !strings.Contains(body, `"hook_proof":{"mode":"shadow","would_refuse":1}`) {
		t.Fatalf("health = %s", body)
	}
	events := paneClaimEvents(s.h)
	if len(events) != 1 || events[0]["reason"] != codeAgentNotInPane || events[0]["outcome"] != "shadow_would_refuse" || events[0]["pane_id"] != "%40" {
		t.Fatalf("events = %v", events)
	}
}

// An agent running in its pane leaves no trace.
func TestAnAgentInItsPaneIsNotCounted(t *testing.T) {
	s := newPaneConnectHub(t, paneProcs{alive: map[int]bool{901: true}, root: map[int]int{901: 900}})
	s.connect(t, "%40", 901, "")
	if got := s.h.paneProofHealth(); got["would_refuse"] != int64(0) || len(paneClaimEvents(s.h)) != 0 {
		t.Fatalf("hook_proof = %v, events %v", got, paneClaimEvents(s.h))
	}
}

// A hook with no agent pid can prove nothing: it never takes the socket a
// live hook holds, even in shadow mode.
func TestAHookWithoutAnAgentPIDNeverTakesALiveSocket(t *testing.T) {
	s := newPaneConnectHub(t, paneProcs{alive: map[int]bool{901: true}, root: map[int]int{901: 900}})
	first, _ := s.connect(t, "%40", 901, "")
	id, _ := first["session_id"].(string)
	resp, _ := s.connect(t, "%40", 0, id)
	if resp["type"] != "error" || resp["code"] != codeUnprovenTakeover || resp["final"] != true {
		t.Fatalf("pid-less takeover = %v", resp)
	}
	if !s.h.transport.IsConnected(proto.PeerID(id)) {
		t.Fatal("the live hook lost its socket")
	}
	if _, refused := s.h.hookRefusal(proto.PeerID(id)); refused {
		t.Fatal("a peer whose live hook kept its socket is reported refused")
	}
}

// With no live hook holding the id, a pid-less hook connects (one release
// of warning before it is refused outright).
func TestAHookWithoutAnAgentPIDConnectsUnheld(t *testing.T) {
	s := newPaneConnectHub(t, paneProcs{alive: map[int]bool{}, root: map[int]int{}})
	if resp, _ := s.connect(t, "%40", 0, ""); resp["type"] != "connected" {
		t.Fatalf("connect = %v", resp)
	}
}

// Enforced, a hook whose agent is gone is refused with a final error, and its
// peer goes offline with the reason that peers doctor reports.
func TestEnforcedRefusalLeavesThePeerOfflineWithAReason(t *testing.T) {
	procs := paneProcs{alive: map[int]bool{901: true}, root: map[int]int{901: 900}}
	s := newPaneConnectHub(t, procs)
	first, old := s.connect(t, "%40", 901, "")
	id := proto.PeerID(first["session_id"].(string))
	_ = old.Close(websocket.StatusNormalClosure, "agent exited")
	deadline := time.Now().Add(2 * time.Second)
	for s.h.transport.IsConnected(id) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	delete(procs.alive, 901)
	paneProofEnforced = true
	t.Cleanup(func() { paneProofEnforced = false })
	resp, _ := s.connect(t, "%40", 901, string(id))
	if resp["type"] != "error" || resp["code"] != codeAgentNotInPane || resp["final"] != true {
		t.Fatalf("connect = %v", resp)
	}
	if p, _ := s.h.reg.GetPeer(id); p == nil || p.Status != proto.StatusOffline {
		t.Fatalf("peer after refusal = %+v", p)
	}
	if r, ok := s.h.hookRefusal(id); !ok || r.Code != codeAgentNotInPane {
		t.Fatalf("refusal = %+v %v", r, ok)
	}
	if events := paneClaimEvents(s.h); len(events) != 1 || events[0]["outcome"] != "connect_refused" {
		t.Fatalf("events = %v", events)
	}
	req := httptest.NewRequest(http.MethodGet, "/peers/"+string(id)+"/doctor", nil)
	req.SetPathValue("identifier", string(id))
	rec := httptest.NewRecorder()
	s.h.getPeerDoctor(rec, req)
	if body := rec.Body.String(); !strings.Contains(body, "HOOK_REFUSED") || !strings.Contains(body, codeAgentNotInPane) {
		t.Fatalf("peers doctor = %s", body)
	}
}

// The live symptom of #1231: a peer whose hook named its tmux server is
// rehooked, and the new hook (spawned from the daemon, with no $TMUX, by a
// build before the fix) connects without a socket. The peer keeps its socket.
func TestAfterARehookThePeerKeepsItsSocket(t *testing.T) {
	s := newPaneConnectHub(t, paneProcs{alive: map[int]bool{901: true}, root: map[int]int{901: 900}})
	resp, conn := s.connect(t, "%40", 901, "", map[string]any{"tmux_socket": "/srv/live"})
	id, _ := resp["session_id"].(string)
	if resp["type"] != "connected" || id == "" {
		t.Fatalf("connect = %v", resp)
	}
	_ = conn.Close(websocket.StatusNormalClosure, "rehook")
	if again, _ := s.connect(t, "%40", 901, id); again["type"] != "connected" || again["session_id"] != id {
		t.Fatalf("rehooked connect = %v", again)
	}
	p, ok := s.h.reg.GetPeer(proto.PeerID(id))
	if !ok || p.TmuxSocket == nil || *p.TmuxSocket != proto.CanonicalSocket("/srv/live") {
		t.Fatalf("after the rehook the peer's socket is %v", p.TmuxSocket)
	}
}
