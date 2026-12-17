package service

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

// warner is an Undelivered socket that reports every ask it is shown as
// lost (expired), running during first, and records each warning.
func warner(t *testing.T, during func(), warned *[]string) Undelivered {
	t.Helper()
	return Undelivered{
		Lost: func(_ context.Context, asks []*Ask) (map[string]string, error) {
			if during != nil {
				during()
			}
			out := map[string]string{}
			for _, a := range asks {
				out[a.CorrelationID] = "expired"
			}
			return out, nil
		},
		Warned: func(_ context.Context, a *Ask, reason string) {
			*warned = append(*warned, a.CorrelationID+":"+reason)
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

// A warning read under one assignment never marks the next: a hand-off
// between the read and the mark leaves the new holder unwarned (#1470).
func TestAStaleWarningNeverMarksANewAssignment(t *testing.T) {
	ctx := context.Background()
	tr := NewAskTracker(0)
	cid := openAskTo(t, tr, "repow-1-beta")
	var warned []string
	tr.SetUndelivered(warner(t, func() {
		if _, err := tr.Claim(cid); err != nil {
			t.Error(err)
		}
		defer tr.Release(cid)
		if _, _, err := tr.Delegate(ctx, cid, DelegateParams{By: "repow-1-beta", To: "repow-1-gamma", ToName: "gamma"}); err != nil {
			t.Error(err)
		}
	}, &warned))
	tr.NoteUndelivered(ctx, cid)
	if len(warned) != 0 || tr.UndeliveredReason(cid) != "" {
		t.Fatalf("a stale read warned the new holder's assignment: %v %q", warned, tr.UndeliveredReason(cid))
	}
}

// Nor a retried hand-off: an undone and repeated delegation returns the ask
// to the same holder under a new generation, which a read under the old one
// never warns.
func TestAStaleWarningNeverMarksARetriedHandOff(t *testing.T) {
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
	var warned []string
	tr.SetUndelivered(warner(t, func() {
		if _, err := tr.Claim(cid); err != nil {
			t.Fatal(err)
		}
		undone := tr.UndoDelegation(ctx, cid, hop)
		tr.Release(cid)
		if !undone {
			t.Fatal("undo")
		}
		delegate()
	}, &warned))
	tr.NoteUndelivered(ctx, cid)
	if ask, _ := tr.Get(cid); ask == nil || ask.ToPeerID != "repow-1-gamma" || len(warned) != 0 || tr.UndeliveredReason(cid) != "" {
		t.Fatalf("a read under generation %d warned generation %d: %+v %v", hop.Generation, ask.Generation, ask, warned)
	}
}

// A warning ends the wait it arrives in and never closes the ask: the ask
// stays open, a later wait waits on for a late reply while still showing the
// warning, and that reply closes the ask as usual (#1470).
func TestAWarningEndsTheWaitItArrivesInAndTheAskStaysOpen(t *testing.T) {
	ctx := context.Background()
	tr := NewAskTracker(0)
	cid := openAskTo(t, tr, "repow-1-beta")
	var warned []string
	tr.SetUndelivered(warner(t, nil, &warned))
	start := time.Now()
	if ask, err := tr.WaitForResolution(ctx, cid, 5*time.Second, true); err != nil || ask != nil {
		t.Fatalf("first wait = %+v %v, want pending", ask, err)
	}
	if time.Since(start) > 2*time.Second || tr.UndeliveredReason(cid) != "expired" || len(warned) != 1 {
		t.Fatalf("the first wait was not ended by the warning: %v, %q, %v", time.Since(start), tr.UndeliveredReason(cid), warned)
	}
	start = time.Now()
	if ask, _ := tr.WaitForResolution(ctx, cid, 200*time.Millisecond, true); ask != nil || time.Since(start) < 150*time.Millisecond {
		t.Fatalf("a wait with the warning standing did not wait on: %+v after %v", ask, time.Since(start))
	}
	if tr.UndeliveredReason(cid) != "expired" {
		t.Fatal("the warning stopped showing while still true")
	}
	if ask, _ := tr.Get(cid); ask == nil || ask.Closed {
		t.Fatalf("the warning closed the ask: %+v", ask)
	}
	reply := "late, but here"
	done := make(chan *Ask, 1)
	go func() { a, _ := tr.WaitForResolution(ctx, cid, 5*time.Second, true); done <- a }()
	time.Sleep(50 * time.Millisecond)
	if _, ok := tr.Resolve(ctx, cid, "acked", &reply, nil); !ok {
		t.Fatal("the late reply was refused")
	}
	if got := <-done; got == nil || got.CloseReason != "acked" || got.ReplyText == nil || *got.ReplyText != reply {
		t.Fatalf("the late reply closed the ask as %+v", got)
	}
	if len(warned) != 1 {
		t.Fatalf("warned %v, want once", warned)
	}
}

// A hand-off clears the warning: the new holder's copy is a new one.
func TestAHandOffClearsTheWarning(t *testing.T) {
	ctx := context.Background()
	tr := NewAskTracker(0)
	cid := openAskTo(t, tr, "repow-1-beta")
	var warned []string
	tr.SetUndelivered(warner(t, nil, &warned))
	tr.NoteUndelivered(ctx, cid)
	if tr.UndeliveredReason(cid) != "expired" {
		t.Fatal("not warned")
	}
	tr.SetUndelivered(Undelivered{})
	if _, err := tr.Claim(cid); err != nil {
		t.Fatal(err)
	}
	_, _, err := tr.Delegate(ctx, cid, DelegateParams{By: "repow-1-beta", To: "repow-1-gamma", ToName: "gamma"})
	tr.Release(cid)
	if err != nil {
		t.Fatal(err)
	}
	if got := tr.UndeliveredReason(cid); got != "" {
		t.Fatalf("the new holder's assignment reads %q", got)
	}
}

// A warning arriving while the asker waits wakes it at once.
func TestAWarningWakesAWaitingAsker(t *testing.T) {
	ctx := context.Background()
	tr := NewAskTracker(0)
	cid := openAskTo(t, tr, "repow-1-beta")
	var warned []string
	var lost atomic.Bool
	u := warner(t, nil, &warned)
	inner := u.Lost
	u.Lost = func(ctx context.Context, asks []*Ask) (map[string]string, error) {
		if !lost.Load() {
			return nil, nil
		}
		return inner(ctx, asks)
	}
	tr.SetUndelivered(u)
	done := make(chan time.Duration, 1)
	start := time.Now()
	go func() { _, _ = tr.WaitForResolution(ctx, cid, 5*time.Second, true); done <- time.Since(start) }()
	time.Sleep(50 * time.Millisecond)
	lost.Store(true) // the queue gives the copy up
	tr.NoteUndelivered(ctx, cid)
	select {
	case d := <-done:
		if d > 2*time.Second {
			t.Fatalf("woke after %v", d)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the waiting asker was not woken")
	}
}

// The timeout is the only closer: a warned ask with a default still closes
// with its default at the timeout, not undelivered, and a warned ask the
// tracker ages out closes as any other does.
func TestTheTimeoutIsTheOnlyCloser(t *testing.T) {
	ctx := context.Background()
	tr := NewAskTracker(0)
	cid := openAskTo(t, tr, "repow-1-beta")
	var warned []string
	tr.SetUndelivered(warner(t, nil, &warned))
	tr.NoteUndelivered(ctx, cid)
	def := "go ahead"
	if _, err := tr.WaitForAnswer(ctx, cid, 50*time.Millisecond, &Answer{Outcome: "answered", Text: &def}); err != nil {
		t.Fatalf("WaitForAnswer: %v", err)
	}
	if ask, _ := tr.Get(cid); ask == nil || !ask.Closed || ask.CloseReason == CloseUndelivered {
		t.Fatalf("ask = %+v, want closed by its default", ask)
	}
	for _, read := range []func(){
		func() { _, _ = tr.PendingForPeer(ctx, "repow-1-beta", -1, "inbound") },
		func() { tr.EvictExpired(ctx) },
	} {
		other := openAskTo(t, tr, "repow-1-beta")
		tr.NoteUndelivered(ctx, other)
		read()
		if ask, ok := tr.Get(other); ok && ask.Closed && ask.CloseReason == CloseUndelivered {
			t.Fatalf("a read closed a warned ask undelivered: %+v", ask)
		}
	}
}

// A fan-out's status notes all its children in one read, and shows each
// warned child still pending, with its reason.
func TestAFanOutNotesItsChildrenTogether(t *testing.T) {
	ctx := context.Background()
	tr := NewAskTracker(0)
	a, b := openAskTo(t, tr, "repow-1-beta"), openAskTo(t, tr, "repow-1-gamma")
	var warned []string
	reads := 0
	tr.SetUndelivered(warner(t, func() { reads++ }, &warned))
	m := NewAskManyTracker(tr)
	p := m.Create("asker", "there?", 60)
	m.AddChild(p.ParentID, AskManyChild{PeerName: "beta", CorrelationID: &a})
	m.AddChild(p.ParentID, AskManyChild{PeerName: "gamma", CorrelationID: &b})
	if !m.Exists(p.ParentID) || reads != 0 {
		t.Fatalf("Exists read %d times", reads)
	}
	status, _ := m.Status(ctx, p.ParentID, time.Time{})
	if reads != 1 || len(warned) != 2 {
		t.Fatalf("reads = %d, warned = %v, want one read warning both", reads, warned)
	}
	counts, _ := status["rollup"].(map[string]int)
	children, _ := status["children"].([]map[string]any)
	if counts["pending"] != 2 || counts["undelivered"] != 2 || len(children) != 2 || children[0]["undelivered"] != "expired" || children[0]["status"] != "pending" {
		t.Fatalf("status = %+v", status)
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

// Every waiter sees a warning arrive: two waits on one ask both end early
// (Codex review of #1502).
func TestEveryWaiterSeesTheWarningArrive(t *testing.T) {
	ctx := context.Background()
	tr := NewAskTracker(0)
	cid := openAskTo(t, tr, "repow-1-beta")
	var lost atomic.Bool
	var warned []string
	u := warner(t, nil, &warned)
	inner := u.Lost
	u.Lost = func(ctx context.Context, asks []*Ask) (map[string]string, error) {
		if !lost.Load() {
			return nil, nil
		}
		return inner(ctx, asks)
	}
	tr.SetUndelivered(u)
	done := make(chan time.Duration, 2)
	start := time.Now()
	for range 2 {
		go func() { _, _ = tr.WaitForResolution(ctx, cid, 5*time.Second, true); done <- time.Since(start) }()
	}
	waitFor(t, "both waits", func() bool { tr.mu.Lock(); defer tr.mu.Unlock(); return tr.asks[cid].pullWaiters == 2 })
	lost.Store(true)
	tr.NoteUndelivered(ctx, cid)
	for range 2 {
		if d := <-done; d > 3*time.Second {
			t.Fatalf("a waiter did not see the warning arrive: %v", d)
		}
	}
}

// The wait is in pull before its opening check: a reply during the check is
// held for the wait, never also pushed (Codex review of #1502).
func TestAReplyDuringTheOpeningCheckGoesToTheWait(t *testing.T) {
	ctx := context.Background()
	tr := NewAskTracker(0)
	cid := openAskTo(t, tr, "repow-1-beta")
	reply := "here"
	var delivery string
	tr.SetUndelivered(Undelivered{Lost: func(context.Context, []*Ask) (map[string]string, error) {
		if closed, ok := tr.Resolve(ctx, cid, "acked", &reply, nil); ok {
			delivery = closed.ReplyDelivery
		}
		return nil, nil
	}})
	ask, err := tr.WaitForResolution(ctx, cid, time.Second, true)
	if err != nil || ask == nil || ask.ReplyText == nil || *ask.ReplyText != reply {
		t.Fatalf("wait = %+v %v, want the reply", ask, err)
	}
	if delivery != "pull" {
		t.Fatalf("the reply closed the ask in %q delivery, want pull (held for the wait)", delivery)
	}
}

// A warning clears only once its holder is shown to have the ask (a reminder
// reached it): a read that names nothing, or fails, leaves it standing (Codex
// review of #1502).
func TestAWarningClearsOnlyOnEvidenceTheHolderHasTheAsk(t *testing.T) {
	ctx := context.Background()
	tr := NewAskTracker(0)
	cid := openAskTo(t, tr, "repow-1-beta")
	var answer atomic.Value
	answer.Store("expired")
	tr.SetUndelivered(Undelivered{Lost: func(context.Context, []*Ask) (map[string]string, error) {
		switch a := answer.Load().(string); a {
		case "none":
			return nil, nil
		case "error":
			return nil, errors.New("trace read failed")
		default:
			return map[string]string{cid: a}, nil
		}
	}})
	tr.NoteUndelivered(ctx, cid)
	if tr.UndeliveredReason(cid) != "expired" {
		t.Fatal("not warned")
	}
	for _, a := range []string{"none", "error"} {
		answer.Store(a)
		tr.NoteUndelivered(ctx, cid)
		if tr.UndeliveredReason(cid) != "expired" {
			t.Fatalf("a read answering %q cleared the warning", a)
		}
	}
	answer.Store(AskTaken)
	tr.NoteUndelivered(ctx, cid)
	if got := tr.UndeliveredReason(cid); got != "" {
		t.Fatalf("still warned %q after the holder had the ask", got)
	}
}

// A read taken under an earlier assignment never clears a warning on the
// newer one: the clearing is by generation, as the warning is.
func TestAStaleReadNeverClearsANewerWarning(t *testing.T) {
	ctx := context.Background()
	tr := NewAskTracker(0)
	cid := openAskTo(t, tr, "repow-1-beta")
	reads := 0
	tr.SetUndelivered(Undelivered{Lost: func(_ context.Context, asks []*Ask) (map[string]string, error) {
		reads++
		if reads > 1 {
			return map[string]string{cid: "expired"}, nil // the new holder's copy is lost
		}
		// While the first read is out, the ask moves on and its new holder
		// is warned.
		if _, err := tr.Claim(cid); err != nil {
			t.Fatal(err)
		}
		if _, _, err := tr.Delegate(ctx, cid, DelegateParams{To: "repow-1-gamma", ToName: "gamma"}); err != nil {
			t.Fatal(err)
		}
		tr.Release(cid)
		tr.NoteUndelivered(ctx, cid)
		return map[string]string{cid: AskTaken}, nil // the old holder had its copy
	}})
	tr.NoteUndelivered(ctx, cid)
	if got := tr.UndeliveredReason(cid); got != "expired" {
		t.Fatalf("warning = %q: a read of the old assignment cleared the new one's", got)
	}
}
