package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// bigFrame is larger than loopback socket buffers, so writing it blocks
// until the peer reads.
var bigFrame = []byte(`"` + strings.Repeat("x", 15<<20) + `"`) // under the 16 MiB frame limit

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

// runKeepalive runs the keepalive until the test ends, and waits for it to
// stop before the test's other cleanups restore what it reads.
func runKeepalive(t *testing.T, session *relaySession, interval time.Duration) chan struct{} {
	return runKeepaliveWith(t, session, interval, session.conn.Ping)
}

func runKeepaliveWith(t *testing.T, session *relaySession, interval time.Duration, ping func(context.Context) error) chan struct{} {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	// The old one-beat pace: look, ping and wait at every interval.
	pace := keepalivePace{interval: interval, check: interval, early: interval, quick: interval, slept: time.Hour}
	go func() { keepalive(ctx, session, pace, ping); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return done
}

// pace sets a session's frame pace before it is used: per session, so no
// other test's relay goroutines can see it.
func pace(session *relaySession, base time.Duration, rate float64) {
	session.pace = framePace{graceBase: base, minRate: rate, maxBuffered: defaultPace.maxBuffered}
}

// TestKeepaliveSparesALinkBusyWritingAFrame: a frame that takes many ping
// intervals to write (a slow uplink) is delivered, and the link stays up.
func TestKeepaliveSparesALinkBusyWritingAFrame(t *testing.T) {
	// 15 MiB at 4 MiB/s: about 4s to drain after Write returns.
	session, received := keepalivePeer(t, 800*time.Millisecond)
	pace(session, 5*time.Second, 4<<20)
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
	session, _ := keepalivePeer(t, -1)
	pace(session, 300*time.Millisecond, 1e12)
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
	session, _ := keepalivePeer(t, -1)
	pace(session, 5*time.Second, 1e12)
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

// TestKeepaliveSendsNoPingWhileDraining: after Write returns, the frame may
// still fill the socket buffer, and a ping control frame blocked there past
// the library's 5s write timeout would close the connection itself. So no
// ping is sent until the drain allowance passes; then pings resume.
func TestKeepaliveSendsNoPingWhileDraining(t *testing.T) {
	session, received := keepalivePeer(t, 0)
	pace(session, 5*time.Second, 1<<20)                       // 1 MiB/s
	frame := []byte(`"` + strings.Repeat("x", 512<<10) + `"`) // about 0.5s to drain
	start := time.Now()
	if err := session.writeFrame(context.Background(), frame); err != nil {
		t.Fatal(err)
	}
	<-received
	var early, pings atomic.Int32
	ping := func(ctx context.Context) error {
		if time.Since(start) < session.pace.atRate(int64(len(frame))) {
			early.Add(1)
		}
		pings.Add(1)
		return session.conn.Ping(ctx)
	}
	runKeepaliveWith(t, session, 20*time.Millisecond, ping)
	time.Sleep(session.pace.atRate(int64(len(frame))) + 300*time.Millisecond)
	if early.Load() != 0 || pings.Load() == 0 {
		t.Fatalf("pings while draining = %d, pings after = %d", early.Load(), pings.Load())
	}
}

// TestSmallFrameKeepsALargeFramesDrainAllowance: a small frame written behind
// a large one extends the allowance; it never replaces it with its own.
func TestSmallFrameKeepsALargeFramesDrainAllowance(t *testing.T) {
	session, received := keepalivePeer(t, 0)
	pace(session, 5*time.Second, 1<<20)
	if err := session.writeFrame(context.Background(), bigFrame); err != nil {
		t.Fatal(err)
	}
	afterLarge := session.drainUntil.Load()
	if err := session.writeFrame(context.Background(), []byte(`"small"`)); err != nil {
		t.Fatal(err)
	}
	<-received
	if got := session.drainUntil.Load(); got < afterLarge {
		t.Fatalf("a small frame shortened the allowance by %s", time.Duration(afterLarge-got))
	}
	if left := time.Until(time.Unix(0, afterLarge)); left < session.pace.atRate(session.pace.maxBuffered)-time.Second {
		t.Fatalf("allowance after the large frame = %s, want about %s", left, session.pace.atRate(session.pace.maxBuffered))
	}
}

// TestDrainAllowanceIsBoundedAfterAWrite: bytes already delivered leave no
// debt. After a write returns, at most maxBuffered can still be waiting, so a
// long history of traffic cannot hold pings off a dead link for long.
func TestDrainAllowanceIsBoundedAfterAWrite(t *testing.T) {
	session, received := keepalivePeer(t, 0)
	pace(session, 5*time.Second, 1<<10) // 1 KiB/s: 15 MiB would be ~4h
	for range 3 {
		if err := session.writeFrame(context.Background(), bigFrame); err != nil {
			t.Fatal(err)
		}
		<-received
	}
	if left := time.Until(time.Unix(0, session.drainUntil.Load())); left > session.pace.atRate(session.pace.maxBuffered) {
		t.Fatalf("drain allowance %s, want at most %s", left, session.pace.atRate(session.pace.maxBuffered))
	}
}

// TestSlowWriteStillReservesItsDrainTime: a write that took longer than its
// size at the minimum rate (a stalled start) may still leave bytes buffered
// when it returns, so the allowance is reserved from the return, not used up
// inside Write, and no ping goes out right after it.
func TestSlowWriteStillReservesItsDrainTime(t *testing.T) {
	session, received := keepalivePeer(t, 800*time.Millisecond)
	pace(session, 5*time.Second, 96<<20)                                                // 15 MiB in about 160ms, while the peer waits 800ms
	reserve := session.pace.atRate(min(int64(len(bigFrame)), session.pace.maxBuffered)) // what may still be buffered
	var writtenAt atomic.Int64
	var early atomic.Int32
	runKeepaliveWith(t, session, 10*time.Millisecond, func(ctx context.Context) error {
		if at := writtenAt.Load(); at != 0 && time.Since(time.Unix(0, at)) < reserve {
			early.Add(1)
		}
		return session.conn.Ping(ctx)
	})
	start := time.Now()
	if err := session.writeFrame(context.Background(), bigFrame); err != nil {
		t.Fatal(err)
	}
	end := time.Now()
	writtenAt.Store(end.UnixNano())
	if took := end.Sub(start); took <= session.pace.atRate(int64(len(bigFrame))) {
		t.Skipf("write took %s, not longer than its rate time; the stall did not happen", took)
	}
	if left := time.Unix(0, session.drainUntil.Load()).Sub(end); left < reserve-time.Millisecond {
		t.Fatalf("allowance left after the write = %s, want %s", left, reserve)
	}
	<-received
	time.Sleep(reserve + 50*time.Millisecond)
	if early.Load() != 0 {
		t.Fatalf("%d pings right after the write returned", early.Load())
	}
}
