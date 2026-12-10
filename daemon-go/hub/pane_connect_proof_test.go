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
func (s *paneConnectHub) connect(t *testing.T, pane string, agentPID int, id string) (map[string]any, *websocket.Conn) {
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
