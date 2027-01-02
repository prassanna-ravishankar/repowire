package hub

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"

	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// A socket a reconnect replaced can still be open while its close handshake
// runs, and its client can still send. A status report from it is stale: it
// must not overwrite what the replacement reports (#1364). Its delivery_ack
// still counts: an ack can beat the close.
func TestAStatusFromASupersededSocketIsIgnored(t *testing.T) {
	s := newMailStack(t)
	oc := s.runtime(t, "oc-opencode", "opencode", "")
	settle(t, s, oc)           // busy, reported on the current socket
	stale := &websocket.Conn{} // any socket that is not oc's current one
	s.h.dispatchConnected(context.Background(), oc.id, stale, []byte(`{"type":"status","status":"online","turn_state":"idle"}`), nil)
	if p, _ := s.h.reg.GetPeer(oc.id); p.Status != proto.StatusBusy || p.TurnState != proto.TurnWorking {
		t.Fatalf("a superseded socket's report applied: %s %s", p.Status, p.TurnState)
	}
}

// A turn-ending report waits for its replay before it applies. If a
// reconnect replaces its socket meanwhile, and the replacement reports busy,
// the old report must not land on top of that when its wait ends.
func TestAStatusHeldInItsReplayWaitIsDroppedIfItsSocketIsReplaced(t *testing.T) {
	s := newMailStack(t)
	ctx := context.Background()
	arm, release, runs := blockReplays(s.h)
	oc := s.runtime(t, "oc-opencode", "opencode", "")
	settle(t, s, oc)
	old := s.h.transport.CurrentConn(oc.id)
	arm()
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock) // a failure below must not leave the replay worker blocked
	done := make(chan struct{})
	go func() {
		s.h.dispatchConnected(ctx, oc.id, old, []byte(`{"type":"status","status":"online","turn_state":"idle"}`), nil)
		close(done)
	}()
	until(t, "the idle report waits on its replay", func() bool { return runs.Load() >= 1 })
	replacement := newReplacementSocket(t)
	s.h.transport.Connect(ctx, &service.ConnectionInfo{SessionID: oc.id, WS: replacement})
	busy, working := proto.StatusBusy, proto.TurnWorking
	if err := s.h.reg.ReportStatus(ctx, oc.id, &busy, &working); err != nil {
		t.Fatal(err)
	}
	unblock()
	<-done
	if p, _ := s.h.reg.GetPeer(oc.id); p.Status != proto.StatusBusy || p.TurnState != proto.TurnWorking {
		t.Fatalf("the superseded socket's report landed after its wait: %s %s", p.Status, p.TurnState)
	}
	// Dropped, it ended no turn, so it asks for no second replay, which would
	// push the busy replacement mail queued for its turn's end.
	<-s.h.requestReplay(oc.id) // one replay after everything before it
	if n := runs.Load(); n != 2 {
		t.Fatalf("%d replays: the dropped report asked for one of its own", n)
	}
}

// newReplacementSocket is the server side of a fresh live socket.
func newReplacementSocket(t *testing.T) *websocket.Conn {
	t.Helper()
	conns := make(chan *websocket.Conn, 1)
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		conns <- c
		<-stop
	}))
	client, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		close(stop)
		client.CloseNow()
		srv.Close()
	})
	return <-conns
}

// A reconnect stamps the peer with its own socket's generation, so a report
// the hub already let through for the old socket is refused where it is
// written, not only where it is checked (#1371).
func TestAReconnectMakesTheRegistryRefuseTheOldSocketsReport(t *testing.T) {
	s := newMailStack(t)
	ctx := context.Background()
	oc := s.runtime(t, "oc-opencode", "opencode", "")
	gen, ok := s.h.transport.ConnectionGeneration(oc.id, s.h.transport.CurrentConn(oc.id))
	if !ok {
		t.Fatal("no generation for the current socket")
	}
	// The old report has passed its check here; the reconnect lands now.
	again := s.connect(t, map[string]any{"peer_id": string(oc.id), "display_name": "oc-opencode", "circle": "1",
		"backend": "opencode", "role": "agent", "path": "/work/oc-opencode"}, nil)
	if again.id != oc.id {
		t.Fatalf("reconnected as %s, want %s", again.id, oc.id)
	}
	busy, working := proto.StatusBusy, proto.TurnWorking
	if err := s.h.reg.ReportStatus(ctx, oc.id, &busy, &working); err != nil {
		t.Fatal(err)
	}
	online, idle := proto.StatusOnline, proto.TurnIdle
	if err := s.h.reg.ReportSocketStatus(ctx, oc.id, gen, &online, &idle); !errors.Is(err, peer.ErrSupersededSocket) {
		t.Fatalf("the old socket's report: err = %v, want ErrSupersededSocket", err)
	}
	if p, _ := s.h.reg.GetPeer(oc.id); p.Status != proto.StatusBusy || p.TurnState != proto.TurnWorking {
		t.Fatalf("the old socket's report landed: %s %s", p.Status, p.TurnState)
	}
}

// The hub passes the generation of the socket a report came from. The
// transport still has that socket here, and the registry already knows a newer
// one, as when a reconnect lands between the hub's check and the write.
func TestTheHubReportsWithTheGenerationOfTheSocket(t *testing.T) {
	s := newMailStack(t)
	oc := s.runtime(t, "oc-opencode", "opencode", "")
	settle(t, s, oc) // busy
	conn := s.h.transport.CurrentConn(oc.id)
	gen, ok := s.h.transport.ConnectionGeneration(oc.id, conn)
	if !ok {
		t.Fatal("no generation for the current socket")
	}
	s.h.reg.SocketAttached(oc.id, gen+1)
	s.h.dispatchConnected(context.Background(), oc.id, conn, []byte(`{"type":"status","status":"online","turn_state":"idle"}`), nil)
	if p, _ := s.h.reg.GetPeer(oc.id); p.Status != proto.StatusBusy || p.TurnState != proto.TurnWorking {
		t.Fatalf("the older socket's report applied: %s %s", p.Status, p.TurnState)
	}
}
