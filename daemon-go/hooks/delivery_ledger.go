package hooks

import (
	"context"
	"sync"
	"time"
)

// Delivery is at least once (docs/reference/configuration.md): a frame whose
// receipt was lost with its socket comes again with the same delivery_id, on
// a replacement socket or in a later replay. A receiver that injected the
// first copy acks the repeat as taken instead of injecting it again (#1366).
const (
	// DuplicateDetail is a repeat's ack detail. The status stays "accepted",
	// so a sender that reads only the status sees what it saw before.
	DuplicateDetail = "duplicate"
	// deliveryLedgerMax bounds the ids a receiver keeps: about 200 KiB at
	// most, far above the deliveries a session takes in a day.
	deliveryLedgerMax = 4096
	// deliveryLedgerTTL is the default delivery_queue_ttl_seconds: a queued
	// row older than that is gone from the daemon, so it cannot come again.
	deliveryLedgerTTL = 24 * time.Hour
)

// DeliveryLedger is the delivery_ids one receiver injected, oldest first,
// bounded by count and by age, and the ones it is injecting now. It lives as
// long as the receiver's process (the ws-hook, the Codex bridge), across its
// reconnects and the bridge's threads; a repeat that reaches a new process is
// injected again.
type DeliveryLedger struct {
	mu       sync.Mutex
	max      int
	ttl      time.Duration
	now      func() time.Time
	at       map[string]time.Time
	order    []string
	inflight map[string]chan struct{}
}

// NewDeliveryLedger is a ledger with the default bounds.
func NewDeliveryLedger() *DeliveryLedger {
	return newDeliveryLedger(deliveryLedgerMax, deliveryLedgerTTL, time.Now)
}

func newDeliveryLedger(max int, ttl time.Duration, now func() time.Time) *DeliveryLedger {
	return &DeliveryLedger{max: max, ttl: ttl, now: now, at: map[string]time.Time{}, inflight: map[string]chan struct{}{}}
}

// uniqueID reports whether id carries at least 128 random bits: a trailing
// run of 32 or more hex digits, hyphens aside (a UUID, a remote request's
// id). Only such an id names one delivery; an older daemon's 8-digit ids
// can repeat, and one of those is never taken for a repeat.
func uniqueID(id string) bool {
	run := 0
	for i := len(id) - 1; i >= 0; i-- {
		c := id[i]
		switch {
		case c == '-':
		case '0' <= c && c <= '9', 'a' <= c && c <= 'f', 'A' <= c && c <= 'F':
			run++
		default:
			return run >= 32
		}
	}
	return run >= 32
}

// Begin claims id for one injection. seen is true when id was injected
// already: the caller acks the repeat and injects nothing. Otherwise the
// caller injects and then calls done with whether the runtime took it, so
// only a taken frame is remembered and a failed one is retried. Call done as
// soon as the runtime answers, before writing the receipt: a receipt stuck
// on a dying socket must not hold up a repeat on its replacement. A later
// done(false) never undoes a record, so a deferred one is a safe backstop. A repeat
// that comes while the first is still being injected (a replacement socket,
// a reopened thread) waits for its outcome; err is ctx's if it gives up
// first. An id that is empty or not unique (uniqueID) is never tracked.
func (l *DeliveryLedger) Begin(ctx context.Context, id string) (seen bool, done func(ok bool), err error) {
	if l == nil || !uniqueID(id) {
		return false, func(bool) {}, nil
	}
	for {
		l.mu.Lock()
		if at, ok := l.at[id]; ok && l.now().Sub(at) < l.ttl {
			l.mu.Unlock()
			return true, nil, nil
		}
		wait, busy := l.inflight[id]
		if !busy {
			mine := make(chan struct{})
			l.inflight[id] = mine
			l.mu.Unlock()
			return false, func(ok bool) { l.finish(id, mine, ok) }, nil
		}
		l.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return false, nil, ctx.Err()
		}
	}
}

// finish ends id's injection: remembered if the runtime took it.
func (l *DeliveryLedger) finish(id string, mine chan struct{}, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.inflight[id] == mine {
		delete(l.inflight, id)
		close(mine)
	}
	if !ok {
		return
	}
	now := l.now()
	// order is oldest first, as each id enters it once: drop what is past
	// its age, add id, then drop past the count.
	for len(l.order) > 0 && now.Sub(l.at[l.order[0]]) >= l.ttl {
		delete(l.at, l.order[0])
		l.order = l.order[1:]
	}
	if _, ok := l.at[id]; ok {
		return
	}
	l.at[id] = now
	l.order = append(l.order, id)
	for len(l.order) > l.max {
		delete(l.at, l.order[0])
		l.order = l.order[1:]
	}
}
