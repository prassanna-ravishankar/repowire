package relay

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/repowire/repowire/daemon-go/proto"
)

// TestAFrameTheRelayWouldNotReadIsRefused: it never reaches the socket, and
// the link carries the next frame (#663).
func TestAFrameTheRelayWouldNotReadIsRefused(t *testing.T) {
	session, received := keepalivePeer(t, 0)
	err := session.writeFrame(context.Background(), []byte(`"`+strings.Repeat("a", readLimit)+`"`))
	var tooBig *proto.FrameTooLargeError
	if !errors.As(err, &tooBig) {
		t.Fatalf("err = %v", err)
	}
	if err := session.writeFrame(context.Background(), []byte(`"next"`)); err != nil {
		t.Fatalf("the link died: %v", err)
	}
	select {
	case n := <-received:
		if n != len(`"next"`) {
			t.Fatalf("received %d bytes", n)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the next frame never arrived")
	}
}

// TestAnOversizedMachineRequestIs413: a cross-machine request too large for
// the tunnel answers 413 locally instead of closing it.
func TestAnOversizedMachineRequestIs413(t *testing.T) {
	local := fakeLocal(t, func(w http.ResponseWriter, r *http.Request) {})
	relay, _ := startRelay(t, func(ctx context.Context, c *websocket.Conn) {
		for {
			var frame map[string]any
			if wsjson.Read(ctx, c, &frame) != nil {
				return
			}
		}
	})
	c := NewClient(wsURL(relay.URL), "rw_test", "d1", local.URL)
	c.Start(context.Background())
	t.Cleanup(c.Stop)
	for i := 0; i < 100 && !c.Status().Connected; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	status, _, err := c.MachineRequest(ctx, "other", http.MethodPost, "/remote/notify", []byte(strings.Repeat("a", 13<<20)))
	if err != nil || status != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, err %v", status, err)
	}
	if !c.Status().Connected {
		t.Fatal("the tunnel dropped")
	}
}
