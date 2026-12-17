package hub

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// receiptsAgent registers an agent that is away, so mail to it queues, and
// returns a connect for it: a client that reports receipts and has a native
// inbox, as the Claude ws-hook does. ack answers each frame ("" sends none).
func receiptsAgent(t *testing.T, s *inboxStack, name string) (proto.PeerID, func(ack func(map[string]any) string) *wsClient) {
	t.Helper()
	path := "/work/" + name
	id, display, err := s.h.reg.AllocateAndRegister(context.Background(), peer.AllocateParams{
		Circle: "1", Backend: proto.AgentType("claude-code"), Path: &path, Role: proto.RoleAgent})
	if err != nil {
		t.Fatal(err)
	}
	return id, func(ack func(map[string]any) string) *wsClient {
		t.Helper()
		return s.connectAcking(t, map[string]any{"peer_id": string(id), "display_name": string(display), "circle": "1",
			"backend": "claude-code", "role": "agent", "path": path,
			"capabilities": []string{proto.CapDeliveryReceipts, proto.CapRuntimeInbox}}, nil, ack)
	}
}

// queuedFor is the peer's queue, by delivery id.
func queuedFor(t *testing.T, s *inboxStack, id proto.PeerID) map[string]state.QueuedDelivery {
	t.Helper()
	rows, err := s.store.ListDeliveries(context.Background(), string(id), 10, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]state.QueuedDelivery{}
	for _, d := range rows {
		out[d.DeliveryID] = d
	}
	return out
}

// framesOf counts the frames c was handed for message mid.
func framesOf(c *wsClient, mid string) int {
	return len(c.framesWhere(func(f map[string]any) bool { return f["message_id"] == mid }))
}

// anyHeld reports whether any of id's rows awaits its receipt.
func anyHeld(h *Hub, id proto.PeerID) bool {
	found := false
	h.holding.Range(func(k, _ any) bool {
		found = found || k.(heldKey).peer == id
		return !found
	})
	return found
}

// settledAt reports whether id's replay of its one queued row has settled
// after attempt n: the attempt is counted (after the write) and the row is no
// longer held (it is held before the write, and released only once its
// receipt settles or its wait runs out). A row taken and gone counts too.
func settledAt(t *testing.T, s *inboxStack, id proto.PeerID, n int) bool {
	t.Helper()
	if anyHeld(s.h, id) {
		return false
	}
	for _, d := range queuedFor(t, s, id) {
		return state.ReplayAttempts(d) == n
	}
	return true
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A replayed row is deleted only when its client takes the frame (#1009): a
// refusal and a missing receipt both keep it, and the next replay sends it
// again; once taken it is gone and the mail is read.
func TestReplayDeletesARowOnlyWhenItIsTaken(t *testing.T) {
	s := newMailStack(t)
	s.h.replayAckTimeout = 200 * time.Millisecond
	ctx := context.Background()
	alpha := s.agent(t, "alpha")
	id, connect := receiptsAgent(t, s, "beta")
	sent := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": string(id), "message": "hello"})
	mid := firstRecipient(t, sent)["message_id"].(string)
	if len(queuedFor(t, s, id)) != 1 {
		t.Fatalf("the mail did not queue: %+v", queuedFor(t, s, id))
	}

	var status atomic.Value
	status.Store("failed")
	beta := connect(func(map[string]any) string { return status.Load().(string) })
	beta.waitFrame(func(f map[string]any) bool { return f["message_id"] == mid })
	until(t, "the refusal settles", func() bool { return settledAt(t, s, id, 1) })
	for _, d := range queuedFor(t, s, id) {
		if state.ReplayAttempts(d) != 1 {
			t.Fatalf("attempts after a refusal = %d, want 1", state.ReplayAttempts(d))
		}
	}

	status.Store("") // no receipt: kept once the wait runs out
	s.h.replayQueue(ctx, id)
	until(t, "a second frame", func() bool { return framesOf(beta, mid) == 2 })
	until(t, "the wait runs out", func() bool { return settledAt(t, s, id, 2) })
	if len(queuedFor(t, s, id)) != 1 {
		t.Fatal("a frame with no receipt lost its row")
	}
	if rec, _ := s.h.messages.Get(ctx, mid); rec == nil || rec.ReadAt != "" {
		t.Fatalf("mail not taken reads read: %+v", rec)
	}

	status.Store("accepted")
	s.h.replayQueue(ctx, id)
	until(t, "the taken row leaves", func() bool { return len(queuedFor(t, s, id)) == 0 })
	until(t, "the mail reads read", func() bool { rec, _ := s.h.messages.Get(ctx, mid); return rec != nil && rec.ReadAt != "" })
}

// A row awaiting its receipt is not sent again on the same connection, nor
// handed to the Stop drain; a new connection sends it again, since the
// frame died with the old socket.
func TestAHeldRowIsNotSentTwice(t *testing.T) {
	s := newMailStack(t)
	s.h.replayAckTimeout = 5 * time.Second
	ctx := context.Background()
	alpha := s.agent(t, "alpha")
	id, connect := receiptsAgent(t, s, "beta")
	sent := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": string(id), "message": "hello"})
	mid := firstRecipient(t, sent)["message_id"].(string)

	first := connect(func(map[string]any) string { return "" })
	first.waitFrame(func(f map[string]any) bool { return f["message_id"] == mid })
	s.h.replayQueue(ctx, id)
	if n := framesOf(first, mid); n != 1 {
		t.Fatalf("a held row went out %d times on one connection", n)
	}
	if rows, err := s.h.drainReadable(ctx, id, 10); err != nil || len(rows) != 0 {
		t.Fatalf("the Stop drain took a held row: %+v %v", rows, err)
	}

	_ = first.conn.CloseNow()
	second := connect(func(map[string]any) string { return "accepted" })
	second.waitFrame(func(f map[string]any) bool { return f["message_id"] == mid })
	until(t, "the taken row leaves", func() bool { return len(queuedFor(t, s, id)) == 0 })
}

// A row its client never takes is replayed state.MaxReplayAttempts times,
// then given up as its last replay ends untaken (not at a replay that may
// never come): the row leaves as lost and is journaled, the human's own mail
// reads lost, and the next replay sends nothing.
func TestARowNeverTakenIsGivenUpAsLost(t *testing.T) {
	s := newMailStack(t)
	s.h.replayAckTimeout = 200 * time.Millisecond
	ctx := context.Background()
	id, connect := receiptsAgent(t, s, "beta")
	sent := decodeBody(t, postJSON(t, s.srv.URL+"/conversation", map[string]any{"text": "ship it", "to": string(id), "idempotency_key": "k1", "surface": "web"}))
	itemID, mid := sent["id"].(string), sent["message_id"].(string)
	if len(queuedFor(t, s, id)) != 1 {
		t.Fatalf("the human's mail did not queue: %+v", sent)
	}

	beta := connect(func(map[string]any) string { return "failed" })
	for n := 1; n <= state.MaxReplayAttempts; n++ {
		if n > 1 {
			s.h.replayQueue(ctx, id)
		}
		until(t, "replay settles", func() bool { return framesOf(beta, mid) == n && settledAt(t, s, id, n) })
	}
	until(t, "the last replay's row is given up", func() bool { return len(queuedFor(t, s, id)) == 0 })

	s.h.replayQueue(ctx, id) // nothing left to send
	if n := framesOf(beta, mid); n != state.MaxReplayAttempts {
		t.Fatalf("frames = %d, want %d", n, state.MaxReplayAttempts)
	}
	if len(queuedFor(t, s, id)) != 0 {
		t.Fatal("the row given up is still queued")
	}
	lost := 0
	for _, e := range s.h.reg.GetEvents() {
		if e["type"] == "delivery_lost" {
			lost++
			if fmt.Sprint(e["attempts"]) != fmt.Sprint(state.MaxReplayAttempts) {
				t.Fatalf("delivery_lost attempts = %v, want %d", e["attempts"], state.MaxReplayAttempts)
			}
		}
	}
	if lost != 1 {
		t.Fatalf("delivery_lost events = %d, want 1", lost)
	}
	item := s.conversationItem(t, string(id), itemID)
	if item["state"] != "lost" {
		t.Fatalf("the human's mail reads %v, want lost: %+v", item["state"], item)
	}
}

// An agent's ask whose queued copy is given up warns its asker (only its
// holder's copy does) and stays open, and its trace keeps how: the queue's
// lost stage for the holder, and an undelivered stage with queue_outcome
// lost, so its history outlives the tracker (#1438, #1470).
func TestAnAskGivenUpRecordsItsWarning(t *testing.T) {
	s := newMailStack(t)
	ctx := context.Background()
	id, _ := receiptsAgent(t, s, "beta")
	cid, err := s.h.ask.asks.Register(ctx, service.RegisterAskParams{FromPeerID: "repow-1-asker", FromPeerName: "asker", ToPeerID: id, ToPeerName: "beta", Text: "there?"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.RecordTrace(ctx, cid, "ask", "created", "", cid, string(id), "repow-1-asker", nil); err != nil {
		t.Fatal(err)
	}
	row, err := s.store.EnqueueDelivery(ctx, state.QueuedDelivery{PeerID: string(id), Kind: state.DeliveryAsk, CorrelationID: &cid,
		FromPeerName: "asker", ToPeerName: "beta", Text: "there?"}, 3600, 10, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	// A copy left for a former holder never warns the ask.
	former, err := s.store.EnqueueDelivery(ctx, state.QueuedDelivery{PeerID: "repow-1-former", Kind: state.DeliveryAsk, CorrelationID: &cid,
		FromPeerName: "asker", ToPeerName: "former", Text: "there?"}, 3600, 10, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	s.h.loseQueued(ctx, "repow-1-former", *former, state.MaxReplayAttempts)
	if s.h.ask.asks.UndeliveredReason(cid) != "" {
		t.Fatal("a former holder's lost copy warned the ask")
	}
	s.h.loseQueued(ctx, id, *row, state.MaxReplayAttempts)
	if ask, _ := s.h.ask.asks.Get(cid); ask == nil || ask.Closed || s.h.ask.asks.UndeliveredReason(cid) != state.QueueLost {
		t.Fatalf("ask = %+v, want open and warned lost", ask)
	}
	rows, _ := s.store.StagesFor(ctx, cid)
	var lost, warned *state.TraceRow
	for i := range rows {
		switch rows[i].Stage {
		case state.QueueLost:
			lost = &rows[i]
		case "undelivered":
			warned = &rows[i]
		case "closed":
			t.Fatalf("the ask was closed: %+v", rows[i])
		}
	}
	if lost == nil || lost.PeerID != string(id) || lost.DeliveryID != row.DeliveryID {
		t.Fatalf("lost stage = %+v in %+v", lost, rows)
	}
	if warned == nil || warned.Status != "fail" || warned.PeerID != string(id) || warned.Detail["queue_outcome"] != state.QueueLost {
		t.Fatalf("undelivered stage = %+v", warned)
	}
}

// A queued copy of an ask that closed while it waited is discarded, not
// handed over: its trace says dropped (ask_settled) for the holder, never
// dequeued (#1438).
func TestASettledAsksCopyIsDroppedNotDequeued(t *testing.T) {
	s := newMailStack(t)
	ctx := context.Background()
	id, _ := receiptsAgent(t, s, "beta")
	cid, err := s.h.ask.asks.Register(ctx, service.RegisterAskParams{FromPeerID: "repow-1-asker", FromPeerName: "asker", ToPeerID: id, ToPeerName: "beta", Text: "still?"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.RecordTrace(ctx, cid, "ask", "created", "", cid, string(id), "repow-1-asker", nil); err != nil {
		t.Fatal(err)
	}
	row, err := s.store.EnqueueDelivery(ctx, state.QueuedDelivery{PeerID: string(id), Kind: state.DeliveryAsk, CorrelationID: &cid,
		FromPeerName: "asker", ToPeerName: "beta", Text: "still?"}, 3600, 10, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.h.ask.asks.Close(ctx, cid, "cancelled"); !ok {
		t.Fatal("close")
	}
	if _, sent := s.h.queuedFrame(ctx, id, "beta", *row); sent {
		t.Fatal("a settled ask's copy went out")
	}
	if len(queuedFor(t, s, id)) != 0 {
		t.Fatal("the settled copy is still queued")
	}
	rows, _ := s.store.StagesFor(ctx, cid)
	var dropped bool
	for _, r := range rows {
		if r.Stage == state.QueueDequeued {
			t.Fatalf("a discarded copy reads dequeued: %+v", r)
		}
		if r.Stage == state.QueueDropped && r.PeerID == string(id) && r.Detail["reason"] == "ask_settled" {
			dropped = true
		}
	}
	if !dropped {
		t.Fatalf("no dropped stage for the holder in %+v", rows)
	}
}

// A settled ask's copy past its replay limit is discarded as settled, not
// given up as lost: the ask was answered, so its history never reads "not
// delivered" for it.
func TestASettledAsksCopyAtItsLimitIsDroppedNotLost(t *testing.T) {
	s := newMailStack(t)
	ctx := context.Background()
	id, connect := receiptsAgent(t, s, "beta")
	cid, err := s.h.ask.asks.Register(ctx, service.RegisterAskParams{FromPeerID: "repow-1-asker", FromPeerName: "asker", ToPeerID: id, ToPeerName: "beta", Text: "done?"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.RecordTrace(ctx, cid, "ask", "created", "", cid, string(id), "repow-1-asker", nil); err != nil {
		t.Fatal(err)
	}
	row, err := s.store.EnqueueDelivery(ctx, state.QueuedDelivery{PeerID: string(id), Kind: state.DeliveryAsk, CorrelationID: &cid,
		FromPeerName: "asker", ToPeerName: "beta", Text: "done?"}, 3600, 10, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for range state.MaxReplayAttempts {
		if err := s.store.CountReplayAttempt(ctx, row.DeliveryID); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := s.h.ask.asks.Close(ctx, cid, "answered"); !ok {
		t.Fatal("close")
	}
	connect(func(map[string]any) string { return "accepted" })
	until(t, "the copy leaves the queue", func() bool { return len(queuedFor(t, s, id)) == 0 })
	rows, _ := s.store.StagesFor(ctx, cid)
	dropped := false
	for _, r := range rows {
		if r.Stage == state.QueueLost || (r.Stage == "closed" && r.Detail["queue_outcome"] != nil) {
			t.Fatalf("a settled ask's copy read lost: %+v", rows)
		}
		if r.Stage == state.QueueDropped && r.Detail["reason"] == "ask_settled" {
			dropped = true
		}
	}
	if !dropped {
		t.Fatalf("no ask_settled drop in %+v", rows)
	}
}

// An ask given up undelivered reads lost to its sender.
func TestAnUndeliveredAskReadsLost(t *testing.T) {
	if outcome, _ := service.SendOutcome(&service.Ask{}, service.CloseUndelivered); outcome != service.ResolutionLost {
		t.Fatalf("outcome = %q, want lost", outcome)
	}
}

// A reconnect while a replay is stuck on the old socket: the new
// connection's request coalesces behind the stuck run; that run, released,
// writes only to the old socket, which is gone; the run after it goes to the
// new connection, with the row held on the old one and the row it never got
// to, and both are taken (#1096).
func TestAReconnectDuringAStuckReplayGetsEverythingOnTheNewConnection(t *testing.T) {
	s := newMailStack(t)
	s.h.replayAckTimeout = 5 * time.Second
	ctx := context.Background()
	var armed atomic.Bool
	var target atomic.Value
	target.Store(proto.PeerID(""))
	release, stuck := make(chan struct{}), make(chan struct{}, 8)
	s.h.replayGateOverride = func(_ context.Context, id proto.PeerID, _ string) bool {
		if armed.Load() && id == target.Load().(proto.PeerID) {
			stuck <- struct{}{}
			<-release
		}
		return false
	}
	alpha := s.agent(t, "alpha")
	id, connect := receiptsAgent(t, s, "beta")
	target.Store(id)
	sent := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": string(id), "message": "held"})
	held := firstRecipient(t, sent)["message_id"].(string)

	old := connect(func(map[string]any) string { return "" }) // takes nothing: the row stays held on it
	old.waitFrame(func(f map[string]any) bool { return f["message_id"] == held })
	settle(t, s, old)

	armed.Store(true)
	first := s.h.requestReplay(id)
	<-stuck // the run is stuck before its writes
	if _, err := s.store.EnqueueDelivery(ctx, state.QueuedDelivery{PeerID: string(id), Kind: state.DeliveryNotify,
		FromPeerName: "alpha", ToPeerName: "beta", Text: "never reached"}, 3600, 10, time.Time{}); err != nil {
		t.Fatal(err)
	}
	_ = old.conn.CloseNow()
	until(t, "the old socket is gone", func() bool { return !s.h.transport.IsConnected(id) })
	fresh := connect(func(map[string]any) string { return "accepted" })
	if n := len(fresh.framesWhere(func(f map[string]any) bool { return f["delivery_id"] != nil })); n != 0 {
		t.Fatalf("the new connection got %d frames while the replay was stuck", n)
	}

	released := time.Now()
	close(release)
	<-first
	fresh.waitFrame(func(f map[string]any) bool { return f["message_id"] == held })
	fresh.waitFrame(func(f map[string]any) bool { return f["text"] == "never reached" })
	until(t, "both rows are taken", func() bool { return len(queuedFor(t, s, id)) == 0 })
	if took := time.Since(released); took > 5*time.Second {
		t.Fatalf("the replays took %s after the release", took)
	}
	if n := len(old.framesWhere(func(f map[string]any) bool { return f["text"] == "never reached" })); n != 0 {
		t.Fatal("the closed connection got the row queued after it")
	}
}

// A replayed row is held before its frame can reach the client, so no other
// consumer (the Stop drain, another replay) sees it unheld while it is in
// flight.
func TestAReplayedRowIsHeldBeforeItsFrameArrives(t *testing.T) {
	s := newMailStack(t)
	alpha := s.agent(t, "alpha")
	id, connect := receiptsAgent(t, s, "beta")
	for range 5 {
		s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": string(id), "message": "hello"})
	}
	var unheld atomic.Int32
	beta := connect(func(f map[string]any) string {
		if d, _ := f["delivery_id"].(string); !s.h.held(id, d) {
			unheld.Add(1)
		}
		return "accepted"
	})
	until(t, "every row is taken", func() bool { return len(queuedFor(t, s, id)) == 0 })
	if n := len(beta.framesWhere(func(f map[string]any) bool { return f["delivery_id"] != nil })); n != 5 {
		t.Fatalf("frames = %d, want 5", n)
	}
	if n := unheld.Load(); n != 0 {
		t.Fatalf("%d of 5 frames arrived while their row was not held", n)
	}
}

// CloseBackground ends and joins the hub's store writers before the store
// closes (#1099): a receipt wait in flight stops at once and keeps its row
// queued, not held; a replay asked for afterwards runs nothing and is not
// waited on.
func TestCloseBackgroundJoinsTheStoreWriters(t *testing.T) {
	s := newMailStack(t)
	s.h.replayAckTimeout = 30 * time.Second
	alpha := s.agent(t, "alpha")
	id, connect := receiptsAgent(t, s, "beta")
	sent := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": string(id), "message": "hello"})
	mid := firstRecipient(t, sent)["message_id"].(string)
	beta := connect(func(map[string]any) string { return "" }) // no receipt: the wait runs
	beta.waitFrame(func(f map[string]any) bool { return f["message_id"] == mid })
	until(t, "the row is held", func() bool { return anyHeld(s.h, id) })

	start := time.Now()
	s.h.CloseBackground()
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("CloseBackground took %s: it waited out the receipt", took)
	}
	if anyHeld(s.h, id) {
		t.Fatal("the row is still held after CloseBackground")
	}
	if n := len(queuedFor(t, s, id)); n != 1 {
		t.Fatalf("queued = %d, want the row kept for the next start", n)
	}
	select {
	case <-s.h.requestReplay(id):
	case <-time.After(time.Second):
		t.Fatal("a replay asked for after CloseBackground is waited on")
	}
	// A replay that ran would have counted its attempt before its done.
	for _, d := range queuedFor(t, s, id) {
		if n := state.ReplayAttempts(d); n != 1 {
			t.Fatalf("replay attempts after CloseBackground = %d, want 1", n)
		}
	}
	if n := framesOf(beta, mid); n != 1 {
		t.Fatalf("frames after CloseBackground = %d, want 1", n)
	}
}

// A deferred ask replayed to its holder, who takes it, reads delivered on
// the Wire: the receipt goes on the ask's own trace, where the queue
// journals its exits (#1488 review). Before it is taken, the Wire reads it
// deferred while its copy waits in the queue.
func TestAReplayedAskTheHolderTakesReadsDelivered(t *testing.T) {
	s := newMailStack(t)
	s.h.asks = s.asks
	s.h.replayAckTimeout = 200 * time.Millisecond
	wire := service.NewWire(s.asks, s.store, s.h.reg, s.store, config.Defaults().Wire.Stuck)
	ctx := context.Background()
	id, connect := receiptsAgent(t, s, "beta")
	// The human's ask to an away holder waits in the queue for it.
	cid, _ := humanAsk(t, s, string(id), "who owns the lexer?")
	if len(queuedFor(t, s, id)) != 1 {
		t.Fatalf("the ask did not queue: %+v", queuedFor(t, s, id))
	}
	wireState := func() string {
		t.Helper()
		th, ok, err := wire.Thread(ctx, cid)
		if err != nil || !ok {
			t.Fatalf("wire: %v %v", ok, err)
		}
		return th.State
	}
	if got := wireState(); got != "deferred" {
		t.Fatalf("queued for its away holder: %q, want deferred", got)
	}
	// It connects: the replay hands it the ask, and it takes it.
	beta := connect(func(map[string]any) string { return "accepted" })
	beta.waitFrame(func(f map[string]any) bool { return f["correlation_id"] == cid })
	until(t, "the taken row leaves", func() bool { return len(queuedFor(t, s, id)) == 0 })
	until(t, "the wire reads delivered", func() bool { return wireState() == "delivered" })
}
