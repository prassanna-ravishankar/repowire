package service

import (
	"context"
	"errors"
	"github.com/repowire/repowire/daemon-go/config"
	"testing"
)

func TestCancellationAttributionBelongsOnlyToAcceptedTerminal(t *testing.T) {
	for _, operation := range []string{"close", "resolve"} {
		t.Run(operation, func(t *testing.T) {
			tr := NewAskTracker(0)
			cid := reg(t, tr, defaultAsk("human", "holder"))
			var events []AskSettled
			tr.SetOnSettled(func(ev AskSettled) { events = append(events, ev) })
			terminal := func(reason string, actor CancelAttribution) bool {
				if operation == "close" {
					_, ok := tr.Close(context.Background(), cid, reason, actor)
					return ok
				}
				_, ok := tr.Resolve(context.Background(), cid, reason, nil, nil, actor)
				return ok
			}
			tr.SetCloseGuard(func(*Ask, string) error { return errors.New("reject close") })
			if terminal("cancelled", CancelAttribution{By: "first", Reason: "rejected"}) {
				t.Fatal("guard rejection closed ask")
			}
			if len(events) != 0 {
				t.Fatalf("failed intent emitted events: %+v", events)
			}
			tr.SetCloseGuard(nil)
			accepted := CancelAttribution{By: "second", ByName: "second actor", Reason: "accepted"}
			if !terminal("cancelled", accepted) {
				t.Fatal("retry failed")
			}
			accepted.By = "mutated"
			if len(events) != 1 || events[0].Cancellation.By != "second" || events[0].Cancellation.Reason != "accepted" {
				t.Fatalf("accepted attribution: %+v", events)
			}
			if terminal("ack", CancelAttribution{By: "late"}) || len(events) != 1 {
				t.Fatal("later completion replaced first terminal")
			}
		})
	}
}

func TestOnlyCancellationAcceptsAttribution(t *testing.T) {
	tr := NewAskTracker(0)
	var events []AskSettled
	tr.SetOnSettled(func(ev AskSettled) { events = append(events, ev) })
	cid := reg(t, tr, defaultAsk("human", "holder"))
	if _, ok := tr.Close(context.Background(), cid, "ack", CancelAttribution{By: "wrong"}); !ok {
		t.Fatal("ack failed")
	}
	own := reg(t, tr, defaultAsk("human", "holder"))
	if _, ok := tr.Close(context.Background(), own, "cancelled"); !ok {
		t.Fatal("default cancel failed")
	}
	if len(events) != 2 || events[0].Cancellation != (CancelAttribution{}) || events[1].Cancellation != (CancelAttribution{}) {
		t.Fatalf("unexpected actor override: %+v", events)
	}
}

func TestCancellationRetryRecordsOnlyAcceptedActor(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{})
	ctx := context.Background()
	f.asks.SetOnSettled(f.inbox.AskSettled)
	cid, err := f.asks.Register(ctx, RegisterAskParams{FromPeerID: f.human.PeerID, FromPeerName: f.human.DisplayName, ToPeerID: f.alpha.PeerID, ToPeerName: f.alpha.DisplayName, Text: "review"})
	if err != nil {
		t.Fatal(err)
	}
	f.inbox.RecordOutbound(ctx, cid, f.alpha, "review", "", "", "")
	items, err := f.store.UnresolvedOutboundAsks(ctx, cid)
	if err != nil || len(items) != 1 {
		t.Fatalf("outbound: %+v %v", items, err)
	}
	id := items[0].ID
	f.asks.SetCloseGuard(func(*Ask, string) error { return errors.New("rejected") })
	if _, ok := f.asks.Close(ctx, cid, "cancelled", CancelAttribution{By: "first", ByName: "first actor", Reason: "stale intent"}); ok {
		t.Fatal("guard closed")
	}
	f.settle()
	item, err := f.store.InboxItem(ctx, id)
	if err != nil || item.Resolution != "" {
		t.Fatalf("failed intent recorded: %+v %v", item, err)
	}
	f.asks.SetCloseGuard(nil)
	if _, ok := f.asks.Close(ctx, cid, "cancelled", CancelAttribution{By: "second", ByName: "second actor", Reason: "accepted reason"}); !ok {
		t.Fatal("retry failed")
	}
	f.settle()
	item, err = f.store.InboxItem(ctx, id)
	if err != nil || item.Resolution != "closed" || item.ResolvedBy != "second" || item.ResolutionReason != "cancelled by second actor: accepted reason" {
		t.Fatalf("accepted outcome: %+v %v", item, err)
	}
	at := item.ResolvedAt
	if _, ok := f.asks.Resolve(ctx, cid, "ack", nil, nil); ok {
		t.Fatal("later completion replaced cancel")
	}
	f.settle()
	item, err = f.store.InboxItem(ctx, id)
	if err != nil || item.ResolvedAt != at || item.ResolvedBy != "second" {
		t.Fatalf("first terminal overwritten: %+v %v", item, err)
	}
}
