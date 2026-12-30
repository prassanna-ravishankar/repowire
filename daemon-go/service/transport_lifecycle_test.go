package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/repowire/repowire/daemon-go/proto"
)

// A socket's life is one context: it ends when the socket is replaced or
// disconnected, and every wait and every write on it ends with it (#1365,
// #1364).

// TestAFrameCaughtWritingWhenItsPeerReconnectsGoesToTheReplacement: a write
// blocked on a socket that a reconnect replaces is abandoned at once and the
// frame goes to the replacement, which receipts it (#1365).
func TestAFrameCaughtWritingWhenItsPeerReconnectsGoesToTheReplacement(t *testing.T) {
	tr := NewWebSocketTransport()
	id := proto.PeerID("peer-a")
	first := connectUnreadPeer(t, tr, id) // never reads the payload: the first write wedges
	frame := map[string]any{"type": "notify", "delivery_id": "d-moved", "text": strings.Repeat("a", 12<<20)}
	got := make(chan ackResult, 1)
	go func() {
		receipt, err := tr.SendAndWaitDeliveryAck(context.Background(), id, frame, 2*time.Second)
		got <- ackResult{receipt, err}
	}()
	writeUnderWay(t, first)
	second := connectUnreadPeer(t, tr, id)
	reconnected := time.Now()
	if _, _, err := readWithin(second, 3*time.Second); err != nil {
		t.Fatalf("the frame never reached the replacement: %v", err)
	}
	if err := wsjson.Write(context.Background(), second, map[string]any{"type": "delivery_ack", "delivery_id": "d-moved", "status": "accepted"}); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-got:
		if r.err != nil || r.receipt["status"] != "accepted" {
			t.Fatalf("receipt %v, err = %v", r.receipt, r.err)
		}
		if took := time.Since(reconnected); took > 2*time.Second {
			t.Fatalf("the replacement's receipt came back %v after the reconnect", took)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the send never returned")
	}
}

// TestAReconnectDoesNotWaitForTheSocketItReplaces: Connect ends the old
// socket and closes it without holding up the new one, even when the old
// peer never answers the close (#1364).
func TestAReconnectDoesNotWaitForTheSocketItReplaces(t *testing.T) {
	tr := NewWebSocketTransport()
	id := proto.PeerID("peer-a")
	connectUnreadPeer(t, tr, id) // never reads, so never answers a close
	took := make(chan time.Duration, 1)
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		start := time.Now()
		tr.Connect(context.Background(), &ConnectionInfo{SessionID: id, WS: c})
		took <- time.Since(start)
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
	select {
	case d := <-took:
		if d > time.Second {
			t.Fatalf("Connect took %v: it waited on the socket it replaced", d)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Connect never returned")
	}
}

// TestAFrameCaughtWritingWhenItsSocketEndsIsNotConnectedNotUnavailable: a
// socket that ends mid-write, with no replacement, fails the frame at once as
// not connected (queued, the peer not blamed), never as a socket that would
// not take a write.
func TestAFrameCaughtWritingWhenItsSocketEndsIsNotConnectedNotUnavailable(t *testing.T) {
	tr := NewWebSocketTransport()
	id := proto.PeerID("peer-a")
	first := connectUnreadPeer(t, tr, id)
	ws := tr.current(id).WS
	frame := map[string]any{"type": "notify", "delivery_id": "d-ended", "text": strings.Repeat("a", 12<<20)}
	got := make(chan ackResult, 1)
	go func() {
		receipt, err := tr.SendAndWaitDeliveryAck(context.Background(), id, frame, 2*time.Second)
		got <- ackResult{receipt, err}
	}()
	writeUnderWay(t, first)
	if !tr.Disconnect(context.Background(), id, ws) {
		t.Fatal("Disconnect removed nothing")
	}
	ended := time.Now()
	select {
	case r := <-got:
		// Some of the frame went out before the end: the outcome is unknown.
		if !errors.Is(r.err, ErrNotConnected) || !errors.Is(r.err, ErrReceiptLost) || errors.Is(r.err, ErrTransportUnavailable) {
			t.Fatalf("receipt %v, err = %v", r.receipt, r.err)
		}
		if took := time.Since(ended); took > time.Second {
			t.Fatalf("the send failed %v after its socket ended", took)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the send never returned")
	}
}

// writeUnderWay returns once a frame has started to reach c: its header has
// arrived, and its payload is left unread, so the write stays blocked.
func writeUnderWay(t *testing.T, c *websocket.Conn) {
	t.Helper()
	started := make(chan error, 1)
	go func() {
		_, _, err := c.Reader(context.Background())
		started <- err
	}()
	select {
	case err := <-started:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no frame started to arrive")
	}
}

// TestAReplacementThatNeverReadiesHasOnlyTheHandshakeTimeLeft: a socket
// replaced before its handshake passes on what is left of its handshake
// wait, not a fresh one, so the send stays bounded.
func TestAReplacementThatNeverReadiesHasOnlyTheHandshakeTimeLeft(t *testing.T) {
	tr := NewWebSocketTransport()
	id := proto.PeerID("peer-a")
	connectAckPeerReady(t, tr, id, true, true) // never ready
	got := make(chan ackResult, 1)
	start := time.Now()
	go func() {
		receipt, err := tr.SendAndWaitDeliveryAck(context.Background(), id, map[string]any{"type": "notify", "delivery_id": "d-hs", "text": "hi"}, time.Second)
		got <- ackResult{receipt, err}
	}()
	time.Sleep(700 * time.Millisecond)
	connectAckPeerReady(t, tr, id, true, true) // replaces it, and is never ready either
	select {
	case r := <-got:
		if !errors.Is(r.err, ErrNotConnected) {
			t.Fatalf("receipt %v, err = %v", r.receipt, r.err)
		}
		if took := time.Since(start); took > 1400*time.Millisecond {
			t.Fatalf("the send took %v against a 1s handshake wait", took)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the send never returned")
	}
}

// The re-send carries the very bytes of the first send, so the receiver sees
// one delivery_id and one message_id on both sockets (#1366 dedupes on it).
func TestAReSendCarriesTheSameDeliveryAndMessageID(t *testing.T) {
	tr := NewWebSocketTransport()
	id := proto.PeerID("peer-a")
	first := connectUnreadPeer(t, tr, id)
	frame := map[string]any{"type": "notify", "delivery_id": "d-same", "message_id": "msg-same", "text": "hi"}
	go func() { _, _ = tr.SendAndWaitDeliveryAck(context.Background(), id, frame, 3*time.Second) }()
	_, a, err := readWithin(first, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	go func() { // answer the close that supersedes first
		for {
			if _, _, err := first.Read(context.Background()); err != nil {
				return
			}
		}
	}()
	second := connectUnreadPeer(t, tr, id)
	_, b, err := readWithin(second, 3*time.Second)
	if err != nil {
		t.Fatalf("no re-send: %v", err)
	}
	if string(a) != string(b) || !strings.Contains(string(b), `"delivery_id":"d-same"`) || !strings.Contains(string(b), `"message_id":"msg-same"`) {
		t.Fatalf("first %s, re-send %s", a, b)
	}
}

// TestNothingIsWrittenToASocketWhoseLifeHasEnded: the end is checked before
// the write begins, not only by a cancellation that may come after it.
func TestNothingIsWrittenToASocketWhoseLifeHasEnded(t *testing.T) {
	tr := NewWebSocketTransport()
	id := proto.PeerID("peer-a")
	p := connectAckPeer(t, tr, id, false)
	info := tr.current(id)
	tr.Disconnect(context.Background(), id, info.WS)
	if err := write(context.Background(), info, []byte(`{"type":"notify","text":"late"}`)); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("err = %v", err)
	}
	select {
	case f := <-p.frames:
		t.Fatalf("a frame reached the ended socket: %v", f)
	case <-time.After(200 * time.Millisecond):
	}
}

// TestAReplayWriteEndsWithItsSocket: WriteOn writes only to the socket it
// names while that socket is current, and a write to it under way when a
// reconnect replaces it is abandoned at once, so the replacement's replay
// never waits behind it.
func TestAReplayWriteEndsWithItsSocket(t *testing.T) {
	tr := NewWebSocketTransport()
	id := proto.PeerID("peer-a")
	first := connectUnreadPeer(t, tr, id)
	ws := tr.current(id).WS
	raw := []byte(`{"type":"notify","text":"` + strings.Repeat("a", 12<<20) + `"}`)
	done := make(chan error, 1)
	go func() { done <- tr.WriteOn(context.Background(), id, ws, raw) }()
	writeUnderWay(t, first)
	connectUnreadPeer(t, tr, id) // replaces it
	replaced := time.Now()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNotConnected) {
			t.Fatalf("err = %v", err)
		}
		if took := time.Since(replaced); took > time.Second {
			t.Fatalf("the replay write ended %v after its socket was replaced", took)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the replay write never ended")
	}
	if err := tr.WriteOn(context.Background(), id, ws, []byte(`{}`)); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("a write to the replaced socket: err = %v", err)
	}
}

// TestAFrameWrittenWhoseSocketEndsUnansweredIsAReceiptLost: once a frame
// went through a write, a socket that ends without its ack (and with no
// replacement) leaves the outcome unknown: ErrReceiptLost, still wrapped as
// ErrNotConnected for callers that queue on that. A frame that never left is
// ErrNotConnected alone.
func TestAFrameWrittenWhoseSocketEndsUnansweredIsAReceiptLost(t *testing.T) {
	tr := NewWebSocketTransport()
	id := proto.PeerID("peer-a")
	p := connectAckPeer(t, tr, id, false) // takes frames, never acks
	ws := tr.current(id).WS
	got := make(chan ackResult, 1)
	go func() {
		receipt, err := tr.SendAndWaitDeliveryAck(context.Background(), id, map[string]any{"type": "notify", "delivery_id": "d-lost", "text": "hi"}, 3*time.Second)
		got <- ackResult{receipt, err}
	}()
	p.next(t) // it was taken
	tr.Disconnect(context.Background(), id, ws)
	r := <-got
	if !errors.Is(r.err, ErrReceiptLost) || !errors.Is(r.err, ErrNotConnected) {
		t.Fatalf("receipt %v, err = %v", r.receipt, r.err)
	}

	never := NewWebSocketTransport()
	connectAckPeerReady(t, never, id, false, true) // never ready: nothing is written
	info := never.current(id)
	go func() {
		time.Sleep(100 * time.Millisecond)
		never.Disconnect(context.Background(), id, info.WS)
	}()
	_, err := never.SendAndWaitDeliveryAck(context.Background(), id, map[string]any{"type": "notify", "delivery_id": "d-never", "text": "hi"}, 3*time.Second)
	if !errors.Is(err, ErrNotConnected) || errors.Is(err, ErrReceiptLost) {
		t.Fatalf("a frame that never left: err = %v", err)
	}
}

// A caller that gives up once its frame was written leaves the outcome
// unknown too; one that gives up before that sent nothing. Neither is a lost
// connection, which a caller would queue on.
func TestACallerGivingUpAfterItsFrameWasWrittenLosesTheReceipt(t *testing.T) {
	for name, written := range map[string]bool{"after the write": true, "before the write": false} {
		t.Run(name, func(t *testing.T) {
			tr := NewWebSocketTransport()
			id := proto.PeerID("peer-a")
			p := connectAckPeerReady(t, tr, id, false, !written) // never acks, or is never ready
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			got := make(chan error, 1)
			go func() {
				_, err := tr.SendAndWaitDeliveryAck(ctx, id, map[string]any{"type": "notify", "delivery_id": "d-gone", "text": "hi"}, 5*time.Second)
				got <- err
			}()
			if written {
				p.next(t) // it was taken
			} else {
				time.Sleep(50 * time.Millisecond)
			}
			cancel()
			err := <-got
			if !errors.Is(err, context.Canceled) || errors.Is(err, ErrNotConnected) || errors.Is(err, ErrReceiptLost) != written {
				t.Fatalf("err = %v, want canceled, receipt lost %v", err, written)
			}
		})
	}
}

// A frame its first socket took unanswered may have landed, however the
// re-send on the replacement then fails: the receipt is still lost, beside
// the replacement's own error.
func TestAFailedReSendKeepsTheFirstSocketsLostReceipt(t *testing.T) {
	prev := writeTimeout
	writeTimeout = 400 * time.Millisecond
	t.Cleanup(func() { writeTimeout = prev })
	tr := NewWebSocketTransport()
	id := proto.PeerID("peer-a")
	first := connectUnreadPeer(t, tr, id)
	got := make(chan error, 1)
	go func() {
		_, err := tr.SendAndWaitDeliveryAck(context.Background(), id, map[string]any{"type": "notify", "delivery_id": "d-twice", "text": strings.Repeat("a", 12<<20)}, 3*time.Second)
		got <- err
	}()
	if _, _, err := readWithin(first, 3*time.Second); err != nil { // taken, never acked
		t.Fatal(err)
	}
	connectUnreadPeer(t, tr, id) // never reads: the re-send's write times out
	select {
	case err := <-got:
		if !errors.Is(err, ErrTransportUnavailable) || !errors.Is(err, ErrReceiptLost) {
			t.Fatalf("err = %v, want the write's failure and a lost receipt", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the send never returned")
	}
}

// TestAPongAnswersOnlyThePingsOnItsOwnSocket: a pong from a socket a
// reconnect replaced (still closing) does not answer a ping sent on the
// replacement, and a ping on a socket that ends stops waiting.
func TestAPongAnswersOnlyThePingsOnItsOwnSocket(t *testing.T) {
	tr := NewWebSocketTransport()
	id := proto.PeerID("peer-a")
	connectAckPeer(t, tr, id, false)
	old := tr.current(id).WS
	replacement := connectAckPeer(t, tr, id, false) // its client never pongs
	got := make(chan error, 1)
	go func() {
		_, err := tr.Ping(context.Background(), id, 500*time.Millisecond)
		got <- err
	}()
	if f := replacement.next(t); f["type"] != "ping" { // the ping is on the replacement, waiting
		t.Fatalf("frame = %v", f)
	}
	tr.ResolvePong(id, old, map[string]any{"type": "pong", "pane_alive": false})
	if err := <-got; err == nil || errors.Is(err, ErrNotConnected) {
		t.Fatalf("want the ping to time out unanswered; err = %v", err)
	}

	cur := tr.current(id)
	go func() {
		_, err := tr.Ping(context.Background(), id, 5*time.Second)
		got <- err
	}()
	if f := replacement.next(t); f["type"] != "ping" { // sent, and waiting for its pong
		t.Fatalf("frame = %v", f)
	}
	tr.Disconnect(context.Background(), id, cur.WS)
	select {
	case err := <-got:
		if !errors.Is(err, ErrNotConnected) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a ping on an ended socket kept waiting")
	}
}
