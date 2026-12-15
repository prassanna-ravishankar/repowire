package hooks

import (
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
// bounded by count and by age. It lives as long as the receiver's process
// (the ws-hook) or thread (the Codex bridge), across its reconnects; a repeat
// that reaches a new process is injected again.
type DeliveryLedger struct {
	mu    sync.Mutex
	max   int
	ttl   time.Duration
	now   func() time.Time
	at    map[string]time.Time
	order []string
}

// NewDeliveryLedger is a ledger with the default bounds.
func NewDeliveryLedger() *DeliveryLedger {
	return newDeliveryLedger(deliveryLedgerMax, deliveryLedgerTTL, time.Now)
}

func newDeliveryLedger(max int, ttl time.Duration, now func() time.Time) *DeliveryLedger {
	return &DeliveryLedger{max: max, ttl: ttl, now: now, at: map[string]time.Time{}}
}

// Seen reports whether id was injected within the ledger's age. An empty id
// (a frame without receipts) is never seen.
func (l *DeliveryLedger) Seen(id string) bool {
	if l == nil || id == "" {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	at, ok := l.at[id]
	return ok && l.now().Sub(at) < l.ttl
}

// Record notes that id was injected. Call it only after the runtime took the
// frame: a refused or failed injection is not recorded, so a repeat retries.
func (l *DeliveryLedger) Record(id string) {
	if l == nil || id == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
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
