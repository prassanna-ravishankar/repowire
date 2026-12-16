package hub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/repowire/repowire/daemon-go/internal/statetest"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// newUndeliveredRig is the delegate rig with traces in the store, as the
// daemon runs, and the tracker's read deps wired, so settlement runs.
func newUndeliveredRig(t *testing.T, queueTTL float64, peers ...*proto.Peer) *delegateRig {
	return newUndeliveredRigAged(t, queueTTL, time.Hour, peers...)
}

func newUndeliveredRigAged(t *testing.T, queueTTL float64, askTTL time.Duration, peers ...*proto.Peer) *delegateRig {
	t.Helper()
	store := statetest.NewStore(t, filepath.Join(t.TempDir(), "state.db"))
	reg := newAskFakeRegistry(peers...)
	wire := newRecordingTransport()
	asks := service.NewAskTracker(askTTL)
	messages := service.NewMessages(store)
	delivery := service.NewPeerDelivery(reg, service.NewMessageRouter(wire, nil), wire, asks, store).WithMessages(messages).WithQueueConfig(queueTTL, 10)
	h := &Hub{deliveryTraces: store}
	h.WithReadDeps(asks, store)
	h.WithAskLifecycle(asks, delivery, reg)
	mux := http.NewServeMux()
	h.registerAskLifecycleRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &delegateRig{srv: srv, asks: asks, wire: wire, messages: messages, store: store, traces: &stageTracer{}, reg: reg, h: h}
}

func (r *delegateRig) stagesFor(t *testing.T, cid string) []state.TraceRow {
	t.Helper()
	rows, err := r.store.StagesFor(context.Background(), cid)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func lastStage(rows []state.TraceRow, stage string) *state.TraceRow {
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].Stage == stage {
			return &rows[i]
		}
	}
	return nil
}

// busyInPane is a pane peer mid-turn: an ask to it waits in its queue.
func busyInPane(p *proto.Peer) *proto.Peer {
	p = inPane(p)
	p.Status = proto.StatusBusy
	return p
}

// With the queue's TTL shorter than the ask's, a copy that expires before
// its busy holder takes it closes the ask as undelivered: the holder's
// reminder never shows it, a waiting asker hears it when its wait wakes, and
// the trace says how the copy left (#1438).
func TestAnAskWhoseQueuedCopyExpiresClosesUndelivered(t *testing.T) {
	ctx := context.Background()
	alpha, beta := alphaPeer(), busyInPane(betaPeer())
	r := newUndeliveredRig(t, 0.3, alpha, beta)

	// A waiter that nothing else wakes settles its own ask when its wait ends.
	cid := r.ask(t, alpha, beta, "still there?")
	if rows, _ := r.store.ListDeliveries(ctx, string(beta.PeerID), 10, time.Time{}); len(rows) != 1 {
		t.Fatalf("queued %d copies", len(rows))
	}
	start := time.Now()
	got, err := r.asks.WaitForResolution(ctx, cid, time.Second, true)
	if err != nil || got == nil || !got.Closed || got.CloseReason != service.CloseUndelivered {
		t.Fatalf("wait = %+v %v", got, err)
	}
	if waited := time.Since(start); waited > 3*time.Second {
		t.Fatalf("the wait took %s", waited)
	}
	rows := r.stagesFor(t, cid)
	if expired := lastStage(rows, "expired"); expired == nil || expired.PeerID != string(beta.PeerID) || expired.Status != "fail" {
		t.Fatalf("expired stage = %+v in %+v", expired, rows)
	}
	if closed := lastStage(rows, "closed"); closed == nil || closed.Detail["close_reason"] != service.CloseUndelivered || closed.Detail["queue_outcome"] != "expired" {
		t.Fatalf("closed stage = %+v", closed)
	}

	// The holder's reminder settles it first, and wakes a waiter at once.
	// The reminder shows it while its copy waits; that read also runs the
	// rate-limited sweep, so the next one settles on its own.
	cid = r.ask(t, alpha, beta, "and now?")
	if open, _ := r.asks.PendingForPeer(ctx, beta.PeerID, 10, "inbound"); len(open) != 1 {
		t.Fatalf("the reminder shows %d asks while the copy waits", len(open))
	}
	answered := make(chan service.Answer, 1)
	go func() {
		a, _ := r.asks.WaitForAnswer(ctx, cid, time.Minute, nil)
		answered <- a
	}()
	time.Sleep(500 * time.Millisecond)
	open, err := r.asks.PendingForPeer(ctx, beta.PeerID, 10, "inbound")
	if err != nil || len(open) != 0 {
		t.Fatalf("the reminder shows %d asks: %v", len(open), err)
	}
	select {
	case a := <-answered:
		if a.Outcome != "cancelled" || a.Message == nil || *a.Message != service.CloseUndelivered {
			t.Fatalf("waiter heard %+v", a)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the waiter was not woken")
	}
}

// A copy dropped because its ask moved, or because the ask was cancelled,
// never settles it: a moved ask stays open for its new holder, and a
// cancelled one stays cancelled.
func TestACopyDroppedByAMoveOrACancelLeavesTheAskAlone(t *testing.T) {
	ctx := context.Background()
	alpha, beta, gamma := alphaPeer(), busyInPane(betaPeer()), gammaPeer()
	r := newUndeliveredRig(t, 3600, alpha, beta, gamma)

	moved := r.ask(t, alpha, beta, "who owns it?")
	if res, err := r.h.reassignAsk(ctx, moved, "gamma", "owner"); err != nil || res.DroppedQueued != 1 {
		t.Fatalf("reassign: %+v %v", res, err)
	}
	cancelled := r.ask(t, alpha, beta, "still needed?")
	// The close drops the copy itself (reason closed), before the cancel's
	// own sweep finds anything.
	if res, err := r.h.cancelAsk(ctx, operator, cancelled, "no"); err != nil || res.Action != "cancel" {
		t.Fatalf("cancel: %+v %v", res, err)
	}
	for _, cid := range []string{moved, cancelled} {
		if dropped := lastStage(r.stagesFor(t, cid), "dropped"); dropped == nil || dropped.PeerID != string(beta.PeerID) {
			t.Fatalf("%s: no dropped stage for beta", cid)
		}
	}
	// Every read that settles runs.
	if open, _ := r.asks.PendingForPeer(ctx, gamma.PeerID, 10, "inbound"); len(open) != 1 || open[0].CorrelationID != moved {
		t.Fatalf("gamma's open asks = %+v", open)
	}
	if got, _ := r.asks.WaitForResolution(ctx, moved, 10*time.Millisecond, false); got != nil {
		t.Fatalf("the moved ask closed: %+v", got)
	}
	r.asks.EvictExpired(ctx)
	if ask, _ := r.asks.Get(moved); ask == nil || ask.Closed {
		t.Fatalf("moved ask = %+v", ask)
	}
	if ask, _ := r.asks.Get(cancelled); ask == nil || ask.CloseReason != "cancelled" {
		t.Fatalf("cancelled ask = %+v", ask)
	}
}

// A copy its holder was handed never closes the ask when its row goes
// later: one taken from the queue (dequeued), and a live delivery whose
// replay copy then expires (#1366's one delivery id for both).
func TestACopyItsHolderHadNeverClosesTheAsk(t *testing.T) {
	ctx := context.Background()
	alpha, beta, gamma := alphaPeer(), busyInPane(betaPeer()), inPane(gammaPeer())
	r := newUndeliveredRig(t, 0.3, alpha, beta, gamma)

	taken := r.ask(t, alpha, beta, "taken?")
	rows, _ := r.store.ListDeliveries(ctx, string(beta.PeerID), 10, time.Time{})
	if len(rows) != 1 {
		t.Fatalf("queued %d copies", len(rows))
	}
	if _, err := r.store.DeleteDelivery(ctx, rows[0].DeliveryID); err != nil {
		t.Fatal(err)
	}

	live := r.ask(t, alpha, gamma, "live?")
	if lastStage(r.stagesFor(t, live), "thread_input_accepted") == nil {
		t.Fatalf("not delivered live: %+v", r.stagesFor(t, live))
	}
	if _, err := r.store.EnqueueDelivery(ctx, state.QueuedDelivery{PeerID: string(gamma.PeerID), Kind: state.DeliveryAsk, CorrelationID: &live,
		FromPeerName: "alpha", ToPeerName: "gamma", Text: "live?"}, 0.3, 10, time.Time{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)

	for _, peer := range []proto.PeerID{beta.PeerID, gamma.PeerID} {
		if open, _ := r.asks.PendingForPeer(ctx, peer, 10, "inbound"); len(open) != 1 {
			t.Fatalf("%s's open asks = %+v", peer, open)
		}
	}
	if lastStage(r.stagesFor(t, live), "expired") == nil {
		t.Fatal("the replay copy's expiry was not recorded")
	}
	for _, cid := range []string{taken, live} {
		if ask, _ := r.asks.Get(cid); ask == nil || ask.Closed {
			t.Fatalf("%s = %+v", cid, ask)
		}
	}
}

// Each read of an ask settles it on its own, so none needs another to have
// run first: a wait that only looks, a wait that starts after the copy
// expired, a wait whose default would otherwise land, and the sweep any
// read of another peer's asks runs.
func TestEveryReadOfAnAskSettlesIt(t *testing.T) {
	ctx := context.Background()
	expiredAsk := func(t *testing.T) (*delegateRig, string) {
		t.Helper()
		alpha, beta, gamma := alphaPeer(), busyInPane(betaPeer()), gammaPeer()
		r := newUndeliveredRig(t, 0.2, alpha, beta, gamma)
		cid := r.ask(t, alpha, beta, "there?")
		time.Sleep(400 * time.Millisecond)
		return r, cid
	}
	undelivered := func(t *testing.T, r *delegateRig, cid string) {
		t.Helper()
		if ask, _ := r.asks.Get(cid); ask == nil || ask.CloseReason != service.CloseUndelivered {
			t.Fatalf("ask = %+v", ask)
		}
	}

	t.Run("a wait that only looks", func(t *testing.T) {
		r, cid := expiredAsk(t)
		if got, err := r.asks.WaitForResolution(ctx, cid, 0, false); err != nil || got == nil || got.CloseReason != service.CloseUndelivered {
			t.Fatalf("look = %+v %v", got, err)
		}
	})
	t.Run("a wait for an answer that starts after", func(t *testing.T) {
		r, cid := expiredAsk(t)
		start := time.Now()
		a, err := r.asks.WaitForAnswer(ctx, cid, 5*time.Second, nil)
		if err != nil || a.Outcome != "cancelled" || a.Message == nil || *a.Message != service.CloseUndelivered || time.Since(start) > time.Second {
			t.Fatalf("wait = %+v %v after %s", a, err, time.Since(start))
		}
	})
	t.Run("a wait whose default would land", func(t *testing.T) {
		alpha, beta := alphaPeer(), busyInPane(betaPeer())
		r := newUndeliveredRig(t, 0.2, alpha, beta)
		cid := r.ask(t, alpha, beta, "there?")
		a, err := r.asks.WaitForAnswer(ctx, cid, 600*time.Millisecond, nil)
		if err != nil || a.Outcome != "cancelled" || a.Message == nil || *a.Message != service.CloseUndelivered {
			t.Fatalf("wait = %+v %v", a, err)
		}
		undelivered(t, r, cid)
	})
	t.Run("the sweep another peer's read runs", func(t *testing.T) {
		r, cid := expiredAsk(t)
		if _, err := r.asks.PendingForPeer(ctx, gammaPeer().PeerID, 10, "inbound"); err != nil {
			t.Fatal(err)
		}
		undelivered(t, r, cid)
	})
}

// The settle socket judges an assignment, and closes only that one: an ask
// moved on after its old holder's copy expired stays open for the new
// holder, however stale the snapshot the socket read.
func TestAStaleSettleNeverClosesANewAssignment(t *testing.T) {
	ctx := context.Background()
	alpha, beta, gamma := alphaPeer(), busyInPane(betaPeer()), gammaPeer()
	r := newUndeliveredRig(t, 0.2, alpha, beta, gamma)
	cid := r.ask(t, alpha, beta, "who owns it?")
	time.Sleep(400 * time.Millisecond)
	if err := r.store.ExpireDeliveries(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	stale, _ := r.asks.Get(cid)
	if _, err := r.h.reassignAsk(ctx, cid, "gamma", "owner"); err != nil {
		t.Fatal(err)
	}
	r.h.settleUndelivered(ctx, []*service.Ask{stale})
	if ask, _ := r.asks.Get(cid); ask == nil || ask.Closed || ask.ToPeerID != gamma.PeerID {
		t.Fatalf("ask = %+v", ask)
	}
	// Nor while a reply or hand-off holds its claim.
	now, _ := r.asks.Get(cid)
	if _, err := r.asks.Claim(cid); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.asks.CloseUndeliveredIf(ctx, cid, now.Generation); ok {
		t.Fatal("closed under a claim")
	}
	r.asks.Release(cid)
	if _, ok := r.asks.CloseUndeliveredIf(ctx, cid, now.Generation); !ok {
		t.Fatal("the current assignment did not close")
	}
}

// A copy whose replay awaits its receipt is not judged until the receipt
// resolves, and a receipt that says the holder took it, traced under the
// copy's delivery id, counts as a hand-over: native acceptance wins over
// the expiry that came meanwhile.
func TestAReplayAwaitingItsReceiptWinsOverExpiry(t *testing.T) {
	ctx := context.Background()
	alpha, beta := alphaPeer(), busyInPane(betaPeer())
	r := newUndeliveredRig(t, 0.2, alpha, beta)
	cid := r.ask(t, alpha, beta, "taken?")
	rows, _ := r.store.ListDeliveries(ctx, string(beta.PeerID), 10, time.Time{})
	if len(rows) != 1 {
		t.Fatalf("queued %d copies", len(rows))
	}
	key := heldKey{beta.PeerID, rows[0].DeliveryID}
	r.h.holding.Store(key, (*websocket.Conn)(nil))
	time.Sleep(400 * time.Millisecond)
	if open, _ := r.asks.PendingForPeer(ctx, beta.PeerID, 10, "inbound"); len(open) != 1 {
		t.Fatalf("a held copy's ask settled: %d open", len(open))
	}
	if lastStage(r.stagesFor(t, cid), "expired") == nil {
		t.Fatal("the copy did not expire meanwhile")
	}
	recordDeliveryOutcome(ctx, r.store, rows[0].DeliveryID, "ask", string(beta.PeerID), string(alpha.PeerID), "ws_replay", map[string]any{"status": "accepted"})
	r.h.holding.Delete(key)
	if open, _ := r.asks.PendingForPeer(ctx, beta.PeerID, 10, "inbound"); len(open) != 1 {
		t.Fatalf("a taken copy's ask settled: %d open", len(open))
	}
}

// When the ask's own age and its copy's expiry both pass before the next
// read, the ask closes undelivered before the age sweep removes it: a
// waiter hears undelivered, and the trace keeps the queue outcome.
func TestTheAgeSweepSettlesBeforeItEvicts(t *testing.T) {
	ctx := context.Background()
	alpha, beta := alphaPeer(), busyInPane(betaPeer())
	r := newUndeliveredRigAged(t, 0.2, 300*time.Millisecond, alpha, beta)
	cid := r.ask(t, alpha, beta, "old?")
	heard := make(chan *service.Ask, 1)
	go func() {
		got, _ := r.asks.WaitForResolution(ctx, cid, time.Minute, true)
		heard <- got
	}()
	time.Sleep(500 * time.Millisecond)
	r.asks.EvictExpired(ctx)
	select {
	case got := <-heard:
		if got == nil || got.CloseReason != service.CloseUndelivered {
			t.Fatalf("waiter heard %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the waiter was not woken")
	}
	if closed := lastStage(r.stagesFor(t, cid), "closed"); closed == nil || closed.Detail["queue_outcome"] != "expired" {
		t.Fatalf("closed stage = %+v", closed)
	}
}
