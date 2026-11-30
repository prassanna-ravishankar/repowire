package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// bigFrame is larger than loopback socket buffers, so writing it blocks
// until the peer reads.
var bigFrame = []byte(`"` + strings.Repeat("x", 24<<20) + `"`)

// keepalivePeer dials a relay stand-in that waits readAfter before reading
// (forever when negative) and returns the daemon's session and what the
// stand-in received.
func keepalivePeer(t *testing.T, readAfter time.Duration) (*relaySession, chan int) {
	t.Helper()
	received := make(chan int, 4)
	stop := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		conn.SetReadLimit(-1)
		if readAfter < 0 {
			<-stop
			return
		}
		time.Sleep(readAfter)
		for {
			_, data, err := conn.Read(context.Background())
			if err != nil {
				return
			}
			received <- len(data)
		}
	}))
	t.Cleanup(func() { close(stop); server.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	// The daemon's read loop: pongs are processed only while reading.
	go func() {
		for {
			if _, _, err := conn.Read(context.Background()); err != nil {
				return
			}
		}
	}()
	return newRelaySession(conn), received
}

func runKeepalive(t *testing.T, session *relaySession, interval time.Duration) chan struct{} {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan struct{})
	go func() { keepalive(ctx, session, interval); close(done) }()
	return done
}

func shrinkWriteGrace(t *testing.T, base time.Duration, rate float64) {
	oldBase, oldRate := writeGraceBase, minFrameRate
	writeGraceBase, minFrameRate = base, rate
	t.Cleanup(func() { writeGraceBase, minFrameRate = oldBase, oldRate })
}

// TestKeepaliveSparesALinkBusyWritingAFrame: a frame that takes many ping
// intervals to write (a slow uplink) is delivered, and the link stays up.
func TestKeepaliveSparesALinkBusyWritingAFrame(t *testing.T) {
	// 24 MiB at 4 MiB/s: about 6s to drain after Write returns.
	shrinkWriteGrace(t, 5*time.Second, 4<<20)
	session, received := keepalivePeer(t, 800*time.Millisecond)
	done := runKeepalive(t, session, 50*time.Millisecond)

	if err := session.writeFrame(context.Background(), bigFrame); err != nil {
		t.Fatalf("write: %v", err)
	}
	select {
	case n := <-received:
		if n != len(bigFrame) {
			t.Fatalf("received %d bytes, want %d", n, len(bigFrame))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("frame not received")
	}
	time.Sleep(200 * time.Millisecond) // a few beats with the peer reading again
	select {
	case <-done:
		t.Fatal("keepalive closed a live link")
	default:
	}
}

// TestKeepaliveClosesAStalledWrite: a write past its grace is a dead link.
func TestKeepaliveClosesAStalledWrite(t *testing.T) {
	shrinkWriteGrace(t, 300*time.Millisecond, 1e12)
	session, _ := keepalivePeer(t, -1)
	done := runKeepalive(t, session, 50*time.Millisecond)

	errc := make(chan error, 1)
	go func() { errc <- session.writeFrame(context.Background(), bigFrame) }()
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("a stalled write succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a stalled write was never closed")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("keepalive did not stop")
	}
}

// TestKeepaliveClosesASilentLink: with nothing being written, an unanswered
// ping still closes the link.
func TestKeepaliveClosesASilentLink(t *testing.T) {
	session, _ := keepalivePeer(t, -1)
	done := runKeepalive(t, session, 50*time.Millisecond)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("keepalive kept a silent link")
	}
}

// TestKeepaliveClosesALinkSilentAfterAFrameDrained: once the last frame has
// had time to drain at the minimum rate, an unanswered ping closes the link.
func TestKeepaliveClosesALinkSilentAfterAFrameDrained(t *testing.T) {
	shrinkWriteGrace(t, 5*time.Second, 1e12)
	session, _ := keepalivePeer(t, -1)
	if err := session.writeFrame(context.Background(), []byte(`"small"`)); err != nil {
		t.Fatal(err)
	}
	done := runKeepalive(t, session, 50*time.Millisecond)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("keepalive kept a silent link after its last frame drained")
	}
}
