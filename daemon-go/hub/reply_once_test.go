package hub

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestReplyOnce(t *testing.T) {
	ctx := context.Background()
	var o replyOnce
	var runs atomic.Int32
	ok := func(context.Context) (map[string]any, error) {
		runs.Add(1)
		return map[string]any{"action": "acked"}, nil
	}

	t.Run("no ref always runs", func(t *testing.T) {
		runs.Store(0)
		for range 2 {
			if got, _ := o.do(ctx, "telegram", "", ok); got["duplicate"] != nil {
				t.Fatalf("got %+v", got)
			}
		}
		if runs.Load() != 2 {
			t.Fatalf("runs = %d", runs.Load())
		}
	})

	t.Run("a failed attempt is not remembered", func(t *testing.T) {
		boom := errors.New("boom")
		if _, err := o.do(ctx, "telegram", "7", func(context.Context) (map[string]any, error) { return nil, boom }); err != boom {
			t.Fatalf("err = %v", err)
		}
		runs.Store(0)
		if got, err := o.do(ctx, "telegram", "7", ok); err != nil || got["duplicate"] != nil || runs.Load() != 1 {
			t.Fatalf("retry after a failure = %+v, %v (runs %d)", got, err, runs.Load())
		}
	})

	t.Run("surfaces do not share refs", func(t *testing.T) {
		runs.Store(0)
		_, _ = o.do(ctx, "slack", "7", ok)
		if runs.Load() != 1 {
			t.Fatalf("slack:7 was taken for telegram:7")
		}
	})

	t.Run("a concurrent retry waits for the first and gets its outcome", func(t *testing.T) {
		release := make(chan struct{})
		started := make(chan struct{})
		runs.Store(0)
		slow := func(ctx context.Context) (map[string]any, error) {
			runs.Add(1)
			close(started)
			<-release
			return map[string]any{"action": "acked"}, ctx.Err()
		}
		callerCtx, hangUp := context.WithCancel(ctx)
		var wg sync.WaitGroup
		var first map[string]any
		var firstErr error
		wg.Add(1)
		go func() { defer wg.Done(); first, firstErr = o.do(callerCtx, "telegram", "8", slow) }()
		<-started
		hangUp() // the first caller times out; its reply still runs to the end
		var second map[string]any
		secondDone := make(chan struct{})
		go func() { defer close(secondDone); second, _ = o.do(ctx, "telegram", "8", slow) }()
		select {
		case <-secondDone:
			t.Fatal("the retry returned while the first attempt was still running")
		case <-time.After(50 * time.Millisecond):
		}
		close(release)
		wg.Wait()
		<-secondDone
		if firstErr != nil || first["duplicate"] != nil {
			t.Fatalf("first = %+v, %v (the hang-up must not fail the reply)", first, firstErr)
		}
		if second["action"] != "acked" || second["duplicate"] != true || runs.Load() != 1 {
			t.Fatalf("second = %+v (runs %d)", second, runs.Load())
		}
	})

	t.Run("forgotten after the TTL", func(t *testing.T) {
		_, _ = o.do(ctx, "telegram", "8", ok) // remembered (or already, from above)
		o.mu.Lock()
		o.entries[replyKey{"telegram", "8"}].at = time.Now().Add(-replyOnceTTL - time.Second)
		o.mu.Unlock()
		runs.Store(0)
		if got, _ := o.do(ctx, "telegram", "8", ok); got["duplicate"] != nil || runs.Load() != 1 {
			t.Fatalf("after the TTL = %+v", got)
		}
	})
}

func TestReplyOncePanicIsAFailedAttempt(t *testing.T) {
	var o replyOnce
	func() {
		defer func() { _ = recover() }()
		_, _ = o.do(context.Background(), "telegram", "9", func(context.Context) (map[string]any, error) { panic("boom") })
	}()
	done := make(chan map[string]any, 1)
	go func() {
		got, _ := o.do(context.Background(), "telegram", "9", func(context.Context) (map[string]any, error) {
			return map[string]any{"action": "acked"}, nil
		})
		done <- got
	}()
	select {
	case got := <-done:
		if got["duplicate"] != nil {
			t.Fatalf("after a panic the retry ran as a duplicate: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a panicked attempt wedged its ref")
	}
}
