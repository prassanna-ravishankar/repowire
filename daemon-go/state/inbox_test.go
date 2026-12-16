package state

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newInboxStore(t *testing.T) *Store {
	t.Helper()
	store, err := NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestInboxItemRoundTripAndReadState(t *testing.T) {
	ctx := context.Background()
	store := newInboxStore(t)
	item := &InboxItem{Kind: "ask", TraceID: "ask-1", TraceKind: "ask", FromPeerID: "repow-1-a", FromName: "alpha",
		ToPeerID: "repow-h", ToName: "human", CorrelationID: "ask-1", Text: "ship it?",
		Question: map[string]any{"kind": "choice"}, Attachments: []map[string]any{{"id": "att-1"}}}
	if err := store.InsertInboxItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	if item.ID == "" || item.CreatedAt == "" || item.Direction != InboxIn {
		t.Fatalf("defaults not minted: %+v", item)
	}
	got, err := store.InboxItem(ctx, item.ID)
	if err != nil || got == nil {
		t.Fatalf("get: %v %v", got, err)
	}
	if got.Text != "ship it?" || got.CorrelationID != "ask-1" || got.Question["kind"] != "choice" || got.Attachments[0]["id"] != "att-1" {
		t.Fatalf("round trip lost fields: %+v", got)
	}

	unread, err := store.ListInbox(ctx, InboxFilter{UnreadOnly: true})
	if err != nil || len(unread) != 1 {
		t.Fatalf("unread = %d, %v", len(unread), err)
	}
	if changed, err := store.MarkInboxRead(ctx, item.ID, "telegram"); err != nil || !changed {
		t.Fatalf("first read: %v %v", changed, err)
	}
	if changed, _ := store.MarkInboxRead(ctx, item.ID, "cli"); changed {
		t.Fatal("second read must be a no-op: read is once, for every surface")
	}
	if unread, _ := store.ListInbox(ctx, InboxFilter{UnreadOnly: true}); len(unread) != 0 {
		t.Fatalf("read item still unread: %+v", unread)
	}
	if changed, _ := store.MarkInboxReplied(ctx, item.ID, InboxReply{Surface: "dashboard", Text: "Yes, deploy", OptionID: "yes"}); !changed {
		t.Fatal("reply not recorded")
	}
	got, _ = store.InboxItem(ctx, item.ID)
	if got.ReadSurface != "telegram" || got.ReplySurface != "dashboard" || got.RepliedAt == "" {
		t.Fatalf("read/replied surfaces wrong: %+v", got)
	}
	if got.ReplyText != "Yes, deploy" || got.ReplyOptionID != "yes" {
		t.Fatalf("reply text/option not stored: %+v", got)
	}
	if changed, _ := store.MarkInboxReplied(ctx, item.ID, InboxReply{Surface: "cli", Text: "later"}); changed {
		t.Fatal("second reply must be a no-op")
	}
	if got, _ = store.InboxItem(ctx, item.ID); got.ReplyText != "Yes, deploy" {
		t.Fatalf("first reply text overwritten: %q", got.ReplyText)
	}
}

func TestInboxPushesThreadRefAndLookupBySurfaceRef(t *testing.T) {
	ctx := context.Background()
	store := newInboxStore(t)
	out := &InboxItem{Direction: InboxOut, Kind: "ask", TraceID: "ask-9", TraceKind: "ask", CorrelationID: "ask-9", Text: "status?"}
	reply := &InboxItem{Kind: "answer", TraceID: "ask-9", TraceKind: "ask", CorrelationID: "ask-9", Text: "green", CreatedAt: "2099-01-01T00:00:00.000Z"}
	for _, item := range []*InboxItem{out, reply} {
		if err := store.InsertInboxItem(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.RecordInboxPush(ctx, out.ID, InboxPush{Surface: "telegram", Status: PushPushed, SurfaceRef: "100"}); err != nil {
		t.Fatal(err)
	}
	ref, err := store.InboxThreadRef(ctx, "ask-9", "telegram")
	if err != nil || ref != "100" {
		t.Fatalf("thread ref = %q, %v; want the earliest rendered message", ref, err)
	}
	if ref, _ := store.InboxThreadRef(ctx, "ask-9", "slack"); ref != "" {
		t.Fatalf("thread never rendered on slack, got %q", ref)
	}

	// Upsert: a retry outcome replaces the earlier record for the surface.
	if err := store.RecordInboxPush(ctx, reply.ID, InboxPush{Surface: "telegram", Status: PushFailed, ErrorClass: "network"}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordInboxPush(ctx, reply.ID, InboxPush{Surface: "telegram", Status: PushPushed, SurfaceRef: "101"}); err != nil {
		t.Fatal(err)
	}
	found, err := store.InboxItemBySurfaceRef(ctx, "telegram", "101")
	if err != nil || found == nil || found.ID != reply.ID {
		t.Fatalf("lookup by ref = %+v, %v", found, err)
	}
	if len(found.Pushes) != 1 || found.Pushes[0].Status != PushPushed || found.Pushes[0].ErrorClass != "" {
		t.Fatalf("push not upserted: %+v", found.Pushes)
	}
	// Every chunk a surface rendered maps back to the item; the first stays
	// the thread anchor.
	if err := store.RecordInboxPush(ctx, reply.ID, InboxPush{Surface: "telegram", Status: PushPushed, SurfaceRef: "101", Refs: []string{"102", "103"}}); err != nil {
		t.Fatal(err)
	}
	for _, chunk := range []string{"101", "102", "103"} {
		if got, _ := store.InboxItemBySurfaceRef(ctx, "telegram", chunk); got == nil || got.ID != reply.ID {
			t.Fatalf("chunk %s does not find the item: %+v", chunk, got)
		}
	}
	if got, _ := store.InboxItemBySurfaceRef(ctx, "slack", "102"); got != nil {
		t.Fatalf("refs are per surface: %+v", got)
	}
	if missing, err := store.InboxItemBySurfaceRef(ctx, "telegram", "999"); err != nil || missing != nil {
		t.Fatalf("unknown ref = %+v, %v", missing, err)
	}

	// Outbound items never show in the human's inbox listing.
	all, _ := store.ListInbox(ctx, InboxFilter{})
	if len(all) != 1 || all[0].ID != reply.ID {
		t.Fatalf("list should hold only the inbound reply: %+v", all)
	}
}

// TestListInboxBySurfaceThroughRef: the filter a surface uses to mark what it
// showed as read finds only items it pushed, at or before a ref, however many
// other unread items are newer.
func TestListInboxBySurfaceThroughRef(t *testing.T) {
	ctx := context.Background()
	store := newInboxStore(t)
	add := func(surface, status, ref string) string {
		item := &InboxItem{Kind: "notify", FromName: "alpha", Text: "x"}
		if err := store.InsertInboxItem(ctx, item); err != nil {
			t.Fatal(err)
		}
		if surface != "" {
			if err := store.RecordInboxPush(ctx, item.ID, InboxPush{Surface: surface, Status: status, SurfaceRef: ref}); err != nil {
				t.Fatal(err)
			}
		}
		return item.ID
	}
	shown := add("telegram", PushPushed, "100")
	for n := 0; n < 5; n++ {
		add("dashboard", PushPushed, "")
	}
	add("telegram", PushFailed, "101")
	later := add("telegram", PushPushed, "205")
	add("telegram", PushPushed, "abc")

	ids := func(f InboxFilter) []string {
		items, err := store.ListInbox(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, it := range items {
			out = append(out, it.ID)
		}
		return out
	}
	if got := ids(InboxFilter{UnreadOnly: true, Surface: "telegram", ThroughRef: 200, Limit: 1}); len(got) != 1 || got[0] != shown {
		t.Fatalf("through 200 = %v, want only %s", got, shown)
	}
	if got := ids(InboxFilter{UnreadOnly: true, Surface: "telegram", ThroughRef: 300}); len(got) != 2 || got[0] != later {
		t.Fatalf("through 300 = %v", got)
	}
	if got := ids(InboxFilter{UnreadOnly: true, Surface: "telegram"}); len(got) != 3 {
		t.Fatalf("any telegram push = %v", got)
	}
}

// TestListInboxBySurfaceIsInDeliveryOrder (review of #478): pushes run
// concurrently, so the item created later can be rendered first. A surface
// filter lists by the surface's own order, newest rendered first.
func TestListInboxBySurfaceIsInDeliveryOrder(t *testing.T) {
	ctx := context.Background()
	store := newInboxStore(t)
	for _, v := range []struct{ id, created, ref string }{
		{"older", "2026-10-13T10:00:00.000Z", "101"},
		{"newer", "2026-10-13T10:00:01.000Z", "100"},
		{"text-ref", "2026-10-13T10:00:02.000Z", "abc"},
	} {
		item := &InboxItem{ID: v.id, Kind: "notify", FromName: "a", Text: "x", CreatedAt: v.created}
		if err := store.InsertInboxItem(ctx, item); err != nil {
			t.Fatal(err)
		}
		if err := store.RecordInboxPush(ctx, item.ID, InboxPush{Surface: "telegram", Status: PushPushed, SurfaceRef: v.ref}); err != nil {
			t.Fatal(err)
		}
	}
	items, err := store.ListInbox(ctx, InboxFilter{Surface: "telegram"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, it := range items {
		got = append(got, it.ID)
	}
	if strings.Join(got, ",") != "older,newer,text-ref" {
		t.Fatalf("order = %v, want delivery order (101, 100, then non-numeric)", got)
	}
	if all, _ := store.ListInbox(ctx, InboxFilter{}); all[0].ID != "text-ref" {
		t.Fatalf("an unfiltered list stays newest created first: %v", all[0].ID)
	}
}

// A ref names the newest item recorded with it. Slack relies on this: an
// item posted into a thread names the thread root, so a reply in the thread
// (looked up by its root) reaches the newest item there.
func TestASurfaceRefNamesTheNewestItem(t *testing.T) {
	ctx := context.Background()
	store := newInboxStore(t)
	first := &InboxItem{Kind: "ask", TraceID: "ask-10", TraceKind: "ask", CorrelationID: "ask-10", Text: "merge?"}
	newest := &InboxItem{Kind: "answer", TraceID: "ask-10", TraceKind: "ask", CorrelationID: "ask-10", Text: "merged", CreatedAt: "2099-01-01T00:00:01.000Z"}
	for _, item := range []*InboxItem{first, newest} {
		if err := store.InsertInboxItem(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.RecordInboxPush(ctx, first.ID, InboxPush{Surface: "slack", Status: PushPushed, SurfaceRef: "1.1", Refs: []string{"1.1"}}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordInboxPush(ctx, newest.ID, InboxPush{Surface: "slack", Status: PushPushed, SurfaceRef: "1.1", Refs: []string{"1.1", "1.5"}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.InboxItemBySurfaceRef(ctx, "slack", "1.1"); got == nil || got.ID != newest.ID {
		t.Fatalf("the root names %+v; want the newest item recorded with it", got)
	}
	if got, _ := store.InboxItemBySurfaceRef(ctx, "slack", "1.5"); got == nil || got.ID != newest.ID {
		t.Fatalf("an item's own message names it: %+v", got)
	}
	if ref, _ := store.InboxThreadRef(ctx, "ask-10", "slack"); ref != "1.1" {
		t.Fatalf("thread ref = %q, want the root", ref)
	}
}

// An item's delivery caveat is read from its own delivery trace in the same
// query that lists it: every item in a list carries its own, an item with
// no such stage (never written, or pruned) has none and loads without error,
// and a later stage for another trace never leaks onto it (#1435).
func TestAnInboxItemReadsItsDeliveryCaveatFromItsTrace(t *testing.T) {
	ctx := context.Background()
	store := newInboxStore(t)
	var ids []string
	for i := 0; i < 30; i++ {
		trace := fmt.Sprintf("notif-%d", i)
		item := &InboxItem{Direction: InboxIn, Kind: "notify", TraceID: trace, TraceKind: "notify", FromPeerID: "repow-h", FromName: "human", ToPeerID: "remote:beta:bob", ToName: "bob@beta", Text: "hi"}
		if err := store.InsertInboxItem(ctx, item); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, item.ID)
		if i%2 == 0 {
			if err := store.RecordTrace(ctx, trace, "notify", StageDeliveryUncertain, "uncertain", trace, "repow-h", "repow-h", map[string]any{"item_id": item.ID, "warning": "uncertain " + trace}); err != nil {
				t.Fatal(err)
			}
		}
		// Another stage on every trace: only delivery_uncertain counts.
		if err := store.RecordTrace(ctx, trace, "notify", "inbox_read", "ok", trace, "repow-h", "repow-h", nil); err != nil {
			t.Fatal(err)
		}
	}
	items, err := store.ListInbox(ctx, InboxFilter{})
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, it := range items {
		var n int
		if _, err := fmt.Sscanf(it.TraceID, "notif-%d", &n); err != nil {
			continue
		}
		seen++
		want := ""
		if n%2 == 0 {
			want = "uncertain " + it.TraceID
		}
		if it.DeliveryWarning != want || (want != "") != (it.Delivery == DeliveryUncertain) {
			t.Fatalf("%s: delivery %q warning %q, want warning %q", it.TraceID, it.Delivery, it.DeliveryWarning, want)
		}
	}
	if seen != len(ids) {
		t.Fatalf("listed %d of %d items", seen, len(ids))
	}
	// The agent's own read receipt settles the doubt.
	if _, err := store.db.ExecContext(ctx, `UPDATE inbox_items SET read_surface = ?, read_at = ? WHERE id = ?`, ReadByRecipient, nowISO(), ids[2]); err != nil {
		t.Fatal(err)
	}
	if got, err := store.InboxItem(ctx, ids[2]); err != nil || got.Delivery != "" || got.DeliveryWarning != "" {
		t.Fatalf("read by its recipient: %+v %v", got, err)
	}
	// So does its resolution: a delegated ask answered.
	if _, err := store.db.ExecContext(ctx, `UPDATE inbox_items SET resolution = 'answered' WHERE id = ?`, ids[4]); err != nil {
		t.Fatal(err)
	}
	if got, err := store.InboxItem(ctx, ids[4]); err != nil || got.Delivery != "" {
		t.Fatalf("resolved: %+v %v", got, err)
	}
	// Another item on the same trace (an answer's copy, #1435 review) does
	// not inherit a caveat recorded for its sibling.
	sibling := &InboxItem{Direction: InboxIn, Kind: "notify", TraceID: "notif-6", TraceKind: "notify", FromPeerID: "repow-h", FromName: "human", ToPeerID: "remote:beta:bob", ToName: "bob@beta", Text: "answer"}
	if err := store.InsertInboxItem(ctx, sibling); err != nil {
		t.Fatal(err)
	}
	if got, err := store.InboxItem(ctx, sibling.ID); err != nil || got.Delivery != "" {
		t.Fatalf("sibling on a doubted trace: %+v %v", got, err)
	}
	// A later delivery_settled ends it; a later doubt brings it back.
	if settled, err := store.SettleUncertain(ctx, "notif-8", "notify"); err != nil || len(settled) != 1 || settled[0] != ids[8] {
		t.Fatalf("settled %v %v", settled, err)
	}
	if got, _ := store.InboxItem(ctx, ids[8]); got.Delivery != "" {
		t.Fatalf("settled: %+v", got)
	}
	if err := store.RecordTrace(ctx, "notif-8", "notify", StageDeliveryUncertain, "uncertain", "notif-8", "", "", map[string]any{"item_id": ids[8], "warning": "again"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.InboxItem(ctx, ids[8]); got.DeliveryWarning != "again" {
		t.Fatalf("doubted again: %+v", got)
	}
	// An unreadable detail on the trace never makes the item unreadable.
	// (a matched stage, so its detail is read).
	if err := store.RecordTrace(ctx, "notif-10", "notify", StageDeliverySettled, "ok", "notif-10", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE delivery_traces SET detail_json = '{bad' WHERE trace_id = 'notif-10' AND stage = ?`, StageDeliverySettled); err != nil {
		t.Fatal(err)
	}
	if got, err := store.InboxItem(ctx, ids[10]); err != nil || got == nil || got.DeliveryWarning != "uncertain notif-10" {
		t.Fatalf("beside a malformed detail: %+v %v", got, err)
	}
	if _, err := store.ListInbox(ctx, InboxFilter{}); err != nil {
		t.Fatalf("list beside a malformed detail: %v", err)
	}
	// A trace pruned under the item: no caveat, no error.
	if _, err := store.db.ExecContext(ctx, `DELETE FROM delivery_traces WHERE trace_id = 'notif-0'`); err != nil {
		t.Fatal(err)
	}
	got, err := store.InboxItem(ctx, ids[0])
	if err != nil || got == nil || got.Delivery != "" || got.DeliveryWarning != "" {
		t.Fatalf("after pruning: %+v %v", got, err)
	}
}

// A received ask's delivery_uncertain stage outlives the records window
// while its record can still be created again, so a repeat answers it the
// same; the record's other stages, and a stage with no record, are swept
// as ever (#1435 review).
func TestRetentionKeepsAReceivedAsksDoubtWhileItsRecordLives(t *testing.T) {
	ctx := context.Background()
	store := newInboxStore(t)
	rec, _, err := store.CreateInbound(ctx, RemoteInbound{ID: "rq-1", Kind: "ask", FromMachine: "alpha", From: RemotePrincipal{PeerID: "p", DisplayName: "carol", Circle: "c"}, ToPeerID: "bob", Text: "x", CreatedAt: time.Now().Unix(), State: RemoteDispatching})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := store.OpenInboundUncertain(ctx, rec.ID, RemoteDispatching, "bob"); err != nil || !ok {
		t.Fatalf("open uncertain: %v %v", ok, err)
	}
	for _, trace := range []string{"rq-1", "gone"} {
		if err := store.RecordTrace(ctx, trace, "ask", "routed", "ok", trace, "bob", "", nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.RecordTrace(ctx, "gone", "ask", StageDeliveryUncertain, "uncertain", "gone", "bob", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Sweep(ctx, RetentionPolicy{Content: time.Hour, Records: time.Hour}, time.Now().Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	stages := func(id string) []string {
		rows, _ := store.StagesFor(ctx, id)
		var out []string
		for _, r := range rows {
			out = append(out, r.Stage)
		}
		return out
	}
	if got := stages("rq-1"); len(got) != 1 || got[0] != StageDeliveryUncertain {
		t.Fatalf("rq-1 stages %v, want only its doubt kept", got)
	}
	if got := stages("gone"); len(got) != 0 {
		t.Fatalf("gone stages %v, want swept", got)
	}
}

// The same push outcome again (more refs for a message already shown) keeps
// the push's time, which reconnect catch-up reads as its cutoff; a new
// outcome (another status or rendering) takes the new time (#1444).
func TestTheSamePushAgainKeepsItsTime(t *testing.T) {
	ctx := context.Background()
	store := newInboxStore(t)
	item := &InboxItem{Kind: "notify", TraceID: "n-1", TraceKind: "notify", Text: "ship it"}
	if err := store.InsertInboxItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	push := func(p InboxPush) string {
		t.Helper()
		if err := store.RecordInboxPush(ctx, item.ID, p); err != nil {
			t.Fatal(err)
		}
		got, err := store.InboxItem(ctx, item.ID)
		if err != nil || len(got.Pushes) != 1 {
			t.Fatalf("pushes %v, %v", got, err)
		}
		return got.Pushes[0].TS
	}
	first := push(InboxPush{Surface: "telegram", Status: PushPushed, SurfaceRef: "501", TS: "2099-01-01T00:00:00.000Z"})
	if again := push(InboxPush{Surface: "telegram", Status: PushPushed, SurfaceRef: "501", Refs: []string{"503"}, TS: "2099-01-02T00:00:00.000Z"}); again != first {
		t.Fatalf("more refs moved the push time %s to %s", first, again)
	}
	if found, _ := store.InboxItemBySurfaceRef(ctx, "telegram", "503"); found == nil || found.ID != item.ID {
		t.Fatalf("the added ref finds %v", found)
	}
	if moved := push(InboxPush{Surface: "telegram", Status: PushPushed, SurfaceRef: "601", TS: "2099-01-03T00:00:00.000Z"}); moved == first {
		t.Fatal("a new rendering kept the old time")
	}
	if moved := push(InboxPush{Surface: "telegram", Status: PushFailed, SurfaceRef: "601", TS: "2099-01-04T00:00:00.000Z"}); moved != "2099-01-04T00:00:00.000Z" {
		t.Fatalf("a new status kept time %s", moved)
	}
}

// A read receipt is recorded on the send's trace in the same transaction,
// from the human to the recipient, under the kind the trace began as: an
// ask the human sent that became mail stays its ask on the Wire (#1484).
func TestAReadReceiptIsTheSendsDelivery(t *testing.T) {
	ctx := context.Background()
	store := newInboxStore(t)
	for _, c := range []struct{ trace, kind string }{{"notif-1", "notify"}, {"ask-1", "ask"}} {
		item := &InboxItem{Direction: InboxOut, Kind: c.kind, TraceID: c.trace, TraceKind: c.kind, CorrelationID: c.trace, FromPeerID: "repow-h", FromName: "human", ToPeerID: "remote:beta:bob", ToName: "bob@beta", Text: "hi"}
		if err := store.InsertInboxItem(ctx, item); err != nil {
			t.Fatal(err)
		}
		if err := store.RecordTrace(ctx, c.trace, c.kind, "created", "ok", c.trace, "remote:beta:bob", "repow-h", nil); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := store.OutboundAskToMail(ctx, "ask-1"); err != nil || n != 1 {
		t.Fatalf("to mail: %d %v", n, err)
	}
	for trace, kind := range map[string]string{"notif-1": "notify", "ask-1": "ask"} {
		if _, changed, err := store.MarkOutboundRead(ctx, trace); err != nil || !changed {
			t.Fatalf("%s: read %v %v", trace, changed, err)
		}
		if _, changed, _ := store.MarkOutboundRead(ctx, trace); changed {
			t.Fatalf("%s: a repeated receipt changed it", trace)
		}
		rows, err := store.StagesFor(ctx, trace)
		if err != nil {
			t.Fatal(err)
		}
		var got []TraceRow
		for _, r := range rows {
			if r.Stage == StageRecipientRead {
				got = append(got, r)
			}
		}
		if len(got) != 1 || got[0].Kind != kind || got[0].PeerID != "remote:beta:bob" || got[0].FromPeerID != "repow-h" {
			t.Fatalf("%s receipt stages = %+v", trace, got)
		}
	}
}
