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
	if ask.Closed {
		return nil, fmt.Errorf("record is closed (%s)", ask.CloseReason)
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

// askPersister writes the tracker's snapshots in order and only what changed.
type askPersister struct {
	store   AskStore
	mu      sync.Mutex
	lastSeq uint64
	written map[string]string // cid -> record last written
}

// write stores snapshot seq unless a newer one was already written.
func (p *askPersister) write(seq uint64, open map[string]string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if seq <= p.lastSeq {
		return
	}
	p.lastSeq = seq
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
		// Leave written as it was: the next change writes the difference again.
		log.Printf("asks: persisting %d changed and %d closed asks failed: %v", len(rows), len(gone), err)
		return
	}
	p.written = open
}

// replace makes the table hold exactly open.
func (p *askPersister) replace(ctx context.Context, seq uint64, open map[string]string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	rows := make([]state.AskRow, 0, len(open))
	for cid, record := range open {
		rows = append(rows, state.AskRow{CorrelationID: cid, Record: record})
	}
	if err := p.store.WriteAskRows(ctx, rows, nil, true); err != nil {
		return err
	}
	if seq > p.lastSeq {
		p.lastSeq = seq
	}
	p.written = open
	return nil
}

// openRecordsLocked encodes every open ask. Caller holds t.mu.
func (t *AskTracker) openRecordsLocked() map[string]string {
	open := make(map[string]string, len(t.asks))
	for cid, ask := range t.asks {
		if ask.Closed || ask.evicted {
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
	p := &askPersister{store: store, written: written}
	t.persist = p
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

// Flush replaces the persisted asks with the tracker's open asks. The daemon
// calls it at graceful shutdown, after the HTTP drain.
func (t *AskTracker) Flush(ctx context.Context) error {
	t.mu.Lock()
	p := t.persist
	if p == nil {
		t.mu.Unlock()
		return nil
	}
	t.persistSeq++
	seq, open := t.persistSeq, t.openRecordsLocked()
	t.changed = false
	t.mu.Unlock()
	return p.replace(ctx, seq, open)
}
