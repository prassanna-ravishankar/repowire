package hub

import (
	"context"
	"sync"
	"time"
)

// replyOnceTTL is how long a surface's reply is remembered by its own message
// ref. A surface retries within seconds (Telegram redelivers an update its
// handler failed), so minutes are plenty.
const replyOnceTTL = 10 * time.Minute

// replyOnce makes an inbox reply idempotent by the surface's own message ref
// (#725). A surface whose /inbox/reply call timed out after the daemon acted
// retries the same human message; the retry must get the first outcome back,
// not answer again or, with the ask now closed, go out as a new ask. A retry
// that arrives while the first is still running waits for it.
//
// Memory only: a daemon restart between the attempt and its retry forgets the
// ref, and the retry is then handled as before.
type replyOnce struct {
	mu      sync.Mutex
	entries map[replyKey]*replyEntry
}

type replyKey struct{ surface, ref string }

type replyEntry struct {
	done   chan struct{}
	result map[string]any
	ok     bool // false: the first attempt failed, so a retry runs anew
	at     time.Time
}

// do runs fn once per (surface, ref) within the TTL and returns the first
// successful result to every later call, with duplicate set. An empty ref
// (a surface that sends none) always runs fn, with the caller's ctx.
func (o *replyOnce) do(ctx context.Context, surface, ref string, fn func(context.Context) (map[string]any, error)) (map[string]any, error) {
	if ref == "" {
		return fn(ctx)
	}
	// The first attempt runs to the end even if its caller hangs up: the
	// caller's timeout is exactly when its retry needs this outcome.
	runCtx := context.WithoutCancel(ctx)
	key := replyKey{surface, ref}
	for {
		o.mu.Lock()
		now := time.Now()
		if o.entries == nil {
			o.entries = map[replyKey]*replyEntry{}
		}
		for k, e := range o.entries {
			if !e.at.IsZero() && now.Sub(e.at) > replyOnceTTL {
				delete(o.entries, k)
			}
		}
		e, seen := o.entries[key]
		if !seen {
			e = &replyEntry{done: make(chan struct{})}
			o.entries[key] = e
			o.mu.Unlock()
			return o.run(runCtx, key, e, fn)
		}
		o.mu.Unlock()
		select {
		case <-e.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if !e.ok {
			continue // the first attempt failed and was forgotten: try again
		}
		dup := make(map[string]any, len(e.result)+1)
		for k, v := range e.result {
			dup[k] = v
		}
		dup["duplicate"] = true
		return dup, nil
	}
}

// run is the first attempt. It completes its entry in a defer, so a panic
// (which net/http recovers) counts as a failed attempt: forgotten, and its
// waiters retry, instead of a ref that waits forever.
func (o *replyOnce) run(ctx context.Context, key replyKey, e *replyEntry, fn func(context.Context) (map[string]any, error)) (result map[string]any, err error) {
	completed := false
	defer func() {
		o.mu.Lock()
		e.result, e.ok, e.at = result, completed && err == nil, time.Now()
		if !e.ok {
			delete(o.entries, key)
		}
		close(e.done)
		o.mu.Unlock()
	}()
	result, err = fn(ctx)
	completed = true
	return result, err
}
