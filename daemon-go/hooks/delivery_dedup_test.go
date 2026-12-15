package hooks

import (
	"context"
	"encoding/json"
	"fmt"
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

// uid is a delivery id as the daemon mints it: a whole UUID.
func uid(n int) string {
	return fmt.Sprintf("notif-delivery-%08x-0000-4000-8000-%012x", n, n)
}

// take begins and ends one injection of id that the runtime took.
func take(t *testing.T, l *DeliveryLedger, id string) {
	t.Helper()
	seen, done, err := l.Begin(context.Background(), id)
	if err != nil || seen {
		t.Fatalf("begin %s: seen %v, err %v", id, seen, err)
	}
	done(true)
}

func seen(l *DeliveryLedger, id string) bool {
	s, done, _ := l.Begin(context.Background(), id)
	if !s && done != nil {
		done(false)
	}
	return s
}

func TestTheDeliveryLedgerIsBoundedByCountAndAge(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newDeliveryLedger(3, time.Hour, func() time.Time { return now })
	if seen(l, "") || seen(nil, uid(1)) {
		t.Fatal("an empty id or a nil ledger saw a delivery")
	}
	for _, n := range []int{1, 2, 3} {
		take(t, l, uid(n))
	}
	if !seen(l, uid(1)) || !seen(l, uid(3)) || len(l.order) != 3 {
		t.Fatalf("ledger = %v", l.order)
	}
	take(t, l, uid(4)) // over the count: the oldest goes
	if seen(l, uid(1)) || !seen(l, uid(2)) || !seen(l, uid(4)) {
		t.Fatalf("after a fourth, ledger = %v", l.order)
	}
	now = now.Add(time.Hour) // every entry now at its age
	if seen(l, uid(2)) || seen(l, uid(4)) {
		t.Fatal("an entry past its age was seen")
	}
	take(t, l, uid(5)) // drops the expired on the way in
	if len(l.order) != 1 || !seen(l, uid(5)) {
		t.Fatalf("after expiry, ledger = %v", l.order)
	}
}

// Only an id with 128 random bits names one delivery: an older daemon's
// 8-digit ids can repeat, so they are never taken for a repeat.
func TestOnlyAUniqueDeliveryIDIsTracked(t *testing.T) {
	l := NewDeliveryLedger()
	for _, id := range []string{"notif-delivery-abcd1234", "ask-delivery-0badf00d", "qd-0123456789ab", "d-1"} {
		take(t, l, id)
		if seen(l, id) {
			t.Fatalf("%s was taken for a repeat", id)
		}
	}
	for _, id := range []string{uid(7), "ask-delivery-" + "0f8e2a6b-3c1d-4e5f-9a7b-112233445566", "notif-1797000000-" + strings.Repeat("ab", 16), "qd-" + strings.Repeat("0a", 16)} {
		take(t, l, id)
		if !seen(l, id) {
			t.Fatalf("%s was not remembered", id)
		}
	}
}

// A repeat that comes while the first copy is being injected waits for its
// outcome: taken, it is a repeat; failed, the repeat injects. A repeat that
// gives up waiting injects nothing.
func TestARepeatWaitsForTheFirstCopysInjection(t *testing.T) {
	l := NewDeliveryLedger()
	for _, ok := range []bool{true, false} {
		id := uid(map[bool]int{true: 10, false: 11}[ok])
		_, done, _ := l.Begin(context.Background(), id)
		got := make(chan bool, 1)
		go func() {
			s, again, err := l.Begin(context.Background(), id)
			if err == nil && !s {
				again(true)
			}
			got <- s
		}()
		select {
		case <-got:
			t.Fatal("the repeat did not wait for the first copy")
		case <-time.After(100 * time.Millisecond):
		}
		done(ok)
		if s := <-got; s != ok {
			t.Fatalf("first taken=%v: repeat seen=%v", ok, s)
		}
	}
	// A deferred done(false) after done(true) does not undo the record.
	_, done, _ := l.Begin(context.Background(), uid(13))
	done(true)
	done(false)
	if !seen(l, uid(13)) {
		t.Fatal("a second done undid the first")
	}
	id := uid(12)
	_, done, _ = l.Begin(context.Background(), id)
	defer done(false)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if s, _, err := l.Begin(ctx, id); s || err == nil {
		t.Fatalf("a repeat that gave up: seen %v, err %v", s, err)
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
	handleMessage(ctx, first, ledger, notifyFrame(uid(1)), proto.Pane{}, "", proto.CircleBoundarySession, 0)
	if ack := readAck(t, ctx, firstPeer); ack["status"] != "accepted" || ack["detail"] == DuplicateDetail {
		t.Fatalf("first ack = %v", ack)
	}
	second, secondPeer := meshPair(t, ctx) // the replacement socket
	handleMessage(ctx, second, ledger, notifyFrame(uid(1)), proto.Pane{}, "", proto.CircleBoundarySession, 0)
	if ack := readAck(t, ctx, secondPeer); ack["status"] != "accepted" || ack["detail"] != DuplicateDetail || ack["delivery_id"] != uid(1) {
		t.Fatalf("repeat ack = %v", ack)
	}
	// Another delivery still goes in.
	handleMessage(ctx, second, ledger, notifyFrame(uid(2)), proto.Pane{}, "", proto.CircleBoundarySession, 0)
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
	handleMessage(ctx, client, ledger, notifyFrame(uid(1)), proto.Pane{}, "", proto.CircleBoundarySession, 0)
	if ack := readAck(t, ctx, peer); ack["status"] != "failed" {
		t.Fatalf("first ack = %v", ack)
	}
	socket, taken := inboxServer(t)
	t.Setenv(claudeMessagingSocketEnv, "uds:"+socket)
	handleMessage(ctx, client, ledger, notifyFrame(uid(1)), proto.Pane{}, "", proto.CircleBoundarySession, 0)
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
