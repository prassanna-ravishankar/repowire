package relay

import (
	"context"
	"testing"
	"time"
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
	time.Sleep(100 * time.Millisecond) // the write is blocked on the peer
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("write: %v", err)
	}
	if n := <-received; n != len(bigFrame) {
		t.Fatalf("received %d bytes, want %d", n, len(bigFrame))
	}
	if err := session.writeFrame(context.Background(), []byte(`"next"`)); err != nil {
		t.Fatalf("the link died: %v", err)
	}
}
