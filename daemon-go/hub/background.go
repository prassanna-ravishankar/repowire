package hub

import (
	"context"
	"sync"
)

// background tracks the hub's goroutines that outlive the connection or
// request that started them and still write to the store: the per-peer
// replay workers, the waits for a replayed frame's receipt, and a spawn's
// connect-time seed (#1099). close cancels their context and joins them, so
// the store can close after it; once closed, start refuses new work. The
// zero value is ready to use.
type background struct {
	mu     sync.Mutex
	closed bool
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// start runs f on a tracked goroutine with the background context, and
// reports false, running nothing, once close has begun.
func (b *background) start(f func(ctx context.Context)) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return false
	}
	if b.ctx == nil {
		b.ctx, b.cancel = context.WithCancel(context.Background())
	}
	ctx := b.ctx
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		f(ctx)
	}()
	return true
}

// close cancels the background context and waits for every started
// goroutine. Idempotent.
func (b *background) close() {
	b.mu.Lock()
	b.closed = true
	if b.cancel != nil {
		b.cancel()
	}
	b.mu.Unlock()
	b.wg.Wait()
}

// CloseBackground stops the hub's background store writers and waits for
// them. Call it after the server stops and before the store closes: a
// replay cut short keeps its rows for the next start.
func (h *Hub) CloseBackground() { h.bg.close() }
