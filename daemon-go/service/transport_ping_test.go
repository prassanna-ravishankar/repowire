package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/repowire/repowire/daemon-go/proto"
)

// Two pings to one peer at once (a reconcile sweep and a spawn's readiness
// check) both get their answer: neither takes the other's pong. The client
// answers only once both pings are on the wire, so both wait together.
func TestConcurrentPingsToOnePeerBothGetAPong(t *testing.T) {
	tr := NewWebSocketTransport()
	id := proto.PeerID("repow-1-ping")
	connected := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		tr.Connect(context.Background(), &ConnectionInfo{SessionID: id, WS: c})
		close(connected)
		for {
			var data map[string]any
			if wsjson.Read(context.Background(), c, &data) != nil {
				return
			}
			if data["type"] == "pong" {
				tr.ResolvePong(id, c, data)
			}
		}
	}))
	t.Cleanup(srv.Close)
	ctx := t.Context()
	client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.CloseNow() })
	<-connected
	go func() {
		for pings := 0; pings < 2; {
			var f map[string]any
			if wsjson.Read(ctx, client, &f) != nil {
				return
			}
			if f["type"] == "ping" {
				pings++
			}
		}
		for range 2 {
			_ = wsjson.Write(ctx, client, map[string]any{"type": "pong"})
		}
	}()

	errs := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := tr.Ping(ctx, id, 2*time.Second)
			errs <- err
		}()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatalf("a concurrent ping lost its pong: %v", err)
		}
	}
	tr.mu.RLock()
	left := len(tr.pongs[id])
	tr.mu.RUnlock()
	if left != 0 {
		t.Fatalf("%d ping waiters left behind", left)
	}
}
