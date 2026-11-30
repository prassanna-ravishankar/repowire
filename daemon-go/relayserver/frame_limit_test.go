package relayserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket/wsjson"
)

// waitDaemonConn is the relay's connection for key's daemon.
func waitDaemonConn(t *testing.T, s *Server, key string) *daemonConn {
	t.Helper()
	owner, ok := s.tokens.validate(key)
	if !ok {
		t.Fatal("test key not valid")
	}
	for range 200 {
		if conn := s.anyDaemon(owner.UserID); conn != nil {
			return conn
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("daemon never registered")
	return nil
}

// TestOversizedRequestIs413AndTheTunnelStaysUp: a request whose frame would
// exceed what the daemon reads is refused at the relay (#663), and the next
// request still goes through the same daemon connection.
func TestOversizedRequestIs413AndTheTunnelStaysUp(t *testing.T) {
	server := httptest.NewServer(New("").Handler())
	t.Cleanup(server.Close)
	key := "rw_test-frame-limit-key"
	conn := connectDaemon(t, server.URL, key)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for {
			var request map[string]any
			if wsjson.Read(ctx, conn, &request) != nil {
				return
			}
			_ = wsjson.Write(ctx, conn, map[string]any{
				"type": "http_response", "request_id": request["request_id"], "status": 200,
				"headers": map[string]string{"Content-Type": "application/json"},
				"body":    base64.StdEncoding.EncodeToString([]byte(`{"ok":true}`)),
			})
		}
	}()
	post := func(size int) int {
		resp, err := http.DefaultClient.Do(cookieRequest(t, http.MethodPost, server.URL+"/notify", key, bytes.NewReader(bytes.Repeat([]byte("a"), size))))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	for _, size := range []int{13 << 20, daemonFrameLimit + 1} { // over once encoded; over before encoding
		if got := post(size); got != http.StatusRequestEntityTooLarge {
			t.Fatalf("%d-byte body: status %d, want 413", size, got)
		}
	}
	if got := post(1 << 10); got != http.StatusOK {
		t.Fatalf("the tunnel did not carry the next request: status %d", got)
	}
}

// TestACancelledCallerNeverClosesTheDaemonSocket: a caller that left (the
// phone closed a request) has its frame dropped; the shared socket stays up
// (#686 on the relay side).
func TestACancelledCallerNeverClosesTheDaemonSocket(t *testing.T) {
	server := New("")
	srv := httptest.NewServer(server.Handler())
	t.Cleanup(srv.Close)
	key := "rw_test-cancelled-writer-key"
	conn := connectDaemon(t, srv.URL, key)
	daemon := waitDaemonConn(t, server, key)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for range 40 {
		if err := daemon.write(cancelled, map[string]any{"type": "http_stream_cancel", "request_id": "x"}); err == nil {
			t.Fatal("a frame for a cancelled caller was sent")
		}
	}
	ctx, done := context.WithTimeout(context.Background(), 3*time.Second)
	defer done()
	go func() { _ = daemon.write(ctx, map[string]any{"type": "http_stream_cancel", "request_id": "next"}) }()
	var frame map[string]any
	if err := wsjson.Read(ctx, conn, &frame); err != nil || frame["request_id"] != "next" {
		t.Fatalf("the daemon socket died: %v %v", frame, err)
	}
}

func TestDaemonConnRefusesAFrameItWouldNotRead(t *testing.T) {
	server := New("")
	srv := httptest.NewServer(server.Handler())
	t.Cleanup(srv.Close)
	key := "rw_test-frame-refuse-key"
	_ = connectDaemon(t, srv.URL, key)
	daemon := waitDaemonConn(t, server, key)
	err := daemon.write(context.Background(), map[string]any{"body": strings.Repeat("a", daemonFrameLimit)})
	if !errors.Is(err, errFrameTooLarge) {
		t.Fatalf("err = %v", err)
	}
}
