package hooks

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/repowire/repowire/daemon-go/proto"
)

func TestTheDeliveryLedgerIsBoundedByCountAndAge(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newDeliveryLedger(3, time.Hour, func() time.Time { return now })
	if l.Seen("") || (*DeliveryLedger)(nil).Seen("d1") {
		t.Fatal("an empty id or a nil ledger saw a delivery")
	}
	l.Record("")
	for _, id := range []string{"d1", "d2", "d3"} {
		l.Record(id)
	}
	if !l.Seen("d1") || !l.Seen("d3") || len(l.order) != 3 {
		t.Fatalf("ledger = %v", l.order)
	}
	l.Record("d4") // over the count: the oldest goes
	if l.Seen("d1") || !l.Seen("d2") || !l.Seen("d4") {
		t.Fatalf("after a fourth, ledger = %v", l.order)
	}
	l.Record("d2") // already there: no second entry, its age kept
	if len(l.order) != 3 {
		t.Fatalf("a repeat Record grew the ledger: %v", l.order)
	}
	now = now.Add(time.Hour) // every entry now at its age
	if l.Seen("d2") || l.Seen("d4") {
		t.Fatal("an entry past its age was seen")
	}
	l.Record("d5") // drops the expired on the way in
	if len(l.order) != 1 || !l.Seen("d5") {
		t.Fatalf("after expiry, ledger = %v", l.order)
	}
}

// inboxServer is a Claude inbox socket that counts the messages it took.
func inboxServer(t *testing.T) (socket string, taken *atomic.Int32) {
	t.Helper()
	socket = filepath.Join(shortDir(t), "claude.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	taken = new(atomic.Int32)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				var message map[string]any
				if json.NewDecoder(conn).Decode(&message) == nil && message["type"] == "user" {
					taken.Add(1)
				}
			}()
		}
	}()
	return socket, taken
}

// meshPair is a ws-hook's connection (client) and the daemon's end (peer).
func meshPair(t *testing.T, ctx context.Context) (client, peer *websocket.Conn) {
	t.Helper()
	accepted := make(chan *websocket.Conn, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if conn, err := websocket.Accept(w, r, nil); err == nil {
			accepted <- conn
		}
	}))
	t.Cleanup(server.Close)
	client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.CloseNow() })
	peer = <-accepted
	t.Cleanup(func() { peer.CloseNow() })
	return client, peer
}

func readAck(t *testing.T, ctx context.Context, peer *websocket.Conn) map[string]any {
	t.Helper()
	var ack map[string]any
	if err := wsjson.Read(ctx, peer, &ack); err != nil {
		t.Fatal(err)
	}
	return ack
}

func notifyFrame(id string) map[string]any {
	return map[string]any{"type": "notify", "delivery_id": id, "from_peer": "a", "to_peer": "b", "text": "hello"}
}

// A repeat of a delivery_id the hook injected, on a replacement connection
// as the transport's re-send sends it, is acked and not injected (#1366).
func TestTheWSHookInjectsARepeatedDeliveryOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	socket, taken := inboxServer(t)
	t.Setenv("REPOWIRE_BACKEND", "claude-code")
	t.Setenv(claudeMessagingSocketEnv, "uds:"+socket)
	t.Setenv(claudeMessagingTokenEnv, "")
	ledger := NewDeliveryLedger()

	first, firstPeer := meshPair(t, ctx)
	handleMessage(ctx, first, ledger, notifyFrame("d-1"), proto.Pane{}, "", proto.CircleBoundarySession, 0)
	if ack := readAck(t, ctx, firstPeer); ack["status"] != "accepted" || ack["detail"] == DuplicateDetail {
		t.Fatalf("first ack = %v", ack)
	}
	second, secondPeer := meshPair(t, ctx) // the replacement socket
	handleMessage(ctx, second, ledger, notifyFrame("d-1"), proto.Pane{}, "", proto.CircleBoundarySession, 0)
	if ack := readAck(t, ctx, secondPeer); ack["status"] != "accepted" || ack["detail"] != DuplicateDetail || ack["delivery_id"] != "d-1" {
		t.Fatalf("repeat ack = %v", ack)
	}
	// Another delivery still goes in.
	handleMessage(ctx, second, ledger, notifyFrame("d-2"), proto.Pane{}, "", proto.CircleBoundarySession, 0)
	if ack := readAck(t, ctx, secondPeer); ack["detail"] == DuplicateDetail {
		t.Fatalf("a new delivery read as a repeat: %v", ack)
	}
	waitTaken(t, taken, 2)
}

// A failed injection is not recorded: its repeat is injected.
func TestTheWSHookRetriesARepeatWhoseInjectionFailed(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	t.Setenv("REPOWIRE_BACKEND", "claude-code")
	t.Setenv(claudeMessagingTokenEnv, "")
	t.Setenv(claudeMessagingSocketEnv, "uds:"+filepath.Join(shortDir(t), "nobody.sock"))
	ledger := NewDeliveryLedger()
	client, peer := meshPair(t, ctx)
	handleMessage(ctx, client, ledger, notifyFrame("d-1"), proto.Pane{}, "", proto.CircleBoundarySession, 0)
	if ack := readAck(t, ctx, peer); ack["status"] != "failed" {
		t.Fatalf("first ack = %v", ack)
	}
	socket, taken := inboxServer(t)
	t.Setenv(claudeMessagingSocketEnv, "uds:"+socket)
	handleMessage(ctx, client, ledger, notifyFrame("d-1"), proto.Pane{}, "", proto.CircleBoundarySession, 0)
	if ack := readAck(t, ctx, peer); ack["status"] != "accepted" || ack["detail"] == DuplicateDetail {
		t.Fatalf("retry ack = %v", ack)
	}
	waitTaken(t, taken, 1)
}

// shortDir keeps a socket path under the platform's limit (104 bytes on
// macOS), which a long test name's TempDir can pass.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "rwib")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func waitTaken(t *testing.T, taken *atomic.Int32, want int32) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for taken.Load() < want && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // and no more arrive
	if got := taken.Load(); got != want {
		t.Fatalf("inbox took %d messages, want %d", got, want)
	}
}
