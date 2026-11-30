package relayserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// TestDrainHandsDaemonsOffWith1012: a connected daemon reads close status
// 1012, the relay reports itself not ready, and new daemons are refused.
func TestDrainHandsDaemonsOffWith1012(t *testing.T) {
	relay := New("")
	server := httptest.NewServer(relay.Handler())
	t.Cleanup(server.Close)
	key := "rw_test-drain-key"
	conn := connectDaemon(t, server.URL, key)
	_ = waitDaemonConn(t, relay, key)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	read := make(chan error, 1)
	go func() {
		var frame map[string]any
		read <- wsjson.Read(ctx, conn, &frame) // a live daemon reads, so answers the close
	}()

	start := time.Now()
	relay.Drain(drainBudget)
	if took := time.Since(start); took > time.Second {
		t.Fatalf("drain of a daemon that answers took %s", took)
	}
	if err := <-read; websocket.CloseStatus(err) != websocket.StatusServiceRestart {
		t.Fatalf("daemon read %v, want close status 1012", err)
	}

	resp, err := http.Get(server.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("/health while draining = %d, want 503", resp.StatusCode)
	}
	_, resp, err = websocket.Dial(ctx, relayWebSocketURL(server.URL, key, "late"), nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("a new daemon during the drain: err %v, status %v", err, resp)
	}
}

// TestADaemonRegisteringDuringTheDrainIsHandedOffToo: an upgrade that passed
// the draining check just before the drain began is closed with 1012, not
// left on the old pod.
func TestADaemonRegisteringDuringTheDrainIsHandedOffToo(t *testing.T) {
	relay := New("")
	relay.mu.Lock()
	relay.draining = true
	relay.mu.Unlock()
	if old, ok := relay.registerConn(&daemonConn{userID: "u", daemonID: "d"}); ok || old != nil {
		t.Fatal("a daemon registered after the drain began")
	}
	if len(relay.connections) != 0 {
		t.Fatal("the drained relay holds a connection")
	}
}

// TestDrainFailsPendingWorkAtOnce: a request waiting on a daemon's answer gets
// daemon_disconnected when the drain starts, not at its deadline.
func TestDrainFailsPendingWorkAtOnce(t *testing.T) {
	relay := New("")
	server := httptest.NewServer(relay.Handler())
	t.Cleanup(server.Close)
	key := "rw_test-drain-pending-key"
	_ = connectDaemon(t, server.URL, key)
	daemon := waitDaemonConn(t, relay, key)
	ch := relay.addPending("req-1", daemon)
	go relay.Drain(drainBudget)
	select {
	case msg := <-ch:
		if msg["type"] != "daemon_disconnected" {
			t.Fatalf("pending got %v", msg)
		}
	case <-time.After(time.Second):
		t.Fatal("pending work was not failed promptly")
	}
}

// TestDrainDoesNotWaitOnASilentDaemon: a peer that never answers the close
// holds the drain no longer than its budget, so shutdown stays bounded.
func TestDrainDoesNotWaitOnASilentDaemon(t *testing.T) {
	relay := New("")
	server := httptest.NewServer(relay.Handler())
	t.Cleanup(server.Close)
	key := "rw_test-drain-silent-key"
	_ = connectDaemon(t, server.URL, key) // never reads, so never answers the close
	_ = waitDaemonConn(t, relay, key)
	start := time.Now()
	relay.Drain(time.Second)
	if took := time.Since(start); took > 1500*time.Millisecond {
		t.Fatalf("drain waited %s on a silent daemon", took)
	}
}

// TestDrainDuringABusyWriteStillSends1012: a daemon whose tunnel is mid-frame
// when the drain starts receives that frame whole, then close status 1012,
// not a bare EOF from a cancelled write.
func TestDrainDuringABusyWriteStillSends1012(t *testing.T) {
	relay := New("")
	server := httptest.NewServer(relay.Handler())
	t.Cleanup(server.Close)
	key := "rw_test-drain-busy-key"
	conn := connectDaemon(t, server.URL, key)
	conn.SetReadLimit(daemonFrameLimit)
	daemon := waitDaemonConn(t, relay, key)

	// A frame larger than the socket buffers, so the write blocks until the
	// daemon reads.
	big := map[string]any{"type": "http_request", "body": strings.Repeat("x", 12<<20)}
	wrote := make(chan error, 1)
	go func() { wrote <- daemon.write(context.Background(), big) }()
	time.Sleep(200 * time.Millisecond)
	drained := make(chan struct{})
	go func() { relay.Drain(drainBudget); close(drained) }()
	time.Sleep(200 * time.Millisecond) // the drain is now waiting on the write

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var frame map[string]any
	if err := wsjson.Read(ctx, conn, &frame); err != nil {
		t.Fatalf("the frame in flight was cut: %v", err)
	}
	if err := wsjson.Read(ctx, conn, &frame); websocket.CloseStatus(err) != websocket.StatusServiceRestart {
		t.Fatalf("after the busy frame the daemon read %v, want close status 1012", err)
	}
	if err := <-wrote; err != nil {
		t.Fatalf("the busy write failed: %v", err)
	}
	<-drained
}

// TestNoNewWorkReachesADrainingDaemon: a tunneled request that starts after
// the drain began fails at once instead of waiting on a closing socket.
func TestNoNewWorkReachesADrainingDaemon(t *testing.T) {
	relay := New("")
	daemon := &daemonConn{userID: "u", daemonID: "d"}
	if _, ok := relay.registerConn(daemon); !ok {
		t.Fatal("register")
	}
	relay.mu.Lock()
	relay.draining = true
	relay.mu.Unlock()
	select {
	case msg := <-relay.addPending("req-late", daemon):
		if msg["type"] != "daemon_disconnected" {
			t.Fatalf("got %v", msg)
		}
	default:
		t.Fatal("new work was queued on a draining daemon")
	}
}
