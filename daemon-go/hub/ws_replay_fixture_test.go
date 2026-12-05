package hub

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/repowire/repowire/daemon-go/proto"
)

// A read ending early is evidence, not a quiet connection. Capture attribution
// before cancelling either context in cleanup. Never include message bodies.
type replayRead struct {
	ids, frames              []string
	err, parentErr, quietErr error
	closeStatus              websocket.StatusCode
	elapsed                  time.Duration
	quiet                    bool
}

func (r replayRead) complete(want int) bool {
	if want == 0 {
		return len(r.ids) == 0 && r.quiet
	}
	return len(r.ids) == want && r.err == nil
}
func (r replayRead) diagnostic() string {
	return fmt.Sprintf("ids=%v frames=%v err=%v close_status=%v parent=%v quiet=%v elapsed=%v", r.ids, r.frames, r.err, r.closeStatus, r.parentErr, r.quietErr, r.elapsed)
}
func intendedReplayQuiet(err, quietErr, parentErr error) bool {
	return errors.Is(err, context.DeadlineExceeded) && quietErr == context.DeadlineExceeded && parentErr == nil
}
func readReplay(parent context.Context, c *websocket.Conn, want int, quietFor time.Duration) (out replayRead) {
	started := time.Now()
	defer func() { out.elapsed = time.Since(started) }()
	readCtx := parent
	if want == 0 {
		var cancel context.CancelFunc
		readCtx, cancel = context.WithTimeout(parent, quietFor)
		defer cancel()
	}
	for {
		var frame map[string]any
		if err := wsjson.Read(readCtx, c, &frame); err != nil {
			out.err, out.parentErr, out.closeStatus = err, parent.Err(), websocket.CloseStatus(err)
			if want == 0 {
				out.quietErr = readCtx.Err()
				out.quiet = intendedReplayQuiet(err, out.quietErr, out.parentErr)
			}
			return out
		}
		typ, _ := frame["type"].(string)
		out.frames = append(out.frames, typ)
		if typ != string(proto.FrameNotify) {
			continue
		}
		id, ok := frame["delivery_id"].(string)
		if !ok || id == "" {
			out.err = errors.New("notify has missing or malformed delivery_id")
			return out
		}
		out.ids = append(out.ids, id)
		if want == 0 || len(out.ids) == want {
			return out
		}
	}
}

// httptest.Server.Close does not join hijacked WebSocket handlers. Track their
// actual entry/completion and sockets, including handlers reached by a failed
// Dial, and stop admission before taking the final completion snapshot.
type replayTestServer struct {
	server   *httptest.Server
	mu       sync.Mutex
	sockets  map[net.Conn]struct{}
	handlers []<-chan struct{}
	once     sync.Once
	closeErr error
}

func newReplayTestServer(t *testing.T, handler http.Handler) *replayTestServer {
	t.Helper()
	o := &replayTestServer{sockets: make(map[net.Conn]struct{})}
	o.server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		done := make(chan struct{})
		o.mu.Lock()
		o.handlers = append(o.handlers, done)
		o.mu.Unlock()
		defer close(done)
		handler.ServeHTTP(w, r)
	}))
	o.server.Config.ConnState = func(c net.Conn, state http.ConnState) {
		o.mu.Lock()
		defer o.mu.Unlock()
		if state == http.StateNew {
			o.sockets[c] = struct{}{}
		}
		if state == http.StateClosed {
			delete(o.sockets, c)
		}
	}
	o.server.Start()
	t.Cleanup(func() {
		if err := o.close(); err != nil {
			t.Error(err)
		}
	})
	return o
}
func (o *replayTestServer) closeSockets() {
	o.mu.Lock()
	sockets := make([]net.Conn, 0, len(o.sockets))
	for c := range o.sockets {
		sockets = append(sockets, c)
	}
	o.mu.Unlock()
	for _, c := range sockets {
		_ = c.Close()
	}
}
func (o *replayTestServer) close() error {
	o.once.Do(func() {
		joined := make(chan struct{})
		go func() {
			_ = o.server.Listener.Close()
			o.closeSockets()
			o.server.Close()
			o.closeSockets() // includes a socket hijacked while HTTP shutdown ran
			o.mu.Lock()
			handlers := append([]<-chan struct{}(nil), o.handlers...)
			o.mu.Unlock()
			for _, done := range handlers {
				<-done
			}
			close(joined)
		}()
		select {
		case <-joined:
		case <-time.After(5 * time.Second):
			o.closeErr = errors.New("owned replay handler did not finish within teardown deadline")
		}
	})
	return o.closeErr
}

// A reconnect starts only after the prior handler has finished replay/delete.
// This removes a fixture overlap assumption, not #825's unknown early-read cause.
func connectAndCollect(t *testing.T, h *Hub, id proto.PeerID, want int) []string {
	t.Helper()
	owner := newReplayTestServer(t, http.HandlerFunc(h.HandleWS))
	defer func() {
		if err := owner.close(); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+owner.server.URL[len("http"):], nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	path := "/work/app"
	accepting := proto.Provenance{Source: proto.SourceCodexAppServer, Addressable: true}
	if err := wsjson.Write(ctx, c, proto.ConnectFrame{Type: proto.FrameConnect, DisplayName: "app-codex", Circle: "c", Backend: proto.AgentCodex, Role: proto.RoleAgent, Path: &path, PeerID: &id, Provenance: &accepting}); err != nil {
		t.Fatal(err)
	}
	out := readReplay(ctx, c, want, time.Second)
	_ = c.CloseNow()
	cancel()
	if err := owner.close(); err != nil {
		t.Fatalf("%v; %s", err, out.diagnostic())
	}
	if !out.complete(want) {
		t.Fatalf("replay collection incomplete (want %d): %s", want, out.diagnostic())
	}
	return out.ids
}
