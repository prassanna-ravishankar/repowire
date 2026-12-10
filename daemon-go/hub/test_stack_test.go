package hub

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// The inbox test stack's teardown contract (#1192): it closes every client
// socket it dialled, waits a bounded time for each WebSocket handler, and
// closes the store last.

// TestStackTeardownEndsHandlersThenClosesTheStore: a stack torn down with
// clients connected and mail just delivered ends with no handler running
// and the store closed.
func TestStackTeardownEndsHandlersThenClosesTheStore(t *testing.T) {
	var s *inboxStack
	var alpha *wsClient
	t.Run("stack", func(t *testing.T) {
		s = newMailStack(t)
		alpha = s.agent(t, "alpha")
		beta := s.agent(t, "beta")
		sent := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(beta.id), "to": "alpha-claude-code", "message": "hello"})
		mid := firstRecipient(t, sent)["message_id"]
		alpha.waitFrame(func(f map[string]any) bool { return f["message_id"] == mid })
	})
	done := make(chan struct{})
	go func() { s.h.wsHandlers.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("a WebSocket handler is still running after teardown")
	}
	if _, err := s.store.InboxIndex(context.Background()); err == nil {
		t.Fatal("the store is still open after teardown")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, _, err := alpha.conn.Read(ctx); err == nil {
		t.Fatal("a client socket is still open after teardown")
	}
}

// TestStackTeardownClosesASocketThatNeverConnected is #1192's failure: a
// socket dialled whose handshake never completes (there, a connect that
// failed under load) leaves its handler waiting for the connect frame. The
// stack owns the socket from dial on, so teardown closes it and returns
// promptly instead of waiting on that handler until the package times out.
func TestStackTeardownClosesASocketThatNeverConnected(t *testing.T) {
	var s *inboxStack
	start := time.Now()
	t.Run("stack", func(t *testing.T) {
		s = newInboxStack(t)
		s.dial(t, context.Background(), "silent")
	})
	if took := time.Since(start); took > stackHandlerWait/2 {
		t.Fatalf("teardown took %s with a silent socket open", took)
	}
	done := make(chan struct{})
	go func() { s.h.wsHandlers.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the silent socket's handler is still running after teardown")
	}
}

// errorRecorder keeps what a teardown step reported.
type errorRecorder struct{ msgs []string }

func (r *errorRecorder) Errorf(format string, args ...any) {
	r.msgs = append(r.msgs, fmt.Sprintf(format, args...))
}

// TestStackHandlerWaitIsBoundedAndNamesTheSockets: a handler that never
// returns fails the wait at its bound, naming the stack's sockets, rather
// than hanging the package (#1192).
func TestStackHandlerWaitIsBoundedAndNamesTheSockets(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.agent(t, "alpha")
	s.h.wsHandlers.Add(1) // a handler that never returns
	defer s.h.wsHandlers.Done()
	var r errorRecorder
	start := time.Now()
	s.waitHandlers(&r, 50*time.Millisecond)
	if took := time.Since(start); took > time.Second {
		t.Fatalf("the wait took %s past a 50ms bound", took)
	}
	if len(r.msgs) != 1 || !strings.Contains(r.msgs[0], "alpha") || !strings.Contains(r.msgs[0], string(alpha.id)) {
		t.Fatalf("reported %q", r.msgs)
	}
}
