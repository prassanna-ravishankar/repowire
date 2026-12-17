package service

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

// settler is an Undelivered socket that reports every ask it is shown as
// lost (expired), running during first before it answers.
func settler(t *testing.T, during func(), closed *[]string) Undelivered {
	t.Helper()
	return Undelivered{
		Lost: func(_ context.Context, asks []*Ask) map[string]string {
			if during != nil {
				during()
			}
			out := map[string]string{}
			for _, a := range asks {
				out[a.CorrelationID] = "expired"
			}
			return out
		},
		Closed: func(_ context.Context, a *Ask, outcome string) {
			*closed = append(*closed, a.CorrelationID+":"+outcome)
		},
	}
}

func openAskTo(t *testing.T, tr *AskTracker, to proto.PeerID) string {
	t.Helper()
	cid, err := tr.Register(context.Background(), RegisterAskParams{FromPeerID: "repow-1-asker", FromPeerName: "asker", ToPeerID: to, ToPeerName: proto.DisplayName(to), Text: "there?"})
	if err != nil {
		t.Fatal(err)
	}
	return cid
}

// A settlement read under one assignment never closes the next: a hand-off
// between the read and the close keeps the ask open for its new holder
// (#1470).
func TestAStaleSettleNeverClosesANewAssignment(t *testing.T) {
	ctx := context.Background()
	tr := NewAskTracker(0)
	cid := openAskTo(t, tr, "repow-1-beta")
	var closed []string
	tr.SetUndelivered(settler(t, func() {
		if _, err := tr.Claim(cid); err != nil {
			t.Error(err)
		}
		defer tr.Release(cid)
		if _, _, err := tr.Delegate(ctx, cid, DelegateParams{By: "repow-1-beta", To: "repow-1-gamma", ToName: "gamma"}); err != nil {
			t.Error(err)
		}
	}, &closed))
	tr.SettleUndelivered(ctx, cid)
	if ask, _ := tr.Get(cid); ask == nil || ask.Closed || ask.ToPeerID != "repow-1-gamma" || len(closed) != 0 {
		t.Fatalf("a stale settle closed the new assignment: %+v %v", ask, closed)
	}
}

// The same holder under a new assignment is a new assignment too: a hand-off
// undone and made again (a retried delegation) gets a fresh generation, and
// a settle read under the old one never closes it.
func TestAStaleSettleNeverClosesARetriedHandOff(t *testing.T) {
	ctx := context.Background()
	tr := NewAskTracker(0)
	cid := openAskTo(t, tr, "repow-1-beta")
	delegate := func() Delegation {
		t.Helper()
		if _, err := tr.Claim(cid); err != nil {
			t.Fatal(err)
		}
		defer tr.Release(cid)
		_, hop, err := tr.Delegate(ctx, cid, DelegateParams{To: "repow-1-gamma", ToName: "gamma"})
		if err != nil {
			t.Fatal(err)
		}
		return hop
	}
	hop := delegate()
	var closed []string
	tr.SetUndelivered(settler(t, func() {
		if _, err := tr.Claim(cid); err != nil {
			t.Fatal(err)
		}
		undone := tr.UndoDelegation(ctx, cid, hop)
		tr.Release(cid)
		if !undone {
			t.Fatal("undo")
		}
		delegate()
	}, &closed))
	tr.SettleUndelivered(ctx, cid)
	if ask, _ := tr.Get(cid); ask == nil || ask.Closed || ask.ToPeerID != "repow-1-gamma" || len(closed) != 0 {
		t.Fatalf("a settle read under generation %d closed generation %d: %+v %v", hop.Generation, ask.Generation, ask, closed)
	}
}

// Nor while a reply or hand-off holds the ask's claim: once it lets go
// without settling the ask, the next read closes it undelivered.
func TestAClaimedAskSettlesOnceItsClaimIsReleased(t *testing.T) {
	ctx := context.Background()
	tr := NewAskTracker(0)
	cid := openAskTo(t, tr, "repow-1-beta")
	var closed []string
	tr.SetUndelivered(settler(t, nil, &closed))
	if _, err := tr.Claim(cid); err != nil {
		t.Fatal(err)
	}
	tr.SettleUndelivered(ctx, cid)
	if ask, _ := tr.Get(cid); ask == nil || ask.Closed {
		t.Fatalf("a claimed ask settled: %+v", ask)
	}
	tr.Release(cid)
	if open, _ := tr.PendingForPeer(ctx, "repow-1-beta", -1, "inbound"); len(open) != 0 {
		t.Fatalf("the holder is still reminded of an ask never handed to it: %+v", open)
	}
	if ask, _ := tr.Get(cid); ask == nil || ask.CloseReason != CloseUndelivered || len(closed) != 1 || closed[0] != cid+":expired" {
		t.Fatalf("ask = %+v, closed = %v", ask, closed)
	}
}

// Every read that shows or waits on an open ask settles it first: a waiting
// asker hears undelivered at its timer, not a default; the age sweep closes
// it undelivered before it evicts; a fan-out's status reads it.
func TestEveryAskReadSettlesFirst(t *testing.T) {
	ctx := context.Background()
	reads := map[string]func(tr *AskTracker, cid string) string{
		"wait for answer": func(tr *AskTracker, cid string) string {
			ans, err := tr.WaitForAnswer(ctx, cid, 10*time.Millisecond, nil)
			if err != nil || ans.Message == nil {
				return ""
			}
			return *ans.Message
		},
		"wait for resolution": func(tr *AskTracker, cid string) string {
			ask, _ := tr.WaitForResolution(ctx, cid, 10*time.Millisecond, true)
			if ask == nil {
				return ""
			}
			return ask.CloseReason
		},
		"pending": func(tr *AskTracker, cid string) string {
			_, _ = tr.PendingForPeer(ctx, "repow-1-beta", -1, "inbound")
			ask, _ := tr.Get(cid)
			return ask.CloseReason
		},
		"fan-out status": func(tr *AskTracker, cid string) string {
			m := NewAskManyTracker(tr)
			p := m.Create("asker", "there?", 60)
			m.AddChild(p.ParentID, AskManyChild{PeerName: "beta", CorrelationID: &cid})
			_, _ = m.Status(ctx, p.ParentID, time.Time{})
			ask, _ := tr.Get(cid)
			return ask.CloseReason
		},
	}
	for name, read := range reads {
		t.Run(name, func(t *testing.T) {
			tr := NewAskTracker(0)
			cid := openAskTo(t, tr, "repow-1-beta")
			var closed []string
			tr.SetUndelivered(settler(t, nil, &closed))
			if got := read(tr, cid); got != CloseUndelivered || len(closed) != 1 {
				t.Fatalf("read = %q, closed = %v", got, closed)
			}
		})
	}
	// A copy lost while the asker waits: its timer settles it.
	for name, read := range map[string]func(tr *AskTracker, cid string) string{
		"wait for answer at its timer": reads["wait for answer"], "wait for resolution at its timer": reads["wait for resolution"],
	} {
		t.Run(name, func(t *testing.T) {
			tr := NewAskTracker(0)
			cid := openAskTo(t, tr, "repow-1-beta")
			var closed []string
			calls := 0
			u := settler(t, nil, &closed)
			lost := u.Lost
			u.Lost = func(ctx context.Context, asks []*Ask) map[string]string {
				if calls++; calls == 1 {
					return nil // not yet lost when the wait starts
				}
				return lost(ctx, asks)
			}
			tr.SetUndelivered(u)
			if got := read(tr, cid); got != CloseUndelivered || len(closed) != 1 || calls != 2 {
				t.Fatalf("read = %q, closed = %v, reads = %d", got, closed, calls)
			}
		})
	}
	t.Run("age sweep", func(t *testing.T) {
		tr := NewAskTracker(time.Millisecond)
		cid := openAskTo(t, tr, "repow-1-beta")
		var closed []string
		var seen *Ask
		tr.SetOnSettled(func(ev AskSettled) {
			if seen == nil {
				seen = ev.Ask
			}
		})
		tr.SetUndelivered(settler(t, nil, &closed))
		time.Sleep(5 * time.Millisecond)
		if n := tr.EvictExpired(ctx); n != 1 || len(closed) != 1 || seen == nil || seen.CloseReason != CloseUndelivered {
			t.Fatalf("evicted %d, closed %v, first close %+v (%s)", n, closed, seen, cid)
		}
	})
}

// A wait that times out while a reply holds the ask commits its default
// only once delivery is rechecked under its own claim: a reply that then
// fails leaves the asker hearing undelivered, not the default (Codex review
// of #1502).
func TestADeferredDefaultRechecksDelivery(t *testing.T) {
	ctx := context.Background()
	tr := NewAskTracker(0)
	cid := openAskTo(t, tr, "repow-1-beta")
	var closed []string
	var lostNow atomic.Bool
	u := settler(t, nil, &closed)
	lost := u.Lost
	u.Lost = func(ctx context.Context, asks []*Ask) map[string]string {
		if !lostNow.Load() {
			return nil
		}
		return lost(ctx, asks)
	}
	tr.SetUndelivered(u)
	if _, err := tr.Claim(cid); err != nil {
		t.Fatal(err)
	}
	answered := make(chan Answer, 1)
	go func() {
		ans, _ := tr.WaitForAnswer(ctx, cid, 20*time.Millisecond, nil)
		answered <- ans
	}()
	time.Sleep(100 * time.Millisecond) // the timer fired; its default waits on the claim
	lostNow.Store(true)
	tr.Release(cid) // the reply failed
	select {
	case ans := <-answered:
		if ans.Outcome != "cancelled" || ans.Message == nil || *ans.Message != CloseUndelivered {
			t.Fatalf("the asker heard %+v", ans)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the wait never returned")
	}
}

// A default whose commit waited on a claim checks delivery on a context of
// its own: the waiter leaving meanwhile does not let the default commit
// unchecked (Codex review of #1502).
func TestADeferredDefaultChecksAfterItsWaiterLeft(t *testing.T) {
	tr := NewAskTracker(0)
	cid := openAskTo(t, tr, "repow-1-beta")
	var closed []string
	u := settler(t, nil, &closed)
	lost := u.Lost
	u.Lost = func(ctx context.Context, asks []*Ask) map[string]string {
		if ctx.Err() != nil {
			return nil // a store read on a cancelled context fails
		}
		return lost(ctx, asks)
	}
	if _, err := tr.Claim(cid); err != nil {
		t.Fatal(err)
	}
	tr.SetUndelivered(u)
	ctx, leave := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = tr.WaitForAnswer(ctx, cid, 20*time.Millisecond, nil)
	}()
	time.Sleep(100 * time.Millisecond) // the timer fired; its default waits on the claim
	leave()
	<-done
	tr.Release(cid) // runs the deferred default
	deadline := time.Now().Add(3 * time.Second)
	for {
		ask, _ := tr.Get(cid)
		if ask != nil && ask.Closed {
			if ask.CloseReason != CloseUndelivered {
				t.Fatalf("ask = %+v, want undelivered, not a default", ask)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the deferred default never ran")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A fan-out's status settles all its children in one read.
func TestAFanOutSettlesItsChildrenTogether(t *testing.T) {
	ctx := context.Background()
	tr := NewAskTracker(0)
	a, b := openAskTo(t, tr, "repow-1-beta"), openAskTo(t, tr, "repow-1-gamma")
	var closed []string
	reads := 0
	u := settler(t, func() { reads++ }, &closed)
	tr.SetUndelivered(u)
	m := NewAskManyTracker(tr)
	p := m.Create("asker", "there?", 60)
	m.AddChild(p.ParentID, AskManyChild{PeerName: "beta", CorrelationID: &a})
	m.AddChild(p.ParentID, AskManyChild{PeerName: "gamma", CorrelationID: &b})
	if !m.Exists(p.ParentID) || reads != 0 {
		t.Fatalf("Exists read %d times", reads)
	}
	_, _ = m.Status(ctx, p.ParentID, time.Time{})
	if reads != 1 || len(closed) != 2 {
		t.Fatalf("reads = %d, closed = %v, want one read closing both", reads, closed)
	}
}

// A receipt already waiting wins over the timeout or cancellation that raced
// it: the runtime's acceptance is never dropped (Codex review of #1502).
func TestABufferedReceiptWinsOverCancellation(t *testing.T) {
	tr := NewWebSocketTransport()
	for name, run := range map[string]func(wait func(context.Context, time.Duration) map[string]any) map[string]any{
		"cancelled": func(wait func(context.Context, time.Duration) map[string]any) map[string]any {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return wait(ctx, time.Hour)
		},
		"timed out": func(wait func(context.Context, time.Duration) map[string]any) map[string]any {
			return wait(context.Background(), 0)
		},
	} {
		for i := range 200 { // select picks among ready cases at random
			id := fmt.Sprintf("d-%s-%d", name, i)
			wait, _ := tr.ExpectDeliveryAck("repow-1-b", id)
			tr.ResolveDeliveryAck("repow-1-b", id, map[string]any{"status": "accepted"})
			if got := run(wait); got == nil || got["status"] != "accepted" {
				t.Fatalf("%s: wait = %v, want the buffered receipt", name, got)
			}
		}
	}
}
