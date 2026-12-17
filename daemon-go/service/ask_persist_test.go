package service

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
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

// stopWriting is a crash: what write-through has written stays, and nothing
// is written after it.
func stopWriting(tr *AskTracker) {
	tr.syncPersist()
	tr.mu.Lock()
	p := tr.persist
	tr.persist = nil
	tr.mu.Unlock()
	if p != nil {
		p.close()
	}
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
	first.syncPersist()
	if ids := askRowIDs(t, store); len(ids) != 2 {
		t.Fatalf("rows while both are open = %v", ids)
	}
	first.Close(ctx, closed, "ack")
	first.syncPersist()
	if ids := askRowIDs(t, store); len(ids) != 1 || ids[0] != open {
		t.Fatalf("rows after a close = %v, want only %s", ids, open)
	}
	before, _ := first.Get(open)
	stopWriting(first)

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
	second.syncPersist()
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
	stopWriting(first)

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
	stopWriting(first)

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
	stopWriting(good)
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
	tr.syncPersist()
	if ids := askRowIDs(t, store); len(ids) != 1 || ids[0] != cid {
		t.Fatalf("rows = %v, want only %s", ids, cid)
	}
}

// A record written before #999 may carry the removed pending-reply stash
// (PendingReply, PendingReplyAt, AskerIdentity). It still restores as an
// open ask, and the stash is not written back.
func TestPreRemovalStashedRecordRestores(t *testing.T) {
	ctx := context.Background()
	store := newAskStore(t)
	record, err := encodeAsk(&Ask{CorrelationID: "ask-old", FromPeerID: "p-a", ToPeerID: "p-b", Text: "q", CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(record), &fields); err != nil {
		t.Fatal(err)
	}
	fields["PendingReply"] = "[ack #ask-old from @b] done"
	fields["PendingReplyAt"] = time.Now().UTC()
	fields["AskerIdentity"] = map[string]any{"DisplayName": "a", "Circle": "c", "Backend": "claude-code", "Path": "/w", "Machine": "m"}
	old, _ := json.Marshal(fields)
	if err := store.WriteAskRows(ctx, []state.AskRow{{CorrelationID: "ask-old", Record: string(old)}}, nil, false); err != nil {
		t.Fatal(err)
	}

	tr := NewAskTracker(0)
	got, err := tr.Restore(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Failed) != 0 || len(got.Restored) != 1 {
		t.Fatalf("restore = %+v", got)
	}
	if ask, ok := tr.Get("ask-old"); !ok || ask.Closed || ask.Text != "q" {
		t.Fatalf("restored ask = %+v, %v", ask, ok)
	}
	again, err := encodeAsk(got.Restored[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(again, "PendingReply") || strings.Contains(again, "AskerIdentity") {
		t.Fatalf("the stash was written back: %s", again)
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
	p := newAskPersister(store, map[string]string{})
	p.close() // drive it by hand
	p.offer(2, map[string]string{"ask-1": `{"new":true}`})
	p.offer(1, map[string]string{"ask-1": `{"old":true}`, "ask-2": `{}`})
	p.drain()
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
	stopWriting(old)

	tr := NewAskTracker(0)
	_, _ = tr.Register(ctx, RegisterAskParams{CorrelationID: cid, FromPeerID: proto.PeerID("p-a"), ToPeerID: "p-b", Text: "live"})
	if _, err := tr.Restore(ctx, store); err != nil {
		t.Fatal(err)
	}
	if ask, _ := tr.Get(cid); ask.Text != "live" {
		t.Fatalf("text = %q, want the live ask", ask.Text)
	}
	tr.syncPersist()
	rows, _ := store.OpenAskRows(ctx)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	restored, _ := decodeAsk(rows[0])
	if restored.Text != "live" {
		t.Fatalf("persisted text = %q, want live", restored.Text)
	}
}

// A blocking question is answered by a waiter inside the daemon or its default
// answer within a minute; neither survives a restart, so it is not kept, and
// a row for one is not restored.
func TestBlockingQuestionsAreNotRestored(t *testing.T) {
	ctx := context.Background()
	store := newAskStore(t)
	first := NewAskTracker(0)
	_, _ = first.Restore(ctx, store)
	for _, q := range []map[string]any{
		{"kind": "choice", "blocking": true},
		{"kind": "choice", "scope": "tool_permission"},
	} {
		if _, err := first.Register(ctx, RegisterAskParams{FromPeerID: "p-a", ToPeerID: "human", Text: "allow?", Question: q}); err != nil {
			t.Fatal(err)
		}
	}
	plain, _ := first.Register(ctx, RegisterAskParams{FromPeerID: "p-a", ToPeerID: "human", Text: "ship?"})
	first.syncPersist()
	if ids := askRowIDs(t, store); len(ids) != 1 || ids[0] != plain {
		t.Fatalf("rows = %v, want only the plain ask", ids)
	}
	stopWriting(first)

	record, _ := encodeAsk(&Ask{CorrelationID: "ask-perm", Question: map[string]any{"scope": "tool_permission"}})
	if err := store.WriteAskRows(ctx, []state.AskRow{{CorrelationID: "ask-perm", Record: record}}, nil, false); err != nil {
		t.Fatal(err)
	}
	got, err := NewAskTracker(0).Restore(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Failed["ask-perm"]; !ok || len(got.Restored) != 1 {
		t.Fatalf("restore = %+v", got)
	}
}

// Every Ask field is decided: persisted (round-trips through a record) or
// listed here as live-only. A new field fails until its author decides.
func TestEveryAskFieldIsDecidedForPersistence(t *testing.T) {
	// The undelivered warning is live-only: after a restart the next read
	// derives it again from the ask's trace (#1470).
	liveOnly := map[string]bool{"done": true, "evicted": true, "pullWaiters": true,
		"undelivered": true, "undeliveredGen": true, "undeliveredTold": true}
	persistedUnexported := map[string]bool{"issued": true, "registeredDelivery": true}
	typ := reflect.TypeOf(Ask{})
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		switch {
		case f.IsExported():
		case liveOnly[f.Name], persistedUnexported[f.Name]:
		default:
			t.Errorf("Ask.%s: decide whether it persists (askRecord) or is live-only (this test)", f.Name)
		}
	}
	// A hop's session id only serves an undo in the same process.
	delegationLiveOnly := map[string]bool{"fromSessionID": true}
	dt := reflect.TypeOf(Delegation{})
	for i := 0; i < dt.NumField(); i++ {
		if f := dt.Field(i); !f.IsExported() && !delegationLiveOnly[f.Name] {
			t.Errorf("Delegation.%s: decide whether it persists or is live-only (this test)", f.Name)
		}
	}
	// Exported fields round-trip: set each to a non-zero value and compare.
	in := Ask{CorrelationID: "ask-x"}
	v := reflect.ValueOf(&in).Elem()
	for i := 0; i < typ.NumField(); i++ {
		if f := typ.Field(i); f.IsExported() && f.Name != "CorrelationID" && f.Name != "Closed" {
			fillNonZero(t, v.Field(i), f.Name)
		}
	}
	in.Question = map[string]any{"kind": "text"}
	in.issued, in.registeredDelivery = 3, "pull"
	record, err := encodeAsk(&in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := decodeAsk(state.AskRow{CorrelationID: "ask-x", Record: record})
	if err != nil {
		t.Fatal(err)
	}
	ov := reflect.ValueOf(out).Elem()
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if !f.IsExported() || f.Name == "ReplyDelivery" {
			continue // ReplyDelivery is reset to the registered delivery on restore
		}
		if !reflect.DeepEqual(normalize(v.Field(i).Interface()), normalize(ov.Field(i).Interface())) {
			t.Errorf("Ask.%s did not round-trip: %v != %v", f.Name, v.Field(i).Interface(), ov.Field(i).Interface())
		}
	}
	if out.issued != 3 || out.registeredDelivery != "pull" || out.ReplyDelivery != "pull" {
		t.Errorf("unexported state: issued=%d registered=%q reply=%q", out.issued, out.registeredDelivery, out.ReplyDelivery)
	}
}

// normalize compares values the way JSON keeps them (times in UTC, numbers
// in maps as float64).
func normalize(v any) any {
	raw, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(raw, &out)
	return out
}

func fillNonZero(t *testing.T, v reflect.Value, name string) {
	t.Helper()
	switch v.Kind() {
	case reflect.String:
		v.SetString(name)
	case reflect.Int:
		v.SetInt(7)
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Pointer:
		elem := reflect.New(v.Type().Elem())
		fillNonZero(t, elem.Elem(), name)
		v.Set(elem)
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			v.Set(reflect.ValueOf(time.Date(2026, 12, 1, 1, 2, 3, 0, time.UTC)))
			return
		}
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).IsExported() {
				fillNonZero(t, v.Field(i), name+"."+v.Type().Field(i).Name)
			}
		}
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 1, 1)
		fillNonZero(t, s.Index(0), name+"[0]")
		v.Set(s)
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		m.SetMapIndex(reflect.ValueOf("k"), reflect.ValueOf(any(name)))
		v.Set(m)
	case reflect.Interface:
		v.Set(reflect.ValueOf(name))
	default:
		t.Fatalf("Ask.%s: no filler for %s", name, v.Kind())
	}
}

// Many goroutines changing asks at once: once the writer drains, the table
// holds exactly the open asks.
func TestWriteThroughUnderConcurrency(t *testing.T) {
	ctx := context.Background()
	store := newAskStore(t)
	tr := NewAskTracker(0)
	_, _ = tr.Restore(ctx, store)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				cid, err := tr.Register(ctx, RegisterAskParams{FromPeerID: "p-a", ToPeerID: "p-b", Text: "q"})
				if err != nil {
					t.Error(err)
					return
				}
				if (i+j)%2 == 0 {
					tr.Close(ctx, cid, "ack")
				}
			}
		}(i)
	}
	wg.Wait()
	tr.syncPersist()
	want := map[string]bool{}
	for _, ask := range tr.OpenAsks() {
		want[ask.CorrelationID] = true
	}
	ids := askRowIDs(t, store)
	if len(ids) != len(want) {
		t.Fatalf("rows = %d, open = %d", len(ids), len(want))
	}
	for _, id := range ids {
		if !want[id] {
			t.Fatalf("row %s is not open", id)
		}
	}
}
