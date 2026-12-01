package service

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

func newAskStore(t *testing.T) *state.Store {
	t.Helper()
	store, err := state.NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func askRowIDs(t *testing.T, store *state.Store) []string {
	t.Helper()
	rows, err := store.OpenAskRows(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.CorrelationID)
	}
	return ids
}

// An open ask, its hand-off and its question survive a restart; a closed one
// leaves no row.
func TestOpenAsksSurviveARestart(t *testing.T) {
	ctx := context.Background()
	store := newAskStore(t)
	first := NewAskTracker(0)
	if _, err := first.Restore(ctx, store); err != nil {
		t.Fatal(err)
	}
	created := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	open, err := first.Register(ctx, RegisterAskParams{
		FromPeerID: "human", FromPeerName: "human", ToPeerID: "p-orch", ToPeerName: "orchestrator",
		Text: "build it?", CreatedAt: created, ReplyDelivery: "pull", InReplyTo: "inb-1",
		Question: map[string]any{"kind": "choice", "options": []any{map[string]any{"id": "go", "title": "Go"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Claim(open); err != nil {
		t.Fatal(err)
	}
	if _, _, err := first.Delegate(ctx, open, DelegateParams{To: "p-mobile", ToName: "feat-mobile", Note: "yours"}); err != nil {
		t.Fatal(err)
	}
	first.Release(open)
	closed, _ := first.Register(ctx, RegisterAskParams{FromPeerID: "p-a", ToPeerID: "p-b", Text: "done?"})
	if ids := askRowIDs(t, store); len(ids) != 2 {
		t.Fatalf("rows while both are open = %v", ids)
	}
	first.Close(ctx, closed, "ack")
	if ids := askRowIDs(t, store); len(ids) != 1 || ids[0] != open {
		t.Fatalf("rows after a close = %v, want only %s", ids, open)
	}
	before, _ := first.Get(open)

	second := NewAskTracker(0)
	got, err := second.Restore(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Restored) != 1 || len(got.Failed) != 0 {
		t.Fatalf("restore = %+v", got)
	}
	after, ok := second.Get(open)
	if !ok {
		t.Fatal("the open ask is gone after the restart")
	}
	if after.ToPeerID != "p-mobile" || len(after.Delegations) != 1 || after.Generation != before.Generation || after.Delegations[0].Note != "yours" {
		t.Fatalf("hand-off not restored: %+v", after)
	}
	if !after.CreatedAt.Equal(created) || after.Text != "build it?" || after.InReplyTo != "inb-1" || after.Question["kind"] != "choice" {
		t.Fatalf("fields not restored: %+v", after)
	}
	if _, ok := second.Get(closed); ok {
		t.Fatal("a closed ask came back")
	}
	// It is a live ask again: answering it closes it and deletes its row.
	opt := "go"
	if _, err := second.Answer(ctx, open, Answer{Outcome: "answered", OptionID: &opt}); err != nil {
		t.Fatal(err)
	}
	if ask, _ := second.Get(open); !ask.Closed {
		t.Fatalf("restored ask did not close: %+v", ask)
	}
	if ids := askRowIDs(t, store); len(ids) != 0 {
		t.Fatalf("rows after the restored ask closed = %v", ids)
	}
}

// A restored ask's next hand-off gets a fresh generation: numbers are never
// reused across a restart.
func TestRestoredAskKeepsItsGenerationCounter(t *testing.T) {
	ctx := context.Background()
	store := newAskStore(t)
	first := NewAskTracker(0)
	_, _ = first.Restore(ctx, store)
	cid, _ := first.Register(ctx, RegisterAskParams{FromPeerID: "p-a", ToPeerID: "p-b", Text: "q"})
	if _, err := first.Claim(cid); err != nil {
		t.Fatal(err)
	}
	_, hop, _ := first.Delegate(ctx, cid, DelegateParams{To: "p-c"})
	if !first.UndoDelegation(ctx, cid, hop) {
		t.Fatal("undo failed")
	}
	first.Release(cid)
	issued := first.asks[cid].issued

	second := NewAskTracker(0)
	_, _ = second.Restore(ctx, store)
	if second.asks[cid].issued != issued {
		t.Fatalf("issued = %d, want %d", second.asks[cid].issued, issued)
	}
	if _, err := second.Claim(cid); err != nil {
		t.Fatal(err)
	}
	_, next, err := second.Delegate(ctx, cid, DelegateParams{To: "p-c"})
	if err != nil {
		t.Fatal(err)
	}
	second.Release(cid)
	if next.Generation <= issued {
		t.Fatalf("generation %d reuses one issued before the restart (%d)", next.Generation, issued)
	}
}

// No waiter outlives the process: a pull ask goes back to the delivery it was
// opened with, so its reply is pushed or recorded rather than held for a
// waiter that is gone.
func TestRestoredAskReturnsToItsRegisteredDelivery(t *testing.T) {
	ctx := context.Background()
	store := newAskStore(t)
	first := NewAskTracker(0)
	_, _ = first.Restore(ctx, store)
	cid, _ := first.Register(ctx, RegisterAskParams{FromPeerID: "p-a", ToPeerID: "p-b", Text: "q"})
	first.asks[cid].ReplyDelivery = "pull" // as a live pull waiter leaves it
	first.mu.Lock()
	first.markChanged()
	first.unlock()

	second := NewAskTracker(0)
	_, _ = second.Restore(ctx, store)
	if ask, _ := second.Get(cid); ask.ReplyDelivery != "push" {
		t.Fatalf("reply delivery = %q, want push", ask.ReplyDelivery)
	}
}

// A row that cannot be decoded is reported and deleted, and the rest restore.
func TestUnrestorableAskRowsAreReportedAndDropped(t *testing.T) {
	ctx := context.Background()
	store := newAskStore(t)
	good := NewAskTracker(0)
	_, _ = good.Restore(ctx, store)
	cid, _ := good.Register(ctx, RegisterAskParams{FromPeerID: "p-a", ToPeerID: "p-b", Text: "q"})
	if err := store.WriteAskRows(ctx, []state.AskRow{{CorrelationID: "ask-bad", Record: "{not json"}}, nil, false); err != nil {
		t.Fatal(err)
	}

	tr := NewAskTracker(0)
	got, err := tr.Restore(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Failed["ask-bad"]; !ok || len(got.Restored) != 1 || got.Restored[0].CorrelationID != cid {
		t.Fatalf("restore = %+v", got)
	}
	if ids := askRowIDs(t, store); len(ids) != 1 || ids[0] != cid {
		t.Fatalf("rows = %v, want only %s", ids, cid)
	}
}

// Flush makes the table hold exactly the open asks, whatever write-through
// missed.
func TestFlushReplacesThePersistedAsks(t *testing.T) {
	ctx := context.Background()
	store := newAskStore(t)
	tr := NewAskTracker(0)
	_, _ = tr.Restore(ctx, store)
	cid, _ := tr.Register(ctx, RegisterAskParams{FromPeerID: "p-a", ToPeerID: "p-b", Text: "q"})
	// A change write-through never saw, and a stray row.
	tr.asks[cid].Text = "edited"
	if err := store.WriteAskRows(ctx, []state.AskRow{{CorrelationID: "ask-stray", Record: "{}"}}, nil, false); err != nil {
		t.Fatal(err)
	}
	if err := tr.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	next := NewAskTracker(0)
	got, _ := next.Restore(ctx, store)
	if len(got.Restored) != 1 || got.Restored[0].Text != "edited" || len(got.Failed) != 0 {
		t.Fatalf("after flush = %+v", got)
	}
}

// An older snapshot that loses the race to a newer one is not written over it.
func TestAskPersisterKeepsTheNewestSnapshot(t *testing.T) {
	ctx := context.Background()
	store := newAskStore(t)
	p := &askPersister{store: store, written: map[string]string{}}
	p.write(2, map[string]string{"ask-1": `{"new":true}`})
	p.write(1, map[string]string{"ask-1": `{"old":true}`, "ask-2": `{}`})
	rows, err := store.OpenAskRows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Record != `{"new":true}` {
		t.Fatalf("rows = %+v", rows)
	}
}

// Asks registered before Restore (none in the daemon today) are kept and
// written; a row for the same id does not overwrite them.
func TestRestoreKeepsAsksAlreadyRegistered(t *testing.T) {
	ctx := context.Background()
	store := newAskStore(t)
	old := NewAskTracker(0)
	_, _ = old.Restore(ctx, store)
	cid, _ := old.Register(ctx, RegisterAskParams{CorrelationID: "ask-same", FromPeerID: "p-a", ToPeerID: "p-b", Text: "old"})

	tr := NewAskTracker(0)
	_, _ = tr.Register(ctx, RegisterAskParams{CorrelationID: cid, FromPeerID: proto.PeerID("p-a"), ToPeerID: "p-b", Text: "live"})
	if _, err := tr.Restore(ctx, store); err != nil {
		t.Fatal(err)
	}
	if ask, _ := tr.Get(cid); ask.Text != "live" {
		t.Fatalf("text = %q, want the live ask", ask.Text)
	}
	rows, _ := store.OpenAskRows(ctx)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	restored, _ := decodeAsk(rows[0])
	if restored.Text != "live" {
		t.Fatalf("persisted text = %q, want live", restored.Text)
	}
}
