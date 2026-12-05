package hub

import (
	"context"
	"errors"
	"fmt"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"
)

func replayFixtureClient(t *testing.T, handler http.HandlerFunc) (*replayTestServer, *websocket.Conn) {
	t.Helper()
	owner := newReplayTestServer(t, handler)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+owner.server.URL[len("http"):], nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.CloseNow() })
	return owner, c
}
func TestReplayFixtureShortReadReportsEOF(t *testing.T) {
	owner, c := replayFixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		_ = wsjson.Write(r.Context(), conn, map[string]any{"type": "notify", "delivery_id": "d-1"})
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out := readReplay(ctx, c, 2, time.Second)
	if out.complete(2) || len(out.ids) != 1 || out.ids[0] != "d-1" || (!errors.Is(out.err, io.EOF) && !errors.Is(out.err, io.ErrUnexpectedEOF)) {
		t.Fatalf("short read not attributed to EOF: %s", out.diagnostic())
	}
	if err := owner.close(); err != nil {
		t.Fatal(err)
	}
}
func TestReplayFixtureQuietRejectsPeerClose(t *testing.T) {
	for _, status := range []websocket.StatusCode{websocket.StatusNormalClosure, websocket.StatusInternalError} {
		t.Run(fmt.Sprint(int(status)), func(t *testing.T) {
			owner, c := replayFixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer conn.CloseNow()
				_ = conn.Close(status, "fixture close")
			})
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			out := readReplay(ctx, c, 0, time.Second)
			if out.complete(0) || out.quiet || out.closeStatus != status {
				t.Fatalf("peer close accepted as quiet: %s", out.diagnostic())
			}
			if err := owner.close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
func TestReplayFixtureQuietAcceptsOnlyOwnDeadline(t *testing.T) {
	owner, c := replayFixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		_ = wsjson.Write(r.Context(), conn, map[string]any{"type": "connected"})
		_, _, _ = conn.Read(r.Context())
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out := readReplay(ctx, c, 0, time.Second)
	if !out.complete(0) || out.parentErr != nil || out.quietErr != context.DeadlineExceeded || !errors.Is(out.err, context.DeadlineExceeded) {
		t.Fatalf("quiet interval not attributed: %s", out.diagnostic())
	}
	if err := owner.close(); err != nil {
		t.Fatal(err)
	}
}
func TestReplayFixtureQuietRejectsParentCancellation(t *testing.T) {
	owner, c := replayFixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		_, _, _ = conn.Read(r.Context())
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out := readReplay(ctx, c, 0, time.Second)
	if out.complete(0) || out.parentErr != context.Canceled {
		t.Fatalf("parent cancellation accepted as quiet: %s", out.diagnostic())
	}
	if err := owner.close(); err != nil {
		t.Fatal(err)
	}
}
func TestReplayFixtureQuietAttributionRejectsCoincidentClose(t *testing.T) {
	for _, err := range []error{io.EOF, websocket.CloseError{Code: websocket.StatusNormalClosure}, websocket.CloseError{Code: websocket.StatusInternalError}} {
		if intendedReplayQuiet(err, context.DeadlineExceeded, nil) {
			t.Fatalf("quiet deadline excused %v", err)
		}
	}
	if intendedReplayQuiet(context.DeadlineExceeded, context.DeadlineExceeded, context.Canceled) {
		t.Fatal("parent cancellation excused")
	}
	if !intendedReplayQuiet(fmt.Errorf("read: %w", context.DeadlineExceeded), context.DeadlineExceeded, nil) {
		t.Fatal("wrapped dedicated deadline rejected")
	}
}
func TestReplayFixtureMalformedDeliveryIDFailsWithoutPanic(t *testing.T) {
	for _, id := range []any{nil, 42, ""} {
		t.Run(fmt.Sprint(id), func(t *testing.T) {
			owner, c := replayFixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer conn.CloseNow()
				_ = wsjson.Write(r.Context(), conn, map[string]any{"type": "notify", "delivery_id": id})
			})
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			out := readReplay(ctx, c, 1, time.Second)
			if out.complete(1) || out.err == nil || len(out.ids) != 0 {
				t.Fatalf("malformed delivery accepted: %s", out.diagnostic())
			}
			if err := owner.close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
func TestReplayFixtureJoinsOwnedHandler(t *testing.T) {
	entered, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	open := func() { once.Do(func() { close(release) }) }
	owner, c := replayFixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		defer close(returned)
		close(entered)
		<-release
	})
	// Register after owner: an assertion failure releases the handler first.
	t.Cleanup(open)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("handler not entered")
	}
	finished := make(chan error, 1)
	go func() { finished <- owner.close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := c.Read(ctx); err == nil {
		t.Fatal("owned socket not closed")
	}
	select {
	case err := <-finished:
		t.Fatalf("helper completed before held handler returned: %v", err)
	default:
	}
	open()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("handler not joined")
	}
	select {
	case <-returned:
	default:
		t.Fatal("handler completion not observed")
	}
}
func TestReplayFixtureFailedDialStillOwnsStartedHandler(t *testing.T) {
	entered := make(chan struct{})
	owner := newReplayTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		http.Error(w, "fixture rejected", http.StatusForbidden)
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+owner.server.URL[len("http"):], nil)
	if c != nil {
		_ = c.CloseNow()
	}
	if err == nil {
		t.Fatal("dial unexpectedly succeeded")
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("failed dial did not enter handler")
	}
	if err := owner.close(); err != nil {
		t.Fatal(err)
	}
	owner.mu.Lock()
	handlers := append([]<-chan struct{}(nil), owner.handlers...)
	owner.mu.Unlock()
	if len(handlers) != 1 {
		t.Fatalf("owned %d handlers", len(handlers))
	}
	select {
	case <-handlers[0]:
	default:
		t.Fatal("failed-dial handler not joined")
	}
}
