package relay

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// TestACancelledWriteLeavesTheLinkUp: a request or stream whose context is
// already cancelled (the app closed an SSE stream, a deadline passed) must
// not take the whole relay connection down with it. coder/websocket closes
// the connection when a write's context ends during the write, and an
// already-done context fires at once.
func TestACancelledWriteLeavesTheLinkUp(t *testing.T) {
	session, received := keepalivePeer(t, 0)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for i := range 40 {
		_ = session.write(cancelled, map[string]any{"type": "http_stream_end", "request_id": i})
	}
	if err := session.writeFrame(context.Background(), []byte(`"still up"`)); err != nil {
		t.Fatalf("the link died after cancelled writes: %v", err)
	}
	select {
	case <-received:
	case <-time.After(3 * time.Second):
		t.Fatal("the next frame never arrived")
	}
}

// TestAWriteCancelledMidFlightFinishesItsFrame: a request cancelled while its
// frame is on the wire neither closes the link nor cuts the frame short.
func TestAWriteCancelledMidFlightFinishesItsFrame(t *testing.T) {
	session, received := keepalivePeer(t, 500*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- session.writeFrame(ctx, bigFrame) }()
	waitWriting(t, session) // the frame is on the wire, blocked on the peer
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("write: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the write never finished")
	}
	select {
	case n := <-received:
		if n != len(bigFrame) {
			t.Fatalf("received %d bytes, want %d", n, len(bigFrame))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the frame never arrived")
	}
	if err := session.writeFrame(context.Background(), []byte(`"next"`)); err != nil {
		t.Fatalf("the link died: %v", err)
	}
}

// TestStopEndsAWriteThePeerStoppedReading: with a frame stalled on a relay
// that no longer reads, and the reader queued behind it answering a ping,
// Stop still returns: it closes the socket itself.
func TestStopEndsAWriteThePeerStoppedReading(t *testing.T) {
	local := fakeLocal(t, func(w http.ResponseWriter, r *http.Request) {})
	sendPing := make(chan struct{})
	relay, _ := startRelay(t, func(ctx context.Context, c *websocket.Conn) {
		<-sendPing
		_ = wsjson.Write(ctx, c, map[string]any{"type": "ping"})
		<-ctx.Done() // never reads again
	})
	c := NewClient(wsURL(relay.URL), "rw_test", "d1", local.URL)
	c.Start(context.Background())
	var session *relaySession
	for i := 0; session == nil && i < 100; i++ {
		time.Sleep(20 * time.Millisecond)
		c.mu.Lock()
		session = c.session
		c.mu.Unlock()
	}
	if session == nil {
		t.Fatal("never connected")
	}
	go func() { _ = session.writeFrame(context.Background(), bigFrame) }()
	waitWriting(t, session) // the frame fills the socket buffers
	close(sendPing)
	time.Sleep(200 * time.Millisecond) // the reader queues behind the writer
	stopped := make(chan struct{})
	go func() { c.Stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop hung behind a stalled write")
	}
}

// waitWriting waits until session has a frame on the wire.
func waitWriting(t *testing.T, session *relaySession) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for session.writingSince.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no write started")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
