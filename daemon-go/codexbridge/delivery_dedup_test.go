package codexbridge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/repowire/repowire/daemon-go/hooks"
)

// dedupID is a delivery id as the daemon mints it: a whole UUID.
const dedupID = "notif-delivery-0f8e2a6b-3c1d-4e5f-9a7b-112233445566"

// appServerCounting answers each turn/start, failing while fail is set, and
// counts the ones it took.
func appServerCounting(t *testing.T, ctx context.Context, fail *atomic.Bool) (*Bridge, *atomic.Int32) {
	t.Helper()
	took := new(atomic.Int32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			var request map[string]any
			if wsjson.Read(ctx, conn, &request) != nil {
				return
			}
			if fail.Load() {
				_ = wsjson.Write(ctx, conn, map[string]any{"id": request["id"], "error": map[string]any{"code": -32000, "message": "busy"}})
				continue
			}
			took.Add(1)
			_ = wsjson.Write(ctx, conn, map[string]any{"id": request["id"], "result": map[string]any{"turnId": "turn-1"}})
		}
	}))
	t.Cleanup(server.Close)
	appConn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	b := &Bridge{ctx: ctx, app: appConn, pending: map[int64]chan rpcReply{}, threads: map[string]*threadPeer{}}
	go b.readApp(appConn)
	return b, took
}

// meshPair is the thread's mesh connection (client) and the daemon's end.
func meshPair(t *testing.T, ctx context.Context) (client, daemon *websocket.Conn) {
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
	daemon = <-accepted
	t.Cleanup(func() { daemon.CloseNow() })
	return client, daemon
}

func ackOn(t *testing.T, ctx context.Context, daemon *websocket.Conn) map[string]any {
	t.Helper()
	var ack map[string]any
	if err := wsjson.Read(ctx, daemon, &ack); err != nil {
		t.Fatal(err)
	}
	return ack
}

// A repeat of a delivery the thread took, on a replacement mesh connection,
// is acked and not started as a second turn (#1366).
func TestTheBridgeInjectsARepeatedDeliveryOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b, took := appServerCounting(t, ctx, new(atomic.Bool))
	p := &threadPeer{bridge: b, id: "thread-1"}
	frame := map[string]any{"type": "notify", "delivery_id": dedupID, "text": "hello"}

	first, firstDaemon := meshPair(t, ctx)
	p.inject(ctx, first, frame)
	if ack := ackOn(t, ctx, firstDaemon); ack["status"] != "accepted" || ack["detail"] == hooks.DuplicateDetail {
		t.Fatalf("first ack = %v", ack)
	}
	second, secondDaemon := meshPair(t, ctx)
	p.inject(ctx, second, frame)
	if ack := ackOn(t, ctx, secondDaemon); ack["status"] != "accepted" || ack["detail"] != hooks.DuplicateDetail || ack["delivery_id"] != dedupID {
		t.Fatalf("repeat ack = %v", ack)
	}
	if got := took.Load(); got != 1 {
		t.Fatalf("App Server took %d turns, want 1", got)
	}
}

// The thread records a delivery the App Server took before writing its
// receipt, so a receipt stuck on a dying socket never holds up a repeat on
// the replacement: while the receipt cannot be written, the id is seen.
func TestTheBridgeRecordsADeliveryBeforeItsReceipt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b, took := appServerCounting(t, ctx, new(atomic.Bool))
	p := &threadPeer{bridge: b, id: "thread-1"}
	conn, daemon := meshPair(t, ctx)
	p.writeMu.Lock() // the receipt cannot be written
	injected := make(chan struct{})
	go func() {
		defer close(injected)
		p.inject(ctx, conn, map[string]any{"type": "notify", "delivery_id": dedupID, "text": "hello"})
	}()
	settled := false
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline) && !settled; time.Sleep(10 * time.Millisecond) {
		now, stop := context.WithCancel(ctx)
		stop() // no waiting on an in-flight injection
		seen, done, _ := b.injected().Begin(now, dedupID)
		if done != nil {
			done(false) // claimed it before the inject did: let it go
		}
		settled = seen && took.Load() == 1
	}
	p.writeMu.Unlock()
	if !settled {
		t.Fatal("the delivery was not recorded while its receipt was blocked")
	}
	<-injected
	if ack := ackOn(t, ctx, daemon); ack["status"] != "accepted" {
		t.Fatalf("ack = %v", ack)
	}
}

// A failed start releases its claim before its receipt: while the receipt
// cannot be written, a repeat is free to retry (#1366 review).
func TestTheBridgeReleasesAFailedClaimBeforeItsReceipt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	fail := new(atomic.Bool)
	fail.Store(true)
	b, _ := appServerCounting(t, ctx, fail)
	for _, frame := range []map[string]any{
		{"type": "notify", "delivery_id": dedupID, "text": "hello"}, // the App Server refuses it
		{"type": "notify", "delivery_id": dedupID},                  // empty
	} {
		p := &threadPeer{bridge: b, id: "thread-1"}
		conn, daemon := meshPair(t, ctx)
		p.writeMu.Lock() // the receipt cannot be written
		injected := make(chan struct{})
		go func() {
			defer close(injected)
			p.inject(ctx, conn, frame)
		}()
		free := false
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline) && !free; time.Sleep(10 * time.Millisecond) {
			now, stop := context.WithCancel(ctx)
			stop()
			seen, done, err := b.injected().Begin(now, dedupID)
			if done != nil {
				done(false)
			}
			// Free: neither seen nor in flight. Before the inject claims it,
			// it is free too, so also wait for the inject to have claimed
			// and settled (its receipt is pending on the lock).
			free = !seen && err == nil && p.controlWrites.Load() > 0
		}
		p.writeMu.Unlock()
		if !free {
			t.Fatalf("frame %v: the failed claim was held while its receipt was blocked", frame)
		}
		<-injected
		if ack := ackOn(t, ctx, daemon); ack["status"] != "failed" {
			t.Fatalf("ack = %v", ack)
		}
	}
}

// A failed start is not recorded: its repeat is started.
func TestTheBridgeRetriesARepeatWhoseStartFailed(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	fail := new(atomic.Bool)
	fail.Store(true)
	b, took := appServerCounting(t, ctx, fail)
	p := &threadPeer{bridge: b, id: "thread-1"}
	frame := map[string]any{"type": "notify", "delivery_id": dedupID, "text": "hello"}
	client, daemon := meshPair(t, ctx)
	p.inject(ctx, client, frame)
	if ack := ackOn(t, ctx, daemon); ack["status"] != "failed" {
		t.Fatalf("first ack = %v", ack)
	}
	fail.Store(false)
	p.inject(ctx, client, frame)
	if ack := ackOn(t, ctx, daemon); ack["status"] != "accepted" || ack["detail"] == hooks.DuplicateDetail {
		t.Fatalf("retry ack = %v", ack)
	}
	if got := took.Load(); got != 1 {
		t.Fatalf("App Server took %d turns, want 1", got)
	}
}

// The ledger is the bridge's, not the thread's: a thread closed and found
// again is a new threadPeer, and a repeat of what the old one took is still
// acked as a duplicate, not started again (#1366 review).
func TestARepeatAfterAThreadIsReopenedIsStillADuplicate(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b, took := appServerCounting(t, ctx, new(atomic.Bool))
	frame := map[string]any{"type": "notify", "delivery_id": dedupID, "text": "hello"}
	before := &threadPeer{bridge: b, id: "thread-1"}
	client, daemon := meshPair(t, ctx)
	before.inject(ctx, client, frame)
	if ack := ackOn(t, ctx, daemon); ack["status"] != "accepted" || ack["detail"] == hooks.DuplicateDetail {
		t.Fatalf("first ack = %v", ack)
	}
	after := &threadPeer{bridge: b, id: "thread-1"} // closed, then found again
	again, againDaemon := meshPair(t, ctx)
	after.inject(ctx, again, frame)
	if ack := ackOn(t, ctx, againDaemon); ack["detail"] != hooks.DuplicateDetail {
		t.Fatalf("repeat after reopen ack = %v", ack)
	}
	if got := took.Load(); got != 1 {
		t.Fatalf("App Server took %d turns, want 1", got)
	}
}
