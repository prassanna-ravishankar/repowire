package hub

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// These pin the inbox test stack's contract as it stands (#1192), before
// its connect and teardown are reworked: teardown runs once every client is
// gone, ends every WebSocket handler, and closes the store last.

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
