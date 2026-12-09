package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/repowire/repowire/daemon-go/state"
)

// Durable asks (#718). The tracker is the source of truth while the daemon
// runs; the asks table mirrors its open asks so a restart (every rollout
// switch) puts them back instead of dropping them silently.
//
// Two writes keep the mirror:
//   - write-through: a mutating tracker call marks the tracker changed, and
//     its unlock hands a snapshot of the open asks to the persister, which
//     writes only the rows that changed and deletes the ones that closed;
//   - a full replace at graceful shutdown (Flush), so a switch is covered
//     even if a mutation was never marked.
//
// Persisting never fails or blocks an ask operation beyond the write itself:
// a failed write is logged, and the next change retries the difference.

// AskStore is the persistence an AskTracker writes through.
type AskStore interface {
	OpenAskRows(ctx context.Context) ([]state.AskRow, error)
	WriteAskRows(ctx context.Context, rows []state.AskRow, gone []string, replace bool) error
}

// askRecord is an Ask as the asks table stores it: every exported field,
// plus the two unexported ones a restored ask needs.
type askRecord struct {
	Ask
	Issued             int    `json:"issued"`
	RegisteredDelivery string `json:"registered_delivery"`
	// PendingReply is read, never written: the reply a record from before
	// #999 stashed for redelivery by the removed ACP broker. Nothing can
	// deliver it now, so decodeAsk says it is dropped.
	PendingReply *string `json:"PendingReply,omitempty"`
}

const askPersistTimeout = 5 * time.Second

func encodeAsk(ask *Ask) (string, error) {
	raw, err := json.Marshal(askRecord{Ask: *ask, Issued: ask.issued, RegisteredDelivery: ask.registeredDelivery})
	return string(raw), err
}

func decodeAsk(row state.AskRow) (*Ask, error) {
	var rec askRecord
	if err := json.Unmarshal([]byte(row.Record), &rec); err != nil {
		return nil, err
	}
	if rec.CorrelationID != row.CorrelationID {
		return nil, fmt.Errorf("record names %q", rec.CorrelationID)
	}
	ask := rec.Ask
	if rec.PendingReply != nil {
		log.Printf("asks: %s held a reply stashed for redelivery by the removed ACP broker; it is dropped and the ask stays open", rec.CorrelationID)
	}
	if ask.Closed {
		return nil, fmt.Errorf("record is closed (%s)", ask.CloseReason)
	}
	if isBlockingQuestion(ask.Question) {
		return nil, fmt.Errorf("a blocking question's waiter did not survive the restart")
	}
	ask.issued = rec.Issued
	ask.registeredDelivery = rec.RegisteredDelivery
	if ask.registeredDelivery == "" {
		ask.registeredDelivery = "push"
	}
	// No waiter outlives the process, so the ask goes back to the delivery it
	// was opened with (see WaitForResolution).
	ask.ReplyDelivery = ask.registeredDelivery
	ask.done = make(chan struct{})
	return &ask, nil
}

// askPersister writes the tracker's snapshots on one writer goroutine, so an
// ask operation never waits on the database: unlock offers the newest
// snapshot and returns, and the writer writes only what changed since its last
// write. Snapshots are numbered under t.mu; an older one offered late is
// dropped. The writer is woken by a channel, never on a timer.
type askPersister struct {
	store AskStore

	mu      sync.Mutex
	nextSeq uint64
	next    map[string]string // newest snapshot not yet written; nil when none

	writeMu sync.Mutex
	written map[string]string // cid -> record last written

	wake    chan struct{}
	stop    chan struct{}
	stopped chan struct{}
}

func newAskPersister(store AskStore, written map[string]string) *askPersister {
	p := &askPersister{store: store, written: written, wake: make(chan struct{}, 1), stop: make(chan struct{}), stopped: make(chan struct{})}
	go p.run()
	return p
}

// offer hands the writer snapshot seq; a newer one already offered wins.
func (p *askPersister) offer(seq uint64, open map[string]string) {
	p.mu.Lock()
	if seq > p.nextSeq {
		p.nextSeq, p.next = seq, open
	}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *askPersister) run() {
	defer close(p.stopped)
	for {
		select {
		case <-p.wake:
			p.drain()
		case <-p.stop:
			return
		}
	}
}

// drain writes the pending snapshot, if any.
func (p *askPersister) drain() {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	p.mu.Lock()
	open := p.next
	p.next = nil
	p.mu.Unlock()
	if open == nil {
		return
	}
	var rows []state.AskRow
	for cid, record := range open {
		if p.written[cid] != record {
			rows = append(rows, state.AskRow{CorrelationID: cid, Record: record})
		}
	}
	var gone []string
	for cid := range p.written {
		if _, ok := open[cid]; !ok {
			gone = append(gone, cid)
		}
	}
	if len(rows) == 0 && len(gone) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), askPersistTimeout)
	defer cancel()
	if err := p.store.WriteAskRows(ctx, rows, gone, false); err != nil {
		// Keep written as it was: the next change writes the difference again.
		log.Printf("asks: persisting %d changed and %d closed asks failed: %v", len(rows), len(gone), err)
		return
	}
	p.written = open
}

// close stops the writer after any write in progress; offers after it are
// not written.
func (p *askPersister) close() {
	select {
	case <-p.stop:
	default:
		close(p.stop)
	}
	<-p.stopped
}

// openRecordsLocked encodes every open ask. Caller holds t.mu.
func (t *AskTracker) openRecordsLocked() map[string]string {
	open := make(map[string]string, len(t.asks))
	for cid, ask := range t.asks {
		// A blocking question (a tool permission, a /query) is answered by a waiter inside the daemon within a minute,
		// or by its default answer; neither outlives the process, so it is
		// not kept.
		if ask.Closed || ask.evicted || isBlockingQuestion(ask.Question) {
			continue
		}
		record, err := encodeAsk(ask)
		if err != nil {
			log.Printf("asks: %s cannot be persisted: %v", cid, err)
			continue
		}
		open[cid] = record
	}
	return open
}

// markChanged notes that open-ask state changed under t.mu, so unlock writes
// it through. Over-marking only costs a comparison.
func (t *AskTracker) markChanged() { t.changed = true }

// RestoredAsks is what Restore put back, and the rows it could not.
type RestoredAsks struct {
	Restored []*Ask
	// Failed maps a correlation id to why its row could not be restored; the
	// row is deleted.
	Failed map[string]string
}

// Restore loads the open asks a previous run persisted and, from then on,
// writes every change through to store. Call it once, at startup, before
// anything registers asks: an ask already in the tracker wins over its row.
func (t *AskTracker) Restore(ctx context.Context, store AskStore) (RestoredAsks, error) {
	out := RestoredAsks{Failed: map[string]string{}}
	rows, err := store.OpenAskRows(ctx)
	if err != nil {
		return out, err
	}
	t.mu.Lock()
	written := map[string]string{}
	for _, row := range rows {
		ask, err := decodeAsk(row)
		if err != nil {
			out.Failed[row.CorrelationID] = err.Error()
			continue
		}
		if _, ok := t.asks[ask.CorrelationID]; ok {
			continue
		}
		t.asks[ask.CorrelationID] = ask
		written[row.CorrelationID] = row.Record
		out.Restored = append(out.Restored, ask.clone())
	}
	t.persist = newAskPersister(store, written)
	t.changed = true // asks registered before Restore, and dropped rows, get written
	t.unlock()
	if len(out.Failed) > 0 {
		gone := make([]string, 0, len(out.Failed))
		for cid := range out.Failed {
			gone = append(gone, cid)
		}
		if err := store.WriteAskRows(ctx, nil, gone, false); err != nil {
			log.Printf("asks: deleting %d unrestorable rows failed: %v", len(gone), err)
		}
	}
	return out, nil
}

// Flush stops write-through and replaces the persisted asks with the
// tracker's open asks. The daemon calls it at graceful shutdown, last before
// the store closes; changes after it are not persisted.
func (t *AskTracker) Flush(ctx context.Context) error {
	t.mu.Lock()
	p := t.persist
	if p == nil {
		t.mu.Unlock()
		return nil
	}
	t.persist = nil
	t.changed = false
	open := t.openRecordsLocked()
	t.mu.Unlock()
	p.close()
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	rows := make([]state.AskRow, 0, len(open))
	for cid, record := range open {
		rows = append(rows, state.AskRow{CorrelationID: cid, Record: record})
	}
	if err := p.store.WriteAskRows(ctx, rows, nil, true); err != nil {
		return err
	}
	p.written = open
	return nil
}

// syncPersist writes any pending snapshot now (tests).
func (t *AskTracker) syncPersist() {
	t.mu.Lock()
	p := t.persist
	t.mu.Unlock()
	if p != nil {
		p.drain()
	}
}
