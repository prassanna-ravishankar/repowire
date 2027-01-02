package hub

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// lostCopy reads only the holder's own stages since its assignment: a queue
// exit that failed to deliver ends its copy, anything that shows the copy
// reached it (before or after) reads taken, nothing recorded reads "", and
// hook_received alone is not delivery (#1470).
func TestLostCopyReadsOnlyTheHoldersOwnLoss(t *testing.T) {
	row := func(stage, peer string, detail map[string]any) state.TraceRow {
		return state.TraceRow{Stage: stage, PeerID: peer, Detail: detail}
	}
	created := row("created", "b", nil)
	cases := map[string]struct {
		rows []state.TraceRow
		want string
	}{
		"expired":                     {[]state.TraceRow{created, row("expired", "b", nil)}, "expired"},
		"lost":                        {[]state.TraceRow{created, row("lost", "b", nil)}, "lost"},
		"dropped by the cap":          {[]state.TraceRow{created, row("dropped", "b", map[string]any{"reason": "queue_cap"})}, "dropped"},
		"hook received is not taken":  {[]state.TraceRow{created, row("hook_received", "b", nil), row("expired", "b", nil)}, "expired"},
		"deferred send is not taken":  {[]state.TraceRow{created, row("websocket_sent", "b", map[string]any{"transport": "deferred"}), row("expired", "b", nil)}, "expired"},
		"injected, then removed":      {[]state.TraceRow{created, row("pane_injected", "b", nil), row("expired", "b", nil)}, service.AskTaken},
		"dequeued, then expired":      {[]state.TraceRow{created, row("dequeued", "b", nil), row("expired", "b", nil)}, service.AskTaken},
		"live send":                   {[]state.TraceRow{created, row("websocket_sent", "b", map[string]any{"transport": "ws"}), row("expired", "b", nil)}, service.AskTaken},
		"dropped, cannot take input":  {[]state.TraceRow{created, row("dropped", "b", map[string]any{"reason": "peer_not_addressable"})}, "dropped"},
		"dequeued, then dropped late": {[]state.TraceRow{created, {Stage: "dequeued", PeerID: "b", DeliveryID: "d1"}, {Stage: "dropped", PeerID: "b", DeliveryID: "d1", Detail: map[string]any{"reason": "peer_not_addressable"}}}, "dropped"},
		"another copy still dequeued": {[]state.TraceRow{created, {Stage: "dequeued", PeerID: "b", DeliveryID: "d1"}, {Stage: "dequeued", PeerID: "b", DeliveryID: "d2"}, {Stage: "dropped", PeerID: "b", DeliveryID: "d1", Detail: map[string]any{"reason": "peer_not_addressable"}}}, service.AskTaken},
		"dequeued, then refused":      {[]state.TraceRow{created, {Stage: "dequeued", PeerID: "b", DeliveryID: "d1"}, {Stage: "injection_failed", PeerID: "b", DeliveryID: "d1"}}, ""},
		"another copy not refused":    {[]state.TraceRow{created, {Stage: "dequeued", PeerID: "b", DeliveryID: "d1"}, {Stage: "dequeued", PeerID: "b", DeliveryID: "d2"}, {Stage: "injection_failed", PeerID: "b", DeliveryID: "d1"}}, service.AskTaken},
		"dropped as its ask settled":  {[]state.TraceRow{created, row("dropped", "b", map[string]any{"reason": "ask_settled"})}, ""},
		"dropped as delegated":        {[]state.TraceRow{created, row("dropped", "b", map[string]any{"reason": "delegated"})}, ""},
		"dropped as reassigned":       {[]state.TraceRow{created, row("dropped", "b", map[string]any{"reason": "reassigned"})}, ""},
		"dropped as cancelled":        {[]state.TraceRow{created, row("dropped", "b", map[string]any{"reason": "cancelled"})}, ""},
		"a former holder's loss":      {[]state.TraceRow{row("created", "a", nil), row("expired", "a", nil), row("delegated", "b", nil)}, ""},
		"a former holder's late loss": {[]state.TraceRow{row("created", "a", nil), row("delegated", "b", nil), row("expired", "a", nil)}, ""},
		"before its assignment":       {[]state.TraceRow{row("expired", "b", nil), row("delegated", "b", nil)}, ""},
		"its reminder reached it":     {[]state.TraceRow{created, {Stage: "reminded", Status: "delivered", PeerID: "b"}, row("expired", "b", nil)}, service.AskTaken},
		"a reminder after the loss":   {[]state.TraceRow{created, row("expired", "b", nil), {Stage: "reminded", Status: "delivered", PeerID: "b"}}, service.AskTaken},
		"its reminder only queued":    {[]state.TraceRow{created, {Stage: "reminded", Status: "queued", PeerID: "b"}, row("expired", "b", nil)}, "expired"},
	}
	for name, c := range cases {
		if got := lostCopy(c.rows, "b"); got != c.want {
			t.Errorf("%s: lostCopy = %q, want %q", name, got, c.want)
		}
	}
}

// openTracedAsk opens an ask from asker to id with its created stage.
func openTracedAsk(t *testing.T, s *inboxStack, id proto.PeerID) string {
	t.Helper()
	ctx := context.Background()
	cid, err := s.h.ask.asks.Register(ctx, service.RegisterAskParams{FromPeerID: "repow-1-asker", FromPeerName: "asker", ToPeerID: id, ToPeerName: "beta", Text: "there?"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.RecordTrace(ctx, cid, "ask", "created", "", cid, string(id), "repow-1-asker", nil); err != nil {
		t.Fatal(err)
	}
	return cid
}

// askCopy queues a copy of ask cid for id, with ttl seconds.
func askCopy(t *testing.T, s *inboxStack, cid string, id proto.PeerID, ttl float64) *state.QueuedDelivery {
	t.Helper()
	row, err := s.store.EnqueueDelivery(context.Background(), state.QueuedDelivery{PeerID: string(id), Kind: state.DeliveryAsk, CorrelationID: &cid,
		FromPeerName: "asker", ToPeerName: "beta", Text: "there?"}, ttl, 10, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// With the queue's TTL shorter than the ask's, a copy that expired unseen
// warns the asker at its next wait, with the reason, and the ask stays open:
// its holder is still reminded of it, the trace records the warning, and a
// late reply from the holder lands as mail and closes the ask as usual.
func TestAnAskWhoseCopyExpiresWarnsItsAsker(t *testing.T) {
	s := newMailStack(t)
	ctx := context.Background()
	id, _ := receiptsAgent(t, s, "beta")
	cid := openTracedAsk(t, s, id)
	askCopy(t, s, cid, id, 1)
	if _, err := s.store.ListDeliveries(ctx, string(id), 10, time.Now().Add(2*time.Second)); err != nil {
		t.Fatal(err) // the sweep expires the copy
	}
	start := time.Now()
	resp, err := s.h.waitOnAck(ctx, cid, AskWaitRequest{PeerID: "repow-1-asker", TimeoutSeconds: ptrFloat(5)})
	if err != nil || resp.Status != "pending" || resp.Undelivered != state.QueueExpired || resp.Message == nil || !strings.Contains(*resp.Message, "expired") {
		t.Fatalf("wait = %+v %v, want pending with the expired warning", resp, err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("the warning did not end the wait early: %v", time.Since(start))
	}
	if open, _ := s.h.ask.asks.PendingForPeer(ctx, id, -1, "inbound"); len(open) != 1 {
		t.Fatalf("the holder is no longer reminded of an open ask: %+v", open)
	}
	rows, _ := s.store.StagesFor(ctx, cid)
	last := rows[len(rows)-1]
	if last.Stage != "undelivered" || last.Detail["queue_outcome"] != state.QueueExpired {
		t.Fatalf("last stage = %+v", last)
	}
	reply := "late, but here"
	if _, ok := s.h.ask.asks.Resolve(ctx, cid, "acked", &reply, nil); !ok {
		t.Fatal("the late reply was refused")
	}
	resp, err = s.h.waitOnAck(ctx, cid, AskWaitRequest{PeerID: "repow-1-asker", TimeoutSeconds: ptrFloat(1)})
	if err != nil || resp.Status != "resolved" || resp.Reply == nil || *resp.Reply != reply || resp.Undelivered != "" {
		t.Fatalf("after the late reply, wait = %+v %v", resp, err)
	}
}

// A delegation and a cancel each drop the old holder's copy, and neither
// warns the asker: only a copy that failed to deliver does.
func TestDroppingAMovedCopyLeavesTheAskOpen(t *testing.T) {
	s := newMailStack(t)
	ctx := context.Background()
	id, _ := receiptsAgent(t, s, "beta")
	for _, reason := range []string{"delegated", "reassigned", "cancelled"} {
		cid := openTracedAsk(t, s, id)
		askCopy(t, s, cid, id, 3600)
		if n, err := s.store.DropQueuedForAsk(ctx, cid, string(id), reason); err != nil || n != 1 {
			t.Fatalf("%s: drop %d %v", reason, n, err)
		}
		s.h.ask.asks.NoteUndelivered(ctx, cid)
		if ask, _ := s.h.ask.asks.Get(cid); ask == nil || ask.Closed || s.h.ask.asks.UndeliveredReason(cid) != "" {
			t.Fatalf("%s: dropping the copy warned or closed the ask: %+v", reason, ask)
		}
	}
}

// A replay hold keeps its row in the queue until its decision: while the
// frame awaits its receipt the row is claimed, so it cannot expire under
// it; with no receipt the hold is released and the row expires normally.
func TestAReceiptlessHoldReleasesItsRow(t *testing.T) {
	s := newMailStack(t)
	s.h.replayAckTimeout = 300 * time.Millisecond
	ctx := context.Background()
	id, connect := receiptsAgent(t, s, "beta")
	cid := openTracedAsk(t, s, id)
	row := askCopy(t, s, cid, id, 3600)
	claimed := func() bool {
		d, ok := queuedFor(t, s, id)[row.DeliveryID]
		return ok && d.Metadata["claim"] != nil
	}
	beta := connect(func(map[string]any) string { return "" })
	beta.waitFrame(func(f map[string]any) bool { return f["correlation_id"] == cid })
	if !claimed() {
		t.Fatal("a row in flight is not held in the queue")
	}
	until(t, "the wait runs out", func() bool { return settledAt(t, s, id, 1) })
	if claimed() {
		t.Fatal("a hold with no receipt kept its claim")
	}
	if _, err := s.store.ListDeliveries(ctx, string(id), 10, time.Now().Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	rows, _ := s.store.StagesFor(ctx, cid)
	exits := 0
	for _, r := range rows {
		if r.Stage == state.QueueExpired || r.Stage == state.QueueDequeued || r.Stage == state.QueueLost || r.Stage == state.QueueDropped {
			exits++
		}
	}
	if exits != 1 {
		t.Fatalf("exits = %d in %+v, want one", exits, rows)
	}
}

// A close that races the final replay: the copy leaves as dropped
// (ask_settled), so nothing is reported lost (#1469 review).
func TestACloseRacingTheFinalReplayReportsNothingLost(t *testing.T) {
	s := newMailStack(t)
	ctx := context.Background()
	id, _ := receiptsAgent(t, s, "beta")
	cid := openTracedAsk(t, s, id)
	row := askCopy(t, s, cid, id, 3600)
	closed, ok := s.h.ask.asks.Close(ctx, cid, "reply_to")
	if !ok {
		t.Fatal("close")
	}
	s.h.traceAsk(ctx, cid, "closed", "", closed, map[string]any{"close_reason": "reply_to"})
	s.h.loseQueued(ctx, id, *row, state.MaxReplayAttempts)
	for _, e := range s.h.reg.GetEvents() {
		if e["type"] == "delivery_lost" {
			t.Fatalf("a settled ask's copy was reported lost: %+v", e)
		}
	}
}

// A copy given up while a reply holds the ask warns the asker all the same,
// and closes nothing: the reply, or the timeout, decides.
func TestAGivenUpCopyWarnsAndLeavesTheAskToItsHolder(t *testing.T) {
	s := newMailStack(t)
	ctx := context.Background()
	id, _ := receiptsAgent(t, s, "beta")
	cid := openTracedAsk(t, s, id)
	row := askCopy(t, s, cid, id, 3600)
	if _, err := s.h.ask.asks.Claim(cid); err != nil {
		t.Fatal(err)
	}
	s.h.loseQueued(ctx, id, *row, state.MaxReplayAttempts)
	s.h.ask.asks.Release(cid)
	if ask, _ := s.h.ask.asks.Get(cid); ask == nil || ask.Closed || s.h.ask.asks.UndeliveredReason(cid) != state.QueueLost {
		t.Fatalf("ask = %+v, reason %q: want open and warned lost", ask, s.h.ask.asks.UndeliveredReason(cid))
	}
	if open, _ := s.h.ask.asks.PendingForPeer(ctx, id, -1, "inbound"); len(open) != 1 {
		t.Fatalf("the holder is no longer reminded: %+v", open)
	}
}

// A copy past its TTL that no queue operation has swept yet still warns its
// asker: the check sweeps on its own read (Codex review of #1502).
func TestAnUnsweptExpiredCopyWarnsItsAsker(t *testing.T) {
	s := newMailStack(t)
	ctx := context.Background()
	id, _ := receiptsAgent(t, s, "beta")
	cid := openTracedAsk(t, s, id)
	if _, err := s.store.EnqueueDelivery(ctx, state.QueuedDelivery{PeerID: string(id), Kind: state.DeliveryAsk, CorrelationID: &cid,
		FromPeerName: "asker", ToPeerName: "beta", Text: "there?"}, 1, 10, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	s.h.ask.asks.NoteUndelivered(ctx, cid)
	if ask, _ := s.h.ask.asks.Get(cid); ask == nil || ask.Closed || s.h.ask.asks.UndeliveredReason(cid) != state.QueueExpired {
		t.Fatalf("an expired, unswept copy left its ask %+v unwarned", ask)
	}
}

// A client without receipts has its row held through the write too: an
// expiry sweep or the cap meanwhile cannot take it, and once written it
// leaves dequeued, so its ask never reads undelivered (Codex review of
// #1502).
func TestAReceiptlessReplayHoldsItsRowThroughTheWrite(t *testing.T) {
	s := newMailStack(t)
	ctx := context.Background()
	path := "/work/pi"
	id, display, err := s.h.reg.AllocateAndRegister(ctx, peer.AllocateParams{Circle: "1", Backend: proto.AgentType("pi"), Path: &path, Role: proto.RoleAgent})
	if err != nil {
		t.Fatal(err)
	}
	cid := openTracedAsk(t, s, id)
	askCopy(t, s, cid, id, 60)
	s.h.beforeReplayWrite = func(d state.QueuedDelivery) {
		// Minutes later: past its TTL, within the hold's grace; and a full
		// queue.
		if _, err := s.store.ListDeliveries(ctx, string(id), 10, time.Now().Add(5*time.Minute)); err != nil {
			t.Error(err)
		}
		other := "ask-other"
		for range 2 {
			if _, err := s.store.EnqueueDelivery(ctx, state.QueuedDelivery{PeerID: string(id), Kind: state.DeliveryAsk, CorrelationID: &other,
				FromPeerName: "asker", ToPeerName: "pi", Text: "more"}, 3600, 2, time.Time{}); err != nil {
				t.Error(err)
			}
		}
	}
	c := s.connect(t, map[string]any{"peer_id": string(id), "display_name": string(display), "circle": "1", "backend": "pi", "role": "agent", "path": path}, nil)
	c.waitFrame(func(f map[string]any) bool { return f["correlation_id"] == cid })
	until(t, "the copy leaves", func() bool {
		rows, _ := s.store.StagesFor(ctx, cid)
		for _, r := range rows {
			if r.Stage == state.QueueDequeued {
				return true
			}
		}
		return false
	})
	rows, _ := s.store.StagesFor(ctx, cid)
	for _, r := range rows {
		if r.Stage == state.QueueExpired || r.Stage == state.QueueDropped {
			t.Fatalf("a row in flight left as %s: %+v", r.Stage, rows)
		}
	}
	s.h.ask.asks.NoteUndelivered(ctx, cid)
	if s.h.ask.asks.UndeliveredReason(cid) != "" {
		t.Fatalf("a delivered ask was warned undelivered")
	}
}

// A positive receipt seen as shutdown cancels the replay worker still
// removes its row as dequeued (Codex review of #1502).
func TestATakenReceiptFinishesThroughShutdown(t *testing.T) {
	s := newMailStack(t)
	ctx := context.Background()
	id, _ := receiptsAgent(t, s, "beta")
	cid := openTracedAsk(t, s, id)
	row := askCopy(t, s, cid, id, 3600)
	if held, err := s.store.HoldDelivery(ctx, row.DeliveryID, "hold-1", time.Time{}); err != nil || !held {
		t.Fatalf("hold: %v %v", held, err)
	}
	key := heldKey{id, row.DeliveryID}
	s.h.holding.Store(key, (*websocket.Conn)(nil))
	stopped, stop := context.WithCancel(ctx)
	stop()
	s.h.settleHeld(stopped, key, nil, "hold-1", *row, func(context.Context, time.Duration) map[string]any {
		return map[string]any{"status": "accepted"}
	})
	if len(queuedFor(t, s, id)) != 0 {
		t.Fatal("a taken row stayed queued through shutdown")
	}
	rows, _ := s.store.StagesFor(ctx, cid)
	if last := rows[len(rows)-1]; last.Stage != state.QueueDequeued {
		t.Fatalf("last stage = %+v", last)
	}
}

// The last replay's hold ending untaken gives its copy up only when that is
// what happened (Codex review of #1502): a wait shutdown cut short decides
// nothing; a copy whose ask moved meanwhile is dropped, not lost; a copy
// whose TTL passed under the hold leaves expired.
func TestTheLastReplaysEndDecidesOnlyWhatHappened(t *testing.T) {
	ctx := context.Background()
	noReceipt := func(context.Context, time.Duration) map[string]any { return nil }
	// lastHold queues a copy of a fresh ask for id at its last replay,
	// created at born with ttl seconds, and holds it as a replay would.
	lastHold := func(t *testing.T, s *inboxStack, id proto.PeerID, born time.Time, ttl float64) (string, heldKey, string, state.QueuedDelivery) {
		cid := openTracedAsk(t, s, id)
		row, err := s.store.EnqueueDelivery(ctx, state.QueuedDelivery{PeerID: string(id), Kind: state.DeliveryAsk, CorrelationID: &cid,
			FromPeerName: "asker", ToPeerName: "beta", Text: "there?"}, ttl, 10, born)
		if err != nil {
			t.Fatal(err)
		}
		for range state.MaxReplayAttempts - 1 {
			if err := s.store.CountReplayAttempt(ctx, row.DeliveryID); err != nil {
				t.Fatal(err)
			}
		}
		token := "ws-replay-test"
		if ok, err := s.store.HoldDelivery(ctx, row.DeliveryID, token, born); err != nil || !ok {
			t.Fatalf("hold: %v %v", ok, err)
		}
		rows, err := s.store.ListDeliveries(ctx, string(id), 10, born) // as the replay read it
		if err != nil || len(rows) != 1 || state.ReplayAttempts(rows[0]) != state.MaxReplayAttempts-1 {
			t.Fatalf("rows = %+v %v", rows, err)
		}
		d := rows[0]
		key := heldKey{id, row.DeliveryID}
		s.h.holding.Store(key, (*websocket.Conn)(nil))
		return cid, key, token, d
	}
	lostEvents := func(s *inboxStack) (n int) {
		for _, e := range s.h.reg.GetEvents() {
			if e["type"] == "delivery_lost" {
				n++
			}
		}
		return n
	}

	t.Run("shutdown", func(t *testing.T) {
		s := newMailStack(t)
		id, _ := receiptsAgent(t, s, "beta")
		cid, key, token, d := lastHold(t, s, id, time.Now(), 3600)
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		s.h.settleHeld(cctx, key, nil, token, d, noReceipt)
		if _, ok := queuedFor(t, s, id)[d.DeliveryID]; !ok || lostEvents(s) != 0 {
			t.Fatal("a wait shutdown cut short gave its copy up")
		}
		if ask, _ := s.h.ask.asks.Get(cid); ask == nil || ask.Closed {
			t.Fatalf("ask = %+v, want open", ask)
		}
	})
	t.Run("moved", func(t *testing.T) {
		s := newMailStack(t)
		id, _ := receiptsAgent(t, s, "beta")
		cid, key, token, d := lastHold(t, s, id, time.Now(), 3600)
		if _, err := s.h.ask.asks.Claim(cid); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.h.ask.asks.Delegate(ctx, cid, service.DelegateParams{To: "repow-1-gamma", ToName: "gamma"}); err != nil {
			t.Fatal(err)
		}
		s.h.ask.asks.Release(cid)
		s.h.settleHeld(ctx, key, nil, token, d, noReceipt)
		if _, ok := queuedFor(t, s, id)[d.DeliveryID]; ok || lostEvents(s) != 0 {
			t.Fatal("a moved ask's copy was not dropped, or was reported lost")
		}
		if ask, _ := s.h.ask.asks.Get(cid); ask == nil || ask.Closed {
			t.Fatalf("ask = %+v, want open with its new holder", ask)
		}
	})
	t.Run("expired", func(t *testing.T) {
		s := newMailStack(t)
		id, _ := receiptsAgent(t, s, "beta")
		cid, key, token, d := lastHold(t, s, id, time.Now().Add(-2*time.Minute), 60)
		s.h.settleHeld(ctx, key, nil, token, d, noReceipt)
		if _, ok := queuedFor(t, s, id)[d.DeliveryID]; ok || lostEvents(s) != 0 {
			t.Fatal("an expired copy stayed queued, or was reported lost")
		}
		rows, err := s.store.StagesForMany(ctx, []string{cid})
		if err != nil {
			t.Fatal(err)
		}
		if got := lostCopy(rows[cid], string(id)); got != state.QueueExpired {
			t.Fatalf("the copy's exit reads %q, want expired", got)
		}
		if ask, _ := s.h.ask.asks.Get(cid); ask == nil || ask.Closed || s.h.ask.asks.UndeliveredReason(cid) != state.QueueExpired {
			t.Fatalf("ask = %+v, want open and warned expired", ask)
		}
	})
}

// Giving up a row that already left (taken, dropped or expired by another
// path) reports nothing: only the exit the give-up itself records speaks.
func TestGivingUpARowAlreadyGoneReportsNothing(t *testing.T) {
	s := newMailStack(t)
	ctx := context.Background()
	id, _ := receiptsAgent(t, s, "beta")
	cid := openTracedAsk(t, s, id)
	row := askCopy(t, s, cid, id, 3600)
	if _, err := s.store.DeleteDelivery(ctx, row.DeliveryID); err != nil {
		t.Fatal(err)
	}
	s.h.loseQueued(ctx, id, *row, state.MaxReplayAttempts)
	for _, e := range s.h.reg.GetEvents() {
		if e["type"] == "delivery_lost" {
			t.Fatalf("a row already gone was reported lost: %+v", e)
		}
	}
	if ask, _ := s.h.ask.asks.Get(cid); ask == nil || ask.Closed {
		t.Fatalf("ask = %+v, want open", ask)
	}
}

func ptrFloat(f float64) *float64 { return &f }

// The mail wait route carries the warning as the CLI reads it: pending, the
// reason in undelivered, and the message naming it (#1470).
func TestTheWaitRouteCarriesTheWarning(t *testing.T) {
	s := newMailStack(t)
	ctx := context.Background()
	id, _ := receiptsAgent(t, s, "beta")
	cid := openTracedAsk(t, s, id)
	row := askCopy(t, s, cid, id, 3600)
	s.h.loseQueued(ctx, id, *row, state.MaxReplayAttempts)
	got := decodeBody(t, postJSON(t, s.srv.URL+"/wait", map[string]any{"from_peer": "repow-1-asker", "id": cid, "timeout_seconds": 5}))
	msg, _ := got["message"].(string)
	if got["status"] != "pending" || got["undelivered"] != state.QueueLost || !strings.Contains(msg, "Not delivered") || !strings.Contains(msg, "a late reply arrives as mail") {
		t.Fatalf("/wait = %+v", got)
	}
	// The warning is state: the next wait waits its time and still shows it.
	start := time.Now()
	again := decodeBody(t, postJSON(t, s.srv.URL+"/wait", map[string]any{"from_peer": "repow-1-asker", "id": cid, "timeout_seconds": 1}))
	if again["status"] != "pending" || again["undelivered"] != state.QueueLost || time.Since(start) < 900*time.Millisecond {
		t.Fatalf("a later /wait = %+v after %v, want a full wait still showing the warning", again, time.Since(start))
	}
}

// A trace read that fails is no answer: lostAskCopies says so, and the
// tracker then changes nothing (Codex review of #1502).
func TestATraceReadErrorIsNoAnswer(t *testing.T) {
	s := newMailStack(t)
	if err := s.h.store.Close(); err != nil {
		t.Fatal(err)
	}
	if lost, err := s.h.lostAskCopies(context.Background(), []*service.Ask{{CorrelationID: "ask-x", ToPeerID: "repow-1-beta"}}); err == nil {
		t.Fatalf("a failed trace read = %v, nil error; want the error", lost)
	}
}

// A reminder queued for the holder of an ask whose copy was lost clears the
// warning once the holder takes it: its acceptance is traced under the
// reminder's own delivery, which the ask's "reminded" stage names (#1516).
// Until then the warning stands.
func TestAQueuedReminderTakenLaterClearsTheWarning(t *testing.T) {
	s := newMailStack(t)
	ctx := context.Background()
	id, _ := receiptsAgent(t, s, "beta") // registered, no socket: mail to it queues
	cid, err := s.h.ask.asks.Register(ctx, service.RegisterAskParams{FromPeerID: "repow-1-asker", FromPeerName: "asker", ToPeerID: id, ToPeerName: "beta",
		Text: "which region?", Question: map[string]any{"kind": "choice", "options": []any{map[string]any{"id": "eu", "title": "EU"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.RecordTrace(ctx, cid, "ask", "created", "", cid, string(id), "repow-1-asker", nil); err != nil {
		t.Fatal(err)
	}
	askCopy(t, s, cid, id, 1)
	if _, err := s.store.ListDeliveries(ctx, string(id), 10, time.Now().Add(2*time.Second)); err != nil {
		t.Fatal(err) // the sweep expires the copy
	}
	ask := []*service.Ask{{CorrelationID: cid, ToPeerID: id}}
	if lost, err := s.h.lostAskCopies(ctx, ask); err != nil || lost[cid] != state.QueueExpired {
		t.Fatalf("lost = %v %v, want expired", lost, err)
	}

	s.h.remindHeld(ctx, id, time.Now().Add(time.Second))
	rows, _ := s.store.StagesFor(ctx, cid)
	reminder := ""
	for _, r := range rows {
		if r.Stage == "reminded" && r.Status == "queued" {
			reminder, _ = r.Detail["reminder_delivery_id"].(string)
		}
	}
	if reminder == "" {
		t.Fatalf("no queued reminder names its delivery: %+v", rows)
	}
	traced := map[string]bool{}
	stages, _ := s.store.StagesFor(ctx, reminder)
	for _, r := range stages {
		traced[r.Stage] = true
	}
	if !traced["created"] || !traced["resolved_peer"] || !traced["pending"] {
		t.Fatalf("a queued reminder is not traced as a queued notify: %+v", stages)
	}
	if lost, err := s.h.lostAskCopies(ctx, ask); err != nil || lost[cid] != state.QueueExpired {
		t.Fatalf("a reminder still queued: lost = %v %v, want the warning to stand", lost, err)
	}
	if ok, err := s.store.DeleteDelivery(ctx, reminder); err != nil || !ok {
		t.Fatalf("dequeue the reminder: %v %v", ok, err)
	}
	if lost, err := s.h.lostAskCopies(ctx, ask); err != nil || lost[cid] != service.AskTaken {
		t.Fatalf("a reminder the holder took: lost = %v %v, want taken", lost, err)
	}
}

// A client without receipts has its queued reminder dequeued as the frame is
// written, and may refuse it only then. A refused reminder did not reach the
// holder, so the warning stands; an accepted one clears it (#1618).
func TestARefusedReminderKeepsTheWarning(t *testing.T) {
	for status, want := range map[string]string{"failed": state.QueueExpired, "accepted": service.AskTaken} {
		t.Run(status, func(t *testing.T) {
			s := newMailStack(t)
			ctx := context.Background()
			path := "/work/pi"
			id, display, err := s.h.reg.AllocateAndRegister(ctx, peer.AllocateParams{Circle: "1", Backend: proto.AgentType("pi"), Path: &path, Role: proto.RoleAgent})
			if err != nil {
				t.Fatal(err)
			}
			cid, err := s.h.ask.asks.Register(ctx, service.RegisterAskParams{FromPeerID: "repow-1-asker", FromPeerName: "asker", ToPeerID: id, ToPeerName: "pi",
				Text: "which region?", Question: map[string]any{"kind": "choice", "options": []any{map[string]any{"id": "eu", "title": "EU"}}}})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.store.RecordTrace(ctx, cid, "ask", "created", "", cid, string(id), "repow-1-asker", nil); err != nil {
				t.Fatal(err)
			}
			askCopy(t, s, cid, id, 1)
			if _, err := s.store.ListDeliveries(ctx, string(id), 10, time.Now().Add(2*time.Second)); err != nil {
				t.Fatal(err) // the sweep expires the copy
			}
			s.h.remindHeld(ctx, id, time.Now().Add(time.Second))
			rows, _ := s.store.StagesFor(ctx, cid)
			reminder, _ := rows[len(rows)-1].Detail["reminder_delivery_id"].(string)
			if reminder == "" {
				t.Fatalf("no queued reminder names its delivery: %+v", rows)
			}

			s.connectAcking(t, map[string]any{"peer_id": string(id), "display_name": string(display), "circle": "1", "backend": "pi", "role": "agent", "path": path},
				nil, func(map[string]any) string { return status })
			settled := map[string]string{"failed": stageInjectionFailed, "accepted": "thread_input_accepted"}[status]
			until(t, "the reminder's ack is recorded", func() bool {
				stages, _ := s.store.StagesFor(ctx, reminder)
				return len(stages) > 0 && stages[len(stages)-1].Stage == settled
			})
			lost, err := s.h.lostAskCopies(ctx, []*service.Ask{{CorrelationID: cid, ToPeerID: id}})
			if err != nil || lost[cid] != want {
				t.Fatalf("lost = %v %v, want %q", lost, err, want)
			}
		})
	}
}
