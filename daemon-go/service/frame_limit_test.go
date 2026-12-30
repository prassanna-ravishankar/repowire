package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

// TestTransportRefusesAFrameNoPeerCouldRead: an oversized frame never reaches
// the socket, and the error says so rather than reporting the peer gone.
func TestTransportRefusesAFrameNoPeerCouldRead(t *testing.T) {
	tr := NewWebSocketTransport()
	id := proto.PeerID("peer-a")
	p := connectAckPeer(t, tr, id, true)
	huge := map[string]any{"type": "notify", "delivery_id": "d-huge", "text": strings.Repeat("<", 3<<20)}
	_, err := tr.SendAndWaitDeliveryAck(context.Background(), id, huge, time.Second)
	var tooBig *proto.FrameTooLargeError
	if !errors.As(err, &tooBig) || errors.Is(err, ErrTransportUnavailable) || errors.Is(err, ErrNotConnected) {
		t.Fatalf("err = %v", err)
	}
	// The socket is untouched: the next frame goes through.
	if _, err := tr.SendAndWaitDeliveryAck(context.Background(), id, map[string]any{"type": "notify", "delivery_id": "d-ok", "text": "hi"}, time.Second); err != nil {
		t.Fatal(err)
	}
	if frame := p.next(t); frame["delivery_id"] != "d-ok" {
		t.Fatalf("first frame on the wire = %v", frame["delivery_id"])
	}
}

// TestARefusalOutlivesTheAckDeadline: the size refusal does not depend on
// how fast the frame encodes. An ack timeout shorter than the encode still
// gets the refusal, never the "no ack in time" (nil, nil) (#1362).
func TestARefusalOutlivesTheAckDeadline(t *testing.T) {
	tr := NewWebSocketTransport()
	id := proto.PeerID("peer-a")
	connectAckPeer(t, tr, id, true)
	huge := map[string]any{"type": "notify", "delivery_id": "d-huge", "text": strings.Repeat("<", 3<<20)}
	_, err := tr.SendAndWaitDeliveryAck(context.Background(), id, huge, time.Millisecond)
	var tooBig *proto.FrameTooLargeError
	if !errors.As(err, &tooBig) {
		t.Fatalf("err = %v", err)
	}
}

// connectUnreadPeer connects id on tr through a socket whose client reads
// nothing until the test does, so a large enough write wedges. The server
// side relays the client's delivery_acks to tr, as the hub does.
func connectUnreadPeer(t *testing.T, tr *WebSocketTransport, id proto.PeerID) *websocket.Conn {
	t.Helper()
	prev := tr.current(id)
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		tr.Connect(context.Background(), &ConnectionInfo{SessionID: id, WS: c})
		go func() {
			<-stop
			c.CloseNow()
		}()
		for {
			var data map[string]any
			if wsjson.Read(context.Background(), c, &data) != nil {
				return
			}
			if data["type"] == "delivery_ack" {
				tr.ResolveDeliveryAck(id, data["delivery_id"].(string), data)
			}
		}
	}))
	client, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	client.SetReadLimit(proto.FrameReadLimit)
	t.Cleanup(func() {
		close(stop)
		client.CloseNow()
		srv.Close()
	})
	deadline := time.Now().Add(3 * time.Second)
	for cur := tr.current(id); cur == nil || cur == prev; cur = tr.current(id) {
		if time.Now().After(deadline) {
			t.Fatal("the socket was never registered with the transport")
		}
		time.Sleep(time.Millisecond)
	}
	return client
}

// TestAWriteThatFailsAfterTheAckDeadlineIsNotReportedDelivered: a write that
// wedges past the ack wait and then fails is an unavailable socket, not "no
// ack in time": only a handshake or an ack that never came reads as that
// (#1362).
func TestAWriteThatFailsAfterTheAckDeadlineIsNotReportedDelivered(t *testing.T) {
	prev := writeTimeout
	writeTimeout = 400 * time.Millisecond
	t.Cleanup(func() { writeTimeout = prev })
	tr := NewWebSocketTransport()
	id := proto.PeerID("peer-a")
	connectUnreadPeer(t, tr, id)
	wedge := map[string]any{"type": "notify", "delivery_id": "d-wedge", "text": strings.Repeat("a", 12<<20)}
	receipt, err := tr.SendAndWaitDeliveryAck(context.Background(), id, wedge, 50*time.Millisecond)
	if !errors.Is(err, ErrTransportUnavailable) {
		t.Fatalf("receipt %v, err = %v", receipt, err)
	}
}

// TestASlowWriteStillGetsItsAckWindow: a write held up past the ack timeout
// that then goes through still waits the full window for the peer's receipt,
// so a refusal that follows is reported, not read as delivered (#1362).
func TestASlowWriteStillGetsItsAckWindow(t *testing.T) {
	tr := NewWebSocketTransport()
	id := proto.PeerID("peer-a")
	client := connectUnreadPeer(t, tr, id)
	go func() {
		time.Sleep(800 * time.Millisecond) // the peer is busy; the write waits
		if _, _, err := client.Read(context.Background()); err != nil {
			return
		}
		_ = wsjson.Write(context.Background(), client, map[string]any{"type": "delivery_ack", "delivery_id": "d-slow", "status": "rejected"})
	}()
	slow := map[string]any{"type": "notify", "delivery_id": "d-slow", "text": strings.Repeat("a", 12<<20)}
	receipt, err := tr.SendAndWaitDeliveryAck(context.Background(), id, slow, 500*time.Millisecond)
	if err != nil || receipt["status"] != "rejected" {
		t.Fatalf("receipt %v, err = %v", receipt, err)
	}
}

// TestAReSendThatWaitsStillGetsItsAckWindow: the frame sent again on a
// replacement socket gets a full ack window once that write returns, however
// long the write waited (#1362).
func TestAReSendThatWaitsStillGetsItsAckWindow(t *testing.T) {
	tr := NewWebSocketTransport()
	id := proto.PeerID("peer-a")
	first := connectUnreadPeer(t, tr, id)
	frame := map[string]any{"type": "notify", "delivery_id": "d-resend", "text": strings.Repeat("a", 12<<20)}
	got := make(chan ackResult, 1)
	go func() {
		receipt, err := tr.SendAndWaitDeliveryAck(context.Background(), id, frame, 500*time.Millisecond)
		got <- ackResult{receipt, err}
	}()
	if _, _, err := readWithin(first, 3*time.Second); err != nil { // taken, never acked
		t.Fatal(err)
	}
	go func() { // keep reading, so first answers the close that supersedes it
		for {
			if _, _, err := first.Read(context.Background()); err != nil {
				return
			}
		}
	}()
	second := connectUnreadPeer(t, tr, id) // supersedes first: the frame goes again here
	time.Sleep(800 * time.Millisecond)     // the re-send's write waits past the ack timeout
	if _, _, err := readWithin(second, 3*time.Second); err != nil {
		t.Fatalf("no re-send reached the replacement: %v", err)
	}
	if err := wsjson.Write(context.Background(), second, map[string]any{"type": "delivery_ack", "delivery_id": "d-resend", "status": "rejected"}); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-got:
		if r.err != nil || r.receipt["status"] != "rejected" {
			t.Fatalf("receipt %v, err = %v", r.receipt, r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the send never returned")
	}
}

// TestACancelledReSendIsTheCallersNotTheSockets: a caller that gives up while
// its re-send waits behind a busy socket gets its own cancellation back, not
// a transport failure that would mark a live peer unreachable.
func TestACancelledReSendIsTheCallersNotTheSockets(t *testing.T) {
	tr := NewWebSocketTransport()
	id := proto.PeerID("peer-a")
	first := connectUnreadPeer(t, tr, id)
	frame := map[string]any{"type": "notify", "delivery_id": "d-cancel", "text": strings.Repeat("a", 12<<20)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan ackResult, 1)
	go func() {
		receipt, err := tr.SendAndWaitDeliveryAck(ctx, id, frame, 2*time.Second)
		got <- ackResult{receipt, err}
	}()
	if _, _, err := readWithin(first, 3*time.Second); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			if _, _, err := first.Read(context.Background()); err != nil {
				return
			}
		}
	}()
	connectUnreadPeer(t, tr, id) // never reads: the re-send wedges
	time.Sleep(300 * time.Millisecond)
	cancel()
	select {
	case r := <-got:
		if !errors.Is(r.err, context.Canceled) || errors.Is(r.err, ErrTransportUnavailable) {
			t.Fatalf("receipt %v, err = %v", r.receipt, r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the send never returned")
	}
}

// readWithin reads one message from c, giving up after d.
func readWithin(c *websocket.Conn, d time.Duration) (websocket.MessageType, []byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return c.Read(ctx)
}

// TestNotifyOfAnUnreadableFrameFailsWithoutQueueing: a retry can never
// succeed, so the notify fails visibly (a schedule reports it) and the peer
// is not marked offline.
func TestNotifyOfAnUnreadableFrameFailsWithoutQueueing(t *testing.T) {
	target := peerWith("repow-default-bbbb", "beta", "default", proto.StatusOnline)
	reg := &fakeRegistry{peers: []*proto.Peer{target}}
	f := &fakeTransport{ackErr: &proto.FrameTooLargeError{Size: 20 << 20}}
	q := &fakeQueue{}
	d := NewPeerDelivery(reg, newRouterWithFake(f), f, nil, q)
	_, err := d.Notify(context.Background(), NotifyParams{FromPeer: "alpha", ToPeer: "beta", Text: "x"})
	var tooBig *proto.FrameTooLargeError
	if !errors.As(err, &tooBig) || len(q.enqueued) != 0 || len(reg.offlined) != 0 {
		t.Fatalf("err %v, queued %d, offlined %v", err, len(q.enqueued), reg.offlined)
	}
}

func TestAskDeliveryFailureNamesAnUnreadableFrame(t *testing.T) {
	if got := askDeliveryFailure(&proto.FrameTooLargeError{Size: 1}); got != "frame_too_large" {
		t.Fatalf("got %q", got)
	}
	if got := askDeliveryFailure(errors.New("down")); got != "ask_delivery_failed" {
		t.Fatalf("got %q", got)
	}
}

// TestScheduledFireOfAnUnreadableFrameToAnOfflinePeerIsNotQueued: the size is
// checked before the offline fallback, so the fire fails visibly.
func TestScheduledFireOfAnUnreadableFrameToAnOfflinePeerIsNotQueued(t *testing.T) {
	target := peerWith("repow-default-bbbb", "beta", "default", proto.StatusOffline)
	from := peerWith("repow-default-aaaa", "alpha", "default", proto.StatusOnline)
	reg := &fakeRegistry{peers: []*proto.Peer{from, target}}
	f := &fakeTransport{ackErr: ErrNotConnected}
	q := &fakeQueue{}
	d := NewPeerDelivery(reg, newRouterWithFake(f), f, NewAskTracker(0), q)
	store := newFakeScheduleStore()
	sched, _ := store.CreateSchedule(context.Background(), state.ScheduleEnd{Name: "alpha"}, state.ScheduleEnd{Name: "beta"}, strings.Repeat("<", 3<<20), time.Now().Add(-time.Second), "notify", nil, nil)
	NewScheduler(store, d).fire(context.Background(), sched)
	// Nothing for beta was queued; what was queued is the scheduler's report
	// of the failure to the sender (offline here too), naming the reason.
	for _, row := range q.enqueued {
		if row.PeerID == string(target.PeerID) {
			t.Fatalf("the unreadable fire was queued for beta (%d bytes)", len(row.Text))
		}
	}
	if len(q.enqueued) != 1 || q.enqueued[0].PeerID != string(from.PeerID) || !strings.Contains(q.enqueued[0].Text, "a peer reads at most") {
		t.Fatalf("report to the sender = %+v", q.enqueued)
	}
}

// TestJobAskOfAnUnreadableFrameToABusyPeerFails: a busy recipient would defer
// the ask (and the job would record it delivered); the size check comes
// first, so the dispatch fails with frame_too_large and the ask is closed.
func TestJobAskOfAnUnreadableFrameToABusyPeerFails(t *testing.T) {
	target := peerWith("repow-default-bbbb", "beta", "default", proto.StatusBusy)
	reg := &fakeRegistry{peers: []*proto.Peer{target}}
	f := &fakeTransport{ackFrame: map[string]any{"status": "accepted"}}
	asks := NewAskTracker(0)
	d := NewPeerDelivery(reg, newRouterWithFake(f), f, asks, nil)
	cid, _, err := d.OpenScheduledAsk(context.Background(), "jobs", "beta", strings.Repeat("<", 3<<20), nil, "pull")
	if askDeliveryFailure(err) != "frame_too_large" || cid != "" || f.lastFrame != nil {
		t.Fatalf("cid %q, err %v, frame sent %v", cid, err, f.lastFrame != nil)
	}
	if open := asks.OpenAsks(); len(open) != 0 {
		t.Fatalf("the ask stayed open: %v", open)
	}
}

// TestANotifyWhoseReceiptWasLostIsNotQueuedForAtMostOnce: a caller promising
// at most one dispatch (a cross-machine notify) gets the unknown outcome
// back instead of a queued second copy; any other notify is queued, as a
// frame that met a closed socket always was.
func TestANotifyWhoseReceiptWasLostIsNotQueuedForAtMostOnce(t *testing.T) {
	lost := fmt.Errorf("%w: %w: repow-default-bbbb: socket closed before delivery_ack", ErrNotConnected, ErrReceiptLost)
	for _, once := range []bool{true, false} {
		target := peerWith("repow-default-bbbb", "beta", "default", proto.StatusOnline)
		reg := &fakeRegistry{peers: []*proto.Peer{target}}
		f := &fakeTransport{ackErr: lost}
		q := &fakeQueue{}
		d := NewPeerDelivery(reg, newRouterWithFake(f), f, nil, q)
		_, err := d.Notify(context.Background(), NotifyParams{FromPeer: "alpha", ToPeer: "beta", Text: "x", NoFallbackQueue: once})
		if once && (!errors.Is(err, ErrReceiptLost) || len(q.enqueued) != 0) {
			t.Fatalf("at most once: err %v, queued %d", err, len(q.enqueued))
		}
		if !once && (err != nil || len(q.enqueued) != 1) {
			t.Fatalf("at least once: err %v, queued %d", err, len(q.enqueued))
		}
	}
}
