package mobile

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

// A frame carrying one long message (here 200 KB, past the WebSocket
// library's 32 KiB default) reaches the bridge instead of closing its socket
// (#673).
func TestDaemonPeerReadsALongFrame(t *testing.T) {
	long := strings.Repeat("x", 200_000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		var connect map[string]any
		if wsjson.Read(r.Context(), c, &connect) != nil {
			return
		}
		_ = wsjson.Write(r.Context(), c, map[string]any{"type": "connected", "display_name": "telegram", "session_id": "repow-x"})
		_ = wsjson.Write(r.Context(), c, map[string]any{"type": "notify", "text": long})
		<-r.Context().Done()
	}))
	defer srv.Close()

	peer := NewDaemonPeer(srv.URL, "", "telegram", "/telegram", "default")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	got := make(chan int, 1)
	go func() {
		_ = peer.Run(ctx, func(_ context.Context, m map[string]any) error {
			text, _ := m["text"].(string)
			got <- len(text)
			cancel()
			return nil
		})
	}()
	select {
	case n := <-got:
		if n != len(long) {
			t.Fatalf("got %d bytes, want %d", n, len(long))
		}
	case <-ctx.Done():
		t.Fatal("the long frame never arrived (socket closed by the read limit?)")
	}
}
