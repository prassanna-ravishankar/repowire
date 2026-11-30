package state

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// walkBefore pages a newest-first list with Before and returns every id in
// the order seen, checking no page repeats one.
func walkBefore(t *testing.T, limit int, list func(before *PageCursor, limit int) ([]PageCursor, error)) []string {
	t.Helper()
	var ids []string
	var before *PageCursor
	for pages := 0; ; pages++ {
		if pages > 50 {
			t.Fatal("no end")
		}
		rows, err := list(before, limit)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
		if len(rows) < limit {
			return ids
		}
		last := rows[len(rows)-1]
		before = &last
	}
}

// Ties on created_at (the milliseconds can repeat) are broken by id, the same
// way the list orders, so every row is seen once.
func TestInboxAndMessagesPageWithBefore(t *testing.T) {
	ctx := context.Background()
	store := newInboxStore(t)
	stamps := []string{"2026-11-30T01:00:00.000Z", "2026-11-30T02:00:00.000Z", "2026-11-30T02:00:00.000Z", "2026-11-30T02:00:00.000Z", "2026-11-30T03:00:00.000Z"}
	for i, ts := range stamps {
		if err := store.InsertInboxItem(ctx, &InboxItem{Kind: "notify", FromName: "a", Text: fmt.Sprint(i), CreatedAt: ts}); err != nil {
			t.Fatal(err)
		}
		if err := store.InsertPeerMessage(ctx, &PeerMessage{Kind: MessageNotify, PeerID: "repow-b", Text: fmt.Sprint(i), CreatedAt: ts}); err != nil {
			t.Fatal(err)
		}
	}
	inbox := func(before *PageCursor, limit int) ([]PageCursor, error) {
		items, err := store.ListInbox(ctx, InboxFilter{Limit: limit, Before: before})
		var out []PageCursor
		for _, it := range items {
			out = append(out, PageCursor{At: it.CreatedAt, ID: it.ID})
		}
		return out, err
	}
	messages := func(before *PageCursor, limit int) ([]PageCursor, error) {
		msgs, err := store.ListPeerMessages(ctx, PeerMessageFilter{PeerID: "repow-b", Limit: limit, Before: before})
		var out []PageCursor
		for _, m := range msgs {
			out = append(out, PageCursor{At: m.CreatedAt, ID: m.ID})
		}
		return out, err
	}
	for name, list := range map[string]func(*PageCursor, int) ([]PageCursor, error){"inbox": inbox, "messages": messages} {
		all, err := list(nil, 100)
		if err != nil || len(all) != len(stamps) {
			t.Fatalf("%s: %d rows, %v", name, len(all), err)
		}
		var want []string
		for _, r := range all {
			want = append(want, r.ID)
		}
		for _, limit := range []int{1, 2, 3} {
			if got := walkBefore(t, limit, list); strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("%s limit %d: %v, want %v", name, limit, got, want)
			}
		}
	}
	if _, err := store.ListInbox(ctx, InboxFilter{Surface: "telegram", Before: &PageCursor{At: "x", ID: "y"}}); err == nil {
		t.Fatal("a cursor on a surface's list must be refused")
	}
}
