package service

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

var wireNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

type fakeWireLedger struct {
	rows   map[string][]state.TraceRow
	single int             // StagesFor calls
	many   int             // StagesForMany calls
	turns  map[string]int  // peer -> assistant turns in any window
	queued map[string]bool // delivery ids still in the queue
	copies map[string]bool // correlation_id|peer_id ask copies still in the queue
	onCopy func()          // runs inside AskCopyQueued, as a replay finishing then would
}

func (f *fakeWireLedger) DeliveryQueued(_ context.Context, id string, _ time.Time) (bool, error) {
	return f.queued[id], nil
}

func (f *fakeWireLedger) AskCopyQueued(_ context.Context, cid, peer string, _ time.Time) (bool, error) {
	if f.onCopy != nil {
		f.onCopy()
	}
	return f.copies[cid+"|"+peer], nil
}

// queue puts peer's copy of ask cid in the fake queue.
func (f *fakeWireLedger) queue(cid, peer string) {
	if f.copies == nil {
		f.copies = map[string]bool{}
	}
	f.copies[cid+"|"+peer] = true
}

func (f *fakeWireLedger) add(id, kind, stage, status, peer, from string, at time.Time, detail map[string]any) {
	if f.rows == nil {
		f.rows = map[string][]state.TraceRow{}
	}
	f.rows[id] = append(f.rows[id], state.TraceRow{TraceID: id, Kind: kind, Seq: len(f.rows[id]) + 1, Stage: stage, Status: status,
		PeerID: peer, FromPeerID: from, TS: at.Format("2006-01-02T15:04:05.000Z"), Detail: detail})
}

func (f *fakeWireLedger) TraceThreadsSince(_ context.Context, since time.Time) ([]state.TraceThread, error) {
	var out []state.TraceThread
	for id, rows := range f.rows {
		last := rows[len(rows)-1].TS
		if last >= since.Format("2006-01-02T15:04:05.000Z") {
			out = append(out, state.TraceThread{TraceID: id, Kind: rows[0].Kind, LastTS: last})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastTS != out[j].LastTS {
			return out[i].LastTS > out[j].LastTS
		}
		return out[i].TraceID > out[j].TraceID
	})
	return out, nil
}

func (f *fakeWireLedger) StagesFor(_ context.Context, id string) ([]state.TraceRow, error) {
	f.single++
	return f.rows[id], nil
}

func (f *fakeWireLedger) StagesForMany(_ context.Context, ids []string) (map[string][]state.TraceRow, error) {
	f.many++
	out := map[string][]state.TraceRow{}
	for _, id := range ids {
		if rows, ok := f.rows[id]; ok {
			out[id] = rows
		}
	}
	return out, nil
}

func (f *fakeWireLedger) AssistantTurnsBetween(_ context.Context, peer string, _, _ time.Time) (int, error) {
	return f.turns[peer], nil
}

type fakeWirePeers map[proto.PeerID]*proto.Peer

func (f fakeWirePeers) GetPeer(id proto.PeerID) (*proto.Peer, bool) {
	p, ok := f[id]
	return p, ok
}

func wirePeer(id, name, circle string, role proto.PeerRole, status proto.PeerStatus) *proto.Peer {
	return &proto.Peer{PeerID: proto.PeerID(id), DisplayName: proto.DisplayName(name), Circle: circle, Role: role, Status: status}
}

func newTestWire(ledger *fakeWireLedger, peers fakeWirePeers) (*Wire, *AskTracker) {
	asks := NewAskTracker(time.Hour)
	w := NewWire(asks, ledger, peers, &fakeWireVisibility{}, config.Defaults().Wire.Stuck)
	w.now = func() time.Time { return wireNow }
	return w, asks
}

func testPeers() fakeWirePeers {
	return fakeWirePeers{
		"repow-a": wirePeer("repow-a", "alpha", "dev", proto.RoleAgent, proto.StatusOnline),
		"repow-b": wirePeer("repow-b", "beta", "dev", proto.RoleAgent, proto.StatusOnline),
		"repow-c": wirePeer("repow-c", "gamma", "ops", proto.RoleAgent, proto.StatusOffline),
		"repow-h": wirePeer("repow-h", "telegram", "dev", proto.RoleHuman, proto.StatusOnline),
	}
}

func TestWireReducesAskHistoryFromTheLedger(t *testing.T) {
	ctx := context.Background()
	ledger := &fakeWireLedger{}
	at := wireNow.Add(-2 * time.Hour)
	// Closed after a delegation that was rolled back once.
	ledger.add("ask-closed", "ask", "created", "ok", "repow-b", "repow-a", at, map[string]any{"text": "SECRET-ASK"})
	ledger.add("ask-closed", "ask", "thread_input_accepted", "ok", "repow-b", "repow-a", at.Add(time.Minute), nil)
	ledger.add("ask-closed", "ask", "delegated", "ok", "repow-c", "repow-a", at.Add(2*time.Minute), map[string]any{"note": "SECRET-NOTE"})
	ledger.add("ask-closed", "ask", "delegate_failed", "fail", "repow-b", "repow-a", at.Add(3*time.Minute), map[string]any{"error": "SECRET-ERR"})
	ledger.add("ask-closed", "ask", "closed", "ok", "repow-b", "repow-a", at.Add(4*time.Minute), map[string]any{"close_reason": "acked", "reply": "SECRET-REPLY"})
	// The tracker lost it without a closed stage.
	ledger.add("ask-lost", "ask", "created", "ok", "repow-b", "repow-a", at, nil)
	w, _ := newTestWire(ledger, testPeers())

	closed, ok, err := w.Thread(ctx, "ask-closed")
	if err != nil || !ok {
		t.Fatalf("thread: %v %v", ok, err)
	}
	if closed.State != "acked" || closed.Open || closed.Holder.Name != "beta" || len(closed.Via) != 0 || closed.From.Name != "alpha" {
		t.Fatalf("closed thread = %+v", closed)
	}
	if lost, _, _ := w.Thread(ctx, "ask-lost"); lost.State != "unknown" || lost.Open {
		t.Fatalf("lost thread = %+v", lost)
	}
	// An operator's reassign is a hop like a delegation.
	ledger.add("ask-moved", "ask", "created", "ok", "repow-b", "repow-a", at, nil)
	ledger.add("ask-moved", "ask", "reassigned", "ok", "repow-c", "repow-a", at.Add(time.Minute), map[string]any{"by": "operator"})
	ledger.add("ask-moved", "ask", "closed", "ok", "repow-c", "repow-a", at.Add(2*time.Minute), map[string]any{"close_reason": "cancelled"})
	if moved, _, _ := w.Thread(ctx, "ask-moved"); moved.Holder.Name != "gamma" || len(moved.Via) != 1 || moved.State != "cancelled" {
		t.Fatalf("reassigned thread = %+v", moved)
	}

	// No text, note, error or reply reaches the envelope, as text or JSON.
	raw, _ := json.Marshal(closed)
	page, _ := w.Threads(ctx, WireFilter{})
	for _, out := range []string{closed.Text(0), string(raw), page.Text(wireNow)} {
		if strings.Contains(out, "SECRET") {
			t.Fatalf("envelope leaked text:\n%s", out)
		}
	}
}

func TestWireOpenAsksComeFromTheTracker(t *testing.T) {
	ctx := context.Background()
	ledger := &fakeWireLedger{}
	w, asks := newTestWire(ledger, testPeers())
	// A /query-style ask writes no ledger history but still shows while open.
	cid, err := asks.Register(ctx, RegisterAskParams{FromPeerID: "repow-a", FromPeerName: "alpha", ToPeerID: "repow-b", ToPeerName: "beta", Text: "SECRET", SkipHistory: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := asks.Claim(cid); err != nil {
		t.Fatal(err)
	}
	if _, _, err := asks.Delegate(ctx, cid, DelegateParams{By: "repow-b", To: "repow-c", ToName: "gamma"}); err != nil {
		t.Fatal(err)
	}
	asks.Release(cid)
	got, ok, _ := w.Thread(ctx, cid)
	if !ok || !got.Open || got.State != "delegated" || got.Holder.Name != "gamma" || len(got.Via) != 1 || got.Via[0].Name != "beta" {
		t.Fatalf("thread = %+v", got)
	}
	if page, _ := w.Threads(ctx, WireFilter{}); len(page.Threads) != 1 || page.Threads[0].ID != cid {
		t.Fatalf("page = %+v", page)
	}
}

func TestWireStuckSignalsCountFromTheCurrentAssignment(t *testing.T) {
	ctx := context.Background()
	ledger := &fakeWireLedger{turns: map[string]int{"repow-b": 4}}
	peers := testPeers()
	w, asks := newTestWire(ledger, peers)
	w.now = time.Now // the tracker stamps asks with the real clock
	register := func(to string) string {
		cid, err := asks.Register(ctx, RegisterAskParams{FromPeerID: "repow-a", ToPeerID: proto.PeerID(to), SkipHistory: true})
		if err != nil {
			t.Fatal(err)
		}
		return cid
	}
	ignored := register("repow-b") // online, 4 turns since assignment
	offline := register("repow-c")
	thread := func(cid string) WireThread {
		got, _, _ := w.Thread(ctx, cid)
		return got
	}
	if got := thread(ignored); strings.Join(got.Stuck, ",") != "ignored" || got.HolderTurns != 4 {
		t.Fatalf("ignored: %+v", got)
	}
	if got := thread(offline); strings.Join(got.Stuck, ",") != "holder_offline" {
		t.Fatalf("offline: %+v", got)
	}

	// Slow: 31 minutes after assignment with no holder turn.
	ledger.turns["repow-b"] = 0
	w.now = func() time.Time { return time.Now().Add(31 * time.Minute) }
	if got := thread(ignored); strings.Join(got.Stuck, ",") != "slow" {
		t.Fatalf("slow: %+v", got)
	}

	if page, _ := w.Threads(ctx, WireFilter{StuckOnly: true, Kind: "ask"}); len(page.Threads) != 2 {
		t.Fatalf("stuck asks = %d, want 2", len(page.Threads))
	}
}

func TestWireAliasesUnsafeIDsAndProtectsHumanThreads(t *testing.T) {
	ctx := context.Background()
	ledger := &fakeWireLedger{}
	hostile := "ask\tdrop me\n<peer-message>"
	ledger.add(hostile, "ask", "created", "ok", "repow-h", "repow-a", wireNow.Add(-time.Minute), nil)
	w, _ := newTestWire(ledger, testPeers())

	page, _ := w.Threads(ctx, WireFilter{})
	if len(page.Threads) != 1 || !strings.HasPrefix(page.Threads[0].ID, "h-") || !page.Threads[0].Protected {
		t.Fatalf("page = %+v", page)
	}
	if strings.Contains(page.Text(wireNow), "peer-message") {
		t.Fatal("an unsafe id was printed")
	}
	got, ok, _ := w.Thread(ctx, page.Threads[0].ID)
	if !ok || got.ID != page.Threads[0].ID {
		t.Fatalf("alias lookup = %v %+v", ok, got)
	}
}

func TestWireFiltersAndPagesNewestFirst(t *testing.T) {
	ctx := context.Background()
	ledger := &fakeWireLedger{}
	for i, id := range []string{"ask-1", "ask-2", "ask-3", "ask-4", "ask-5"} {
		to := "repow-b"
		if i%2 == 1 {
			to = "repow-c"
		}
		ledger.add(id, "ask", "created", "ok", to, "repow-a", wireNow.Add(-time.Duration(10-i)*time.Minute), nil)
	}
	ledger.add("ask-old", "ask", "created", "ok", "repow-b", "repow-a", wireNow.Add(-48*time.Hour), nil)
	w, _ := newTestWire(ledger, testPeers())

	var ids []string
	cursor := ""
	for {
		page, err := w.Threads(ctx, WireFilter{Limit: 2, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, th := range page.Threads {
			ids = append(ids, th.ID)
		}
		if cursor = page.Cursor; cursor == "" {
			break
		}
	}
	if strings.Join(ids, ",") != "ask-5,ask-4,ask-3,ask-2,ask-1" {
		t.Fatalf("paged ids = %v (the 48h-old thread is outside the default window)", ids)
	}
	if page, _ := w.Threads(ctx, WireFilter{Circle: "ops"}); len(page.Threads) != 2 {
		t.Fatalf("circle ops = %d threads, want 2", len(page.Threads))
	}
	if page, _ := w.Threads(ctx, WireFilter{Peer: "@gamma", Since: 72 * time.Hour}); len(page.Threads) != 2 {
		t.Fatalf("peer gamma = %d threads, want 2", len(page.Threads))
	}
	if page, _ := w.Threads(ctx, WireFilter{Since: 72 * time.Hour}); len(page.Threads) != 6 {
		t.Fatalf("72h window = %d threads, want 6", len(page.Threads))
	}
	if _, err := w.Threads(ctx, WireFilter{Cursor: "not-a-cursor"}); err != ErrWireCursor {
		t.Fatalf("bad cursor: %v", err)
	}
}

// Stage sequences as the messaging routes and the ask lifecycle record them
// (hub/routes_messaging.go, hub/testdata/ask_characterization).
func TestWireReadsTheStagesTheDaemonWrites(t *testing.T) {
	ctx := context.Background()
	ledger := &fakeWireLedger{queued: map[string]bool{}}
	w, _ := newTestWire(ledger, testPeers())
	at := time.Now().Add(-20 * time.Minute)
	w.now = time.Now
	notify := func(id string, stages ...state.TraceRow) {
		ledger.add(id, "notify", "created", "", "", "repow-a", at, map[string]any{"to_peer": "beta"})
		ledger.add(id, "notify", "resolved_peer", "", "repow-b", "repow-a", at, nil)
		for _, st := range stages {
			ledger.add(id, "notify", st.Stage, st.Status, "repow-b", "repow-a", at, st.Detail)
		}
	}
	notify("notif-queued", state.TraceRow{Stage: "pending", Detail: map[string]any{"reason": "offline"}})
	ledger.queued["notif-queued"] = true
	notify("notif-drained", state.TraceRow{Stage: "pending"})
	notify("notif-receipt", state.TraceRow{Stage: "thread_input_accepted"})
	notify("notif-noreceipt", state.TraceRow{Stage: "websocket_sent", Detail: map[string]any{"transport": "ws", "verified": false}})
	notify("notif-remote", state.TraceRow{Stage: "remote_queued"})
	notify("notif-failed", state.TraceRow{Stage: "no_connection", Status: "fail"})
	// The queue's own outcomes for a queued notify.
	notify("notif-dequeued", state.TraceRow{Stage: "pending"}, state.TraceRow{Stage: state.QueueDequeued, Status: "ok"})
	notify("notif-expired", state.TraceRow{Stage: "pending"}, state.TraceRow{Stage: state.QueueExpired, Status: "fail"})
	notify("notif-dropped", state.TraceRow{Stage: "pending"}, state.TraceRow{Stage: state.QueueDropped, Status: "fail", Detail: map[string]any{"reason": "queue_cap"}})
	notify("notif-lost", state.TraceRow{Stage: "pending"}, state.TraceRow{Stage: state.QueueLost, Status: "fail"})
	for id, want := range map[string]string{
		"notif-queued": "queued undelivered", "notif-drained": "unverified", "notif-receipt": "delivered",
		"notif-noreceipt": "unverified", "notif-remote": "remote_queued", "notif-failed": "failed",
		"notif-dequeued": "dequeued", "notif-expired": "expired", "notif-dropped": "dropped", "notif-lost": "lost",
	} {
		got, _, err := w.Thread(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if s := strings.TrimSpace(got.State + " " + strings.Join(got.Stuck, ",")); s != want {
			t.Errorf("%s = %q, want %q", id, s, want)
		}
	}

	// A busy holder: the recorded ask stages for a deferred delivery.
	raw, err := os.ReadFile(filepath.Join("..", "hub", "testdata", "ask_characterization", "defaults__deferred_busy_target.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Traces []struct {
			Stage, Status, Peer, From string
			Detail                    map[string]any
		} `json:"traces"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil || len(fixture.Traces) == 0 {
		t.Fatalf("fixture: %v", err)
	}
	cid, err := w.asks.Register(ctx, RegisterAskParams{FromPeerID: "repow-a", ToPeerID: "repow-b", SkipHistory: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range fixture.Traces {
		ledger.add(cid, "ask", st.Stage, st.Status, st.Peer, st.From, time.Now(), st.Detail)
	}
	ledger.queue(cid, "repow-b")
	if got, _, _ := w.Thread(ctx, cid); got.State != "deferred" {
		t.Fatalf("busy holder: state %q, want deferred", got.State)
	}
	// The queue, not the stages, says whether the holder can still take it:
	// with its copy gone and no delivery stage, it is unconfirmed (#1488).
	ledger.copies[cid+"|repow-b"] = false
	if got, _, _ := w.Thread(ctx, cid); got.State != "unconfirmed" || !got.Open {
		t.Fatalf("busy holder, copy gone: state %q open %v, want open unconfirmed", got.State, got.Open)
	}
	// A replay that finishes between the stage read and the queue read wrote
	// its receipt before its row left: the Wire reads the stages again.
	ledger.onCopy = func() {
		ledger.onCopy = nil
		ledger.add(cid, "ask", "thread_input_accepted", "ok", "repow-b", "repow-a", time.Now(), map[string]any{"transport": "ws_replay"})
	}
	if got, _, _ := w.Thread(ctx, cid); got.State != "delivered" {
		t.Fatalf("taken during the read: state %q, want delivered", got.State)
	}

	// An open ask whose holder's queued copy never reached it reads
	// undelivered, and a stage for another peer says nothing of it (#1470).
	warned := func(peer string) string {
		cid, err := w.asks.Register(ctx, RegisterAskParams{FromPeerID: "repow-a", ToPeerID: "repow-b", SkipHistory: true})
		if err != nil {
			t.Fatal(err)
		}
		ledger.add(cid, "ask", "created", "ok", "repow-b", "repow-a", time.Now(), nil)
		ledger.add(cid, "ask", "pending", "ok", "repow-b", "repow-a", time.Now(), map[string]any{"reason": "offline"})
		ledger.add(cid, "ask", "undelivered", "fail", peer, "repow-a", time.Now(), map[string]any{"queue_outcome": state.QueueLost})
		got, _, _ := w.Thread(ctx, cid)
		return got.State
	}
	if got := warned("repow-b"); got != "undelivered" {
		t.Fatalf("warned ask: state %q, want undelivered", got)
	}
	if got := warned("repow-c"); got == "undelivered" {
		t.Fatal("another peer's undelivered stage marked the holder's ask")
	}
	// A reminder that reaches the holder afterwards shows it has the ask
	// (Codex review of #1502).
	reminded := func() string {
		cid, err := w.asks.Register(ctx, RegisterAskParams{FromPeerID: "repow-a", ToPeerID: "repow-b", SkipHistory: true})
		if err != nil {
			t.Fatal(err)
		}
		ledger.add(cid, "ask", "created", "ok", "repow-b", "repow-a", time.Now(), nil)
		ledger.add(cid, "ask", "undelivered", "fail", "repow-b", "repow-a", time.Now(), map[string]any{"queue_outcome": state.QueueLost})
		ledger.add(cid, "ask", "reminded", "delivered", "repow-b", "repow-a", time.Now(), nil)
		got, _, _ := w.Thread(ctx, cid)
		return got.State
	}
	if got := reminded(); got != "delivered" {
		t.Fatalf("a reminder reached the holder: state %q, want delivered", got)
	}

	// An ask queued behind an ACP holder's turn is deferred until its
	// prompt is written, then delivered (#1450).
	acp := func() string {
		cid, err := w.asks.Register(ctx, RegisterAskParams{FromPeerID: "repow-a", ToPeerID: "repow-b", SkipHistory: true})
		if err != nil {
			t.Fatal(err)
		}
		ledger.add(cid, "ask", "created", "ok", "repow-b", "repow-a", time.Now(), nil)
		ledger.add(cid, "ask", "acp_queued", "ok", "repow-b", "repow-a", time.Now(), map[string]any{"note": "queued in the agent's inbox"})
		return cid
	}
	waiting, written := acp(), acp()
	ledger.queue(waiting, "repow-b")
	ledger.add(written, "ask", "thread_input_accepted", "ok", "repow-b", "repow-a", time.Now(), map[string]any{"transport": "acp"})
	// Delegated to gamma before the former holder's queue stage was
	// written: that stage says nothing of gamma's delivery.
	movedACP, err := w.asks.Register(ctx, RegisterAskParams{FromPeerID: "repow-a", ToPeerID: "repow-b", SkipHistory: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.asks.Claim(movedACP); err != nil {
		t.Fatal(err)
	}
	if _, _, err = w.asks.Delegate(ctx, movedACP, DelegateParams{To: "repow-c", ToName: "gamma"}); err != nil {
		t.Fatal(err)
	}
	ledger.add(movedACP, "ask", "created", "ok", "repow-b", "repow-a", time.Now(), nil)
	ledger.add(movedACP, "ask", "delegated", "ok", "repow-c", "repow-b", time.Now(), nil)
	ledger.add(movedACP, "ask", "acp_queued", "ok", "repow-b", "repow-a", time.Now(), nil)
	// A former holder's receipt, written after the ask moved on (a replay it
	// took late), says nothing of the new holder's copy; the new holder's
	// own receipt does (#1488 review).
	movedThenTaken := func(taker string) string {
		cid, err := w.asks.Register(ctx, RegisterAskParams{FromPeerID: "repow-a", ToPeerID: "repow-b", SkipHistory: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.asks.Claim(cid); err != nil {
			t.Fatal(err)
		}
		if _, _, err = w.asks.Delegate(ctx, cid, DelegateParams{To: "repow-c", ToName: "gamma"}); err != nil {
			t.Fatal(err)
		}
		ledger.add(cid, "ask", "created", "ok", "repow-b", "repow-a", time.Now(), nil)
		ledger.add(cid, "ask", "delegated", "ok", "repow-c", "repow-b", time.Now(), nil)
		ledger.add(cid, "ask", "thread_input_accepted", "ok", taker, "repow-a", time.Now(), map[string]any{"transport": "ws_replay"})
		return cid
	}
	lateFormer, takenByNew := movedThenTaken("repow-b"), movedThenTaken("repow-c")
	for cid, want := range map[string]string{waiting: "deferred", written: "delivered", movedACP: "delegated", lateFormer: "delegated", takenByNew: "delivered"} {
		if got, _, _ := w.Thread(ctx, cid); got.State != want || !got.Open {
			t.Errorf("acp ask %s: state %q open %v, want open %q", cid, got.State, got.Open, want)
		}
	}

	// The human's mail to another machine whose confirmation was lost: the
	// inbox writes its doubt with the human as the stage's peer. The thread
	// is closed, uncertain, and held by its recipient, or by no one on a row
	// from before the stage named one (#1442).
	uncertain := func(id string, detail map[string]any) {
		ledger.add(id, "notify", state.StageDeliveryUncertain, "uncertain", "repow-h", "", at, detail)
	}
	uncertain("notif-uncertain", map[string]any{"item_id": "inb-1", "warning": "uncertain", "to_peer": "beta:repow-x"})
	uncertain("notif-uncertain-legacy", map[string]any{"item_id": "inb-2", "warning": "uncertain"})
	// Its recipient's read receipt, kept on the human's item, settles it.
	uncertain("notif-uncertain-read", map[string]any{"item_id": "inb-3", "warning": "uncertain", "to_peer": "beta:repow-x"})
	ledger.add("notif-uncertain-read", "notify", state.StageRecipientRead, "ok", "beta:repow-x", "repow-h", at, map[string]any{"item_id": "inb-3"})
	// A surface read the item first, writing a stage with the human as its
	// peer: the doubt's named recipient still holds it.
	ledger.add("notif-uncertain-surface", "notify", "inbox_read", "", "repow-h", "repow-h", at, map[string]any{"item_id": "inb-4", "surface": "dashboard"})
	uncertain("notif-uncertain-surface", map[string]any{"item_id": "inb-4", "warning": "uncertain", "to_peer": "beta:repow-x"})
	// Mail with no doubt that a surface read before its recipient did: the
	// receipt names the recipient.
	ledger.add("notif-surface-then-read", "notify", "inbox_read", "", "repow-h", "repow-h", at, map[string]any{"item_id": "inb-5", "surface": "dashboard"})
	ledger.add("notif-surface-then-read", "notify", state.StageRecipientRead, "ok", "beta:repow-x", "repow-h", at, map[string]any{"item_id": "inb-5"})
	for id, want := range map[string]struct {
		state  string
		holder proto.PeerID
	}{
		"notif-uncertain":         {"remote_uncertain", "beta:repow-x"},
		"notif-uncertain-legacy":  {"remote_uncertain", ""},
		"notif-uncertain-read":    {"delivered", "beta:repow-x"},
		"notif-uncertain-surface": {"remote_uncertain", "beta:repow-x"},
		"notif-surface-then-read": {"delivered", "beta:repow-x"},
	} {
		got, _, err := w.Thread(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Open || got.State != want.state || got.Holder.PeerID != want.holder {
			t.Errorf("%s = open %v, state %q, holder %q; want closed %s held by %q", id, got.Open, got.State, got.Holder.PeerID, want.state, want.holder)
		}
	}

	// On an ask, a read receipt names its first recipient, not the holder
	// it was delegated to since: it is no delivery to that holder.
	moved, err := w.asks.Register(ctx, RegisterAskParams{FromPeerID: "repow-h", ToPeerID: "repow-b", SkipHistory: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.asks.Claim(moved); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.asks.Delegate(ctx, moved, DelegateParams{To: "repow-a", ToName: "alpha"}); err != nil {
		t.Fatal(err)
	}
	ledger.add(moved, "ask", "created", "ok", "repow-b", "repow-h", time.Now(), nil)
	ledger.add(moved, "ask", "delegated", "ok", "repow-a", "repow-b", time.Now(), nil)
	ledger.add(moved, "ask", state.StageRecipientRead, "ok", "repow-b", "repow-h", time.Now(), map[string]any{"item_id": "inb-6"})
	if got, _, _ := w.Thread(ctx, moved); got.State == "delivered" {
		t.Fatalf("an ask's receipt counted as delivery to its holder: %q", got.State)
	}

	// wire_show resolves only ask and notify threads.
	ledger.add("route-1", "route", "route_decision", "", "", "", at, nil)
	if _, ok, _ := w.Thread(ctx, "route-1"); ok {
		t.Fatal("a non-thread trace was shown")
	}
}

// A page of threads loads its stages with one grouped query per batch of
// candidates, never one query per thread, and paging is unchanged (#576).
func TestWireThreadsLoadStagesInBatches(t *testing.T) {
	ctx := context.Background()
	ledger := &fakeWireLedger{}
	for i := range 250 {
		ledger.add(fmt.Sprintf("ask-%03d", i), "ask", "created", "ok", "repow-b", "repow-a", wireNow.Add(-time.Duration(i)*time.Minute), provenance(recA, recB))
	}
	w, _ := newTestWire(ledger, testPeers())
	seen := map[string]bool{}
	cursor := ""
	for range 10 {
		page, err := w.Threads(ctx, WireFilter{Limit: 100, Since: 24 * time.Hour, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, th := range page.Threads {
			if seen[th.ID] {
				t.Fatalf("%s shown twice", th.ID)
			}
			seen[th.ID] = true
		}
		if cursor = page.Cursor; cursor == "" {
			break
		}
	}
	if len(seen) != 250 || ledger.single != 0 || ledger.many != 3 {
		t.Fatalf("saw %d threads with %d single and %d grouped loads", len(seen), ledger.single, ledger.many)
	}
}
