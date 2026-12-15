package service

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

// surfaceTransport is a fake set of inbox surfaces: it records every frame
// each peer was handed and answers delivery acks from a per-peer script.
type surfaceTransport struct {
	mu        sync.Mutex
	connected map[proto.PeerID]bool
	frames    map[proto.PeerID][]map[string]any
	receipts  map[proto.PeerID]func(frame map[string]any) map[string]any
}

func newSurfaceTransport(connected ...proto.PeerID) *surfaceTransport {
	t := &surfaceTransport{connected: map[proto.PeerID]bool{}, frames: map[proto.PeerID][]map[string]any{},
		receipts: map[proto.PeerID]func(map[string]any) map[string]any{}}
	for _, id := range connected {
		t.connected[id] = true
	}
	return t
}

func (t *surfaceTransport) record(id proto.PeerID, v any) map[string]any {
	frame, _ := v.(map[string]any)
	t.mu.Lock()
	t.frames[id] = append(t.frames[id], frame)
	t.mu.Unlock()
	return frame
}

func (t *surfaceTransport) Send(_ context.Context, id proto.PeerID, v any) error {
	t.record(id, v)
	return nil
}

func (t *surfaceTransport) SendAndWaitDeliveryAck(_ context.Context, id proto.PeerID, v any, _ time.Duration) (map[string]any, error) {
	frame := t.record(id, v)
	t.mu.Lock()
	receipt := t.receipts[id]
	t.mu.Unlock()
	if receipt == nil {
		return nil, nil
	}
	return receipt(frame), nil
}

func (t *surfaceTransport) framesFor(id proto.PeerID) []map[string]any {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]map[string]any(nil), t.frames[id]...)
}

func (t *surfaceTransport) IsConnected(id proto.PeerID) bool { return t.connected[id] }
func (t *surfaceTransport) GetAllSessions() []proto.PeerID {
	var out []proto.PeerID
	for id := range t.connected {
		out = append(out, id)
	}
	return out
}
func (t *surfaceTransport) ConnectionPaneID(proto.PeerID) (string, bool) { return "", false }
func (t *surfaceTransport) Ping(context.Context, proto.PeerID, time.Duration) (map[string]any, error) {
	return nil, nil
}

func (r *fakeRegistry) UpdateMetadataByName(_ context.Context, identifier string, metadata map[string]any) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.peers {
		if string(p.PeerID) == identifier {
			if p.Metadata == nil {
				p.Metadata = map[string]any{}
			}
			for k, v := range metadata {
				p.Metadata[k] = v
			}
			return true, nil
		}
	}
	return false, nil
}

type inboxFixture struct {
	store     *state.Store
	reg       *fakeRegistry
	transport *surfaceTransport
	asks      *AskTracker
	inbox     *Inbox
	delivery  *PeerDelivery
	human     *proto.Peer
	telegram  *proto.Peer
	slack     *proto.Peer
	alpha     *proto.Peer
	beta      *proto.Peer
}

func newInboxFixture(t *testing.T, cfg config.HumanConfig) *inboxFixture {
	t.Helper()
	store, err := state.NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	f := &inboxFixture{store: store}
	f.human = &proto.Peer{PeerID: "repow-h", DisplayName: "prass", Role: proto.RoleHuman, Status: proto.StatusOnline, Path: "/human"}
	// telegram declares the inbox capability; slack is a legacy bridge.
	f.telegram = &proto.Peer{PeerID: "repow-tg", DisplayName: "telegram", Role: proto.RoleService, Status: proto.StatusOnline, Path: "/telegram",
		Metadata: map[string]any{"capabilities": []string{proto.CapInboxSurface}}}
	f.slack = &proto.Peer{PeerID: "repow-sl", DisplayName: "slack", Role: proto.RoleService, Status: proto.StatusOnline, Path: "/slack"}
	f.alpha = peerWith("repow-a", "alpha", "1", proto.StatusOnline)
	f.beta = peerWith("repow-b", "beta", "1", proto.StatusOnline)
	f.reg = &fakeRegistry{peers: []*proto.Peer{f.human, f.telegram, f.slack, f.alpha, f.beta}}
	f.transport = newSurfaceTransport(f.telegram.PeerID, f.slack.PeerID, f.alpha.PeerID, f.beta.PeerID)
	f.transport.receipts[f.telegram.PeerID] = func(map[string]any) map[string]any {
		return map[string]any{"status": "pushed", "surface_ref": "555"}
	}
	f.asks = NewAskTracker(0)
	f.inbox = NewInbox(store, f.reg, f.transport, f.asks, cfg)
	f.inbox.SetHuman(f.human.PeerID, f.human.DisplayName)
	f.delivery = NewPeerDelivery(f.reg, NewMessageRouter(f.transport, nil), f.transport, f.asks, nil).WithInbox(f.inbox)
	t.Cleanup(f.inbox.Close)
	return f
}

// settle waits for in-flight pushes without cancelling them (Close would).
func (f *inboxFixture) settle() { f.inbox.wg.Wait() }

func (f *inboxFixture) stages(t *testing.T, traceID string) []state.TraceRow {
	t.Helper()
	rows, err := f.store.StagesFor(context.Background(), traceID)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func stageNames(rows []state.TraceRow) []string {
	var out []string
	for _, r := range rows {
		out = append(out, r.Stage)
	}
	return out
}

func TestInboxNotifyStoresAndPushesToEverySurfaceWithReceipts(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{})
	ctx := context.Background()

	res, err := f.delivery.Notify(ctx, NotifyParams{FromPeer: "alpha", ToPeer: "prass", Text: "secret plan: ship v2", DeliveryID: "notif-delivery-t1"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Transport != "inbox" || !res.Delivered() || res.Reason != "inbox_stored" || res.Inbox == nil {
		t.Fatalf("notify to the human = %+v", res)
	}
	if got := strings.Join(res.Inbox.Surfaces, ","); got != "slack,telegram" {
		t.Fatalf("receipt surfaces = %q", got)
	}
	f.settle()

	tg := f.transport.framesFor(f.telegram.PeerID)
	if len(tg) != 1 || tg[0]["type"] != "inbox_item" || tg[0]["delivery_id"] != res.Inbox.ItemID {
		t.Fatalf("telegram frames = %+v", tg)
	}
	if item, _ := tg[0]["item"].(map[string]any); item["text"] != "secret plan: ship v2" || item["kind"] != "notify" || item["from"] != "alpha" {
		t.Fatalf("telegram item = %+v", tg[0]["item"])
	}
	sl := f.transport.framesFor(f.slack.PeerID)
	if len(sl) != 1 || sl[0]["type"] != "notify" || sl[0]["text"] != "secret plan: ship v2" {
		t.Fatalf("legacy slack frame = %+v", sl)
	}

	item, err := f.store.InboxItem(ctx, res.Inbox.ItemID)
	if err != nil || item == nil {
		t.Fatal(err)
	}
	if item.Kind != "notify" || item.CorrelationID != "" || len(item.Pushes) != 2 {
		t.Fatalf("stored item = %+v", item)
	}
	for _, p := range item.Pushes {
		if p.Status != state.PushPushed {
			t.Fatalf("push %+v not pushed", p)
		}
		if p.Surface == "telegram" && p.SurfaceRef != "555" {
			t.Fatalf("telegram ref not kept: %+v", p)
		}
	}

	rows := f.stages(t, "notif-delivery-t1")
	if got := strings.Join(stageNames(rows), ","); got != "inbox_stored,surface_pushed,surface_pushed" {
		t.Fatalf("stages = %s", got)
	}
	for _, r := range rows {
		raw, _ := json.Marshal(r.Detail)
		if strings.Contains(string(raw), "secret plan") {
			t.Fatalf("trace row %s carries message text: %s", r.Stage, raw)
		}
	}
	verified := map[string]any{}
	for _, r := range rows[1:] {
		verified[r.Detail["surface"].(string)] = r.Detail["verified"]
	}
	if verified["telegram"] != true || verified["slack"] != false {
		t.Fatalf("receipt proof wrong: %+v", verified)
	}
}

func TestInboxPushFailureAndMissingReceiptAreSurfaceFailed(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{})
	f.transport.receipts[f.telegram.PeerID] = func(map[string]any) map[string]any {
		return map[string]any{"status": "failed", "error_class": "rate_limited"}
	}
	f.transport.connected[f.slack.PeerID] = false
	ctx := context.Background()
	if _, err := f.delivery.Notify(ctx, NotifyParams{FromPeer: "alpha", ToPeer: "prass", Text: "x", DeliveryID: "notif-delivery-f1"}); err != nil {
		t.Fatal(err)
	}
	f.settle()
	f.transport.mu.Lock()
	f.transport.receipts[f.telegram.PeerID] = nil // never acks
	f.transport.mu.Unlock()
	if _, err := f.delivery.Notify(ctx, NotifyParams{FromPeer: "alpha", ToPeer: "prass", Text: "y", DeliveryID: "notif-delivery-f2"}); err != nil {
		t.Fatal(err)
	}
	f.settle()
	for traceID, class := range map[string]string{"notif-delivery-f1": "rate_limited", "notif-delivery-f2": "no_receipt"} {
		rows := f.stages(t, traceID)
		last := rows[len(rows)-1]
		if last.Stage != "surface_failed" || last.Status != "fail" || last.Detail["error_class"] != class || last.Detail["surface"] != "telegram" {
			t.Fatalf("%s: last stage = %+v", traceID, last)
		}
	}
}

func TestInboxThreadsRepliesOnlyOnTheHumansOwnAsks(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{})
	ctx := context.Background()
	mine, _ := f.asks.Register(ctx, RegisterAskParams{FromPeerID: f.human.PeerID, FromPeerName: f.human.DisplayName, ToPeerID: f.alpha.PeerID, ToPeerName: f.alpha.DisplayName, Text: "status?"})
	f.inbox.RecordOutbound(ctx, mine, f.alpha, "status?", "telegram", "100", "")
	foreign, _ := f.asks.Register(ctx, RegisterAskParams{FromPeerID: f.beta.PeerID, ToPeerID: f.alpha.PeerID, Text: "unrelated"})

	threaded, err := f.delivery.Notify(ctx, NotifyParams{FromPeer: "alpha", ToPeer: "prass", Text: "[ack #" + mine + " from @alpha] green", CorrelationID: mine, ThreadText: "green"})
	if err != nil {
		t.Fatal(err)
	}
	stray, err := f.delivery.Notify(ctx, NotifyParams{FromPeer: "alpha", ToPeer: "prass", Text: "fyi", CorrelationID: foreign, ThreadText: "fyi"})
	if err != nil {
		t.Fatal(err)
	}
	f.settle()

	item, _ := f.store.InboxItem(ctx, threaded.Inbox.ItemID)
	if item.Kind != "answer" || item.CorrelationID != mine || item.Text != "green" || item.TraceID != mine || item.TraceKind != "ask" {
		t.Fatalf("threaded reply = %+v", item)
	}
	strayItem, _ := f.store.InboxItem(ctx, stray.Inbox.ItemID)
	if strayItem.Kind != "notify" || strayItem.CorrelationID != "" {
		t.Fatalf("a foreign correlation_id must not thread: %+v", strayItem)
	}
	refs := map[string]any{}
	for _, frame := range f.transport.framesFor(f.telegram.PeerID) {
		item, _ := frame["item"].(map[string]any)
		refs[item["id"].(string)] = frame["reply_to_ref"]
	}
	if refs[threaded.Inbox.ItemID] != "100" || refs[stray.Inbox.ItemID] != "" {
		t.Fatalf("reply_to_ref = %+v", refs)
	}
	if ask, _ := f.asks.Get(foreign); ask.Closed {
		t.Fatal("a notify must never touch an ask")
	}
}

func TestInboxAskBecomesAnAskItemWithItsQuestion(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{})
	ctx := context.Background()
	question := map[string]any{"kind": "choice", "options": []any{map[string]any{"id": "y", "title": "Yes"}}}
	cid, _ := f.asks.Register(ctx, RegisterAskParams{FromPeerID: f.alpha.PeerID, ToPeerID: f.human.PeerID, Text: "merge?", Question: question})
	res, err := f.delivery.DeliverAsk(ctx, DeliverAskParams{FromPeer: "alpha", ToPeer: "prass", Text: "merge?", CorrelationID: cid, Question: question})
	if err != nil {
		t.Fatal(err)
	}
	if res.Transport != "inbox" || res.Inbox == nil || res.HookDelivery["status"] != "inbox_stored" {
		t.Fatalf("ask to the human = %+v", res)
	}
	f.settle()
	item, _ := f.store.InboxItem(ctx, res.Inbox.ItemID)
	if item.Kind != "ask" || item.CorrelationID != cid || item.Question["kind"] != "choice" || item.TraceID != cid {
		t.Fatalf("ask item = %+v", item)
	}
	if ask, _ := f.asks.Get(cid); ask.Closed {
		t.Fatal("storing an ask must leave it open for the human's reply")
	}
}

func TestInboxBroadcastIsOptInPerInboxAndPerSurface(t *testing.T) {
	ctx := context.Background()
	off := newInboxFixture(t, config.HumanConfig{})
	sent, _ := off.delivery.Broadcast(ctx, "alpha", "deploy at noon", nil, true)
	off.settle()
	if items, _ := off.store.ListInbox(ctx, state.InboxFilter{}); len(items) != 0 {
		t.Fatalf("broadcast stored with human.broadcast off: %+v", items)
	}
	for _, name := range sent {
		if name == "prass" || name == "telegram" || name == "slack" {
			t.Fatalf("broadcast reached %s with the inbox default off", name)
		}
	}
	if frames := off.transport.framesFor(off.telegram.PeerID); len(frames) != 0 {
		t.Fatalf("telegram took a raw broadcast frame: %+v", frames)
	}

	on := newInboxFixture(t, config.HumanConfig{Broadcast: true, Surfaces: map[string]config.HumanSurfaceConfig{"telegram": {Broadcast: true}}})
	sent, _ = on.delivery.Broadcast(ctx, "alpha", "deploy at noon", nil, true)
	on.settle()
	items, _ := on.store.ListInbox(ctx, state.InboxFilter{})
	if len(items) != 1 || items[0].Kind != "broadcast" {
		t.Fatalf("opted-in broadcast not stored: %+v", items)
	}
	if !containsName(sent, "prass") {
		t.Fatalf("sent = %v, want the human", sent)
	}
	if frames := on.transport.framesFor(on.telegram.PeerID); len(frames) != 1 || frames[0]["type"] != "inbox_item" {
		t.Fatalf("opted-in telegram frames = %+v", frames)
	}
	if frames := on.transport.framesFor(on.slack.PeerID); len(frames) != 0 {
		t.Fatalf("slack did not opt in, got %+v", frames)
	}
}

func TestInboxStoreAfterCloseStoresWithoutPushing(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{})
	f.inbox.Close()
	res, err := f.delivery.Notify(context.Background(), NotifyParams{FromPeer: "alpha", ToPeer: "prass", Text: "late"})
	if err != nil || res.Inbox == nil {
		t.Fatalf("notify after close = %+v, %v", res, err)
	}
	if frames := f.transport.framesFor(f.telegram.PeerID); len(frames) != 0 {
		t.Fatalf("pushed after close: %+v", frames)
	}
}

func TestInboxSyncPresencePublishesLiveSurfaces(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{})
	f.transport.connected[f.slack.PeerID] = false
	f.inbox.SyncPresence(context.Background())
	if f.human.Metadata["surfaces_live"] != 1 {
		t.Fatalf("human metadata = %+v", f.human.Metadata)
	}
	surfaces, _ := f.human.Metadata["surfaces"].(map[string]any)
	if tg, _ := surfaces["telegram"].(map[string]any); tg["live"] != true {
		t.Fatalf("surfaces = %+v", surfaces)
	}
}

func containsName(names []proto.DisplayName, want string) bool {
	for _, n := range names {
		if string(n) == want {
			return true
		}
	}
	return false
}

// A broadcast the human sends by peer_id goes out under the human's name and
// role, live and deferred alike.
func TestHumanBroadcastByIDKeepsRole(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{})
	// beta is still seeding, so its copy is deferred behind the seed gate.
	f.beta.TurnState = proto.TurnPendingFirstTurn
	f.delivery.Broadcast(context.Background(), string(f.human.PeerID), "human instruction", nil, false)
	f.delivery.Close() // releases the seed gate and joins the deferred send
	for name, id := range map[string]proto.PeerID{"live": f.alpha.PeerID, "deferred": f.beta.PeerID} {
		frames := f.transport.framesFor(id)
		if len(frames) != 1 {
			t.Fatalf("%s frames = %+v", name, frames)
		}
		if frames[0]["from_role"] != "human" || frames[0]["from_peer"] != "prass" {
			t.Fatalf("%s human broadcast loses identity: %+v", name, frames[0])
		}
	}
}

// Display names are unique only per circle: an agent that shares the human's
// name is still an agent.
func TestAgentWithHumanDisplayNameIsNotHuman(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{})
	f.alpha.DisplayName = f.human.DisplayName
	if _, err := f.delivery.Notify(context.Background(), NotifyParams{FromPeer: string(f.alpha.PeerID), ToPeer: string(f.beta.PeerID), Text: "agent context"}); err != nil {
		t.Fatal(err)
	}
	frames := f.transport.framesFor(f.beta.PeerID)
	if len(frames) != 1 {
		t.Fatalf("frames = %+v", frames)
	}
	if frames[0]["from_role"] == "human" {
		t.Fatalf("agent elevated to human: %+v", frames[0])
	}
}

// A surface that rendered part of an item before failing still maps every
// message it sent back to the item, so a reply to any of them is understood.
func TestInboxPartialRenderMapsEveryRef(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{})
	f.transport.receipts[f.telegram.PeerID] = func(map[string]any) map[string]any {
		return map[string]any{"status": "failed", "error_class": "too_long", "surface_ref": "700", "surface_refs": []any{"700", "701"}}
	}
	res, err := f.delivery.Notify(context.Background(), NotifyParams{FromPeer: "alpha", ToPeer: "prass", Text: "long"})
	if err != nil {
		t.Fatal(err)
	}
	f.settle()
	for _, ref := range []string{"700", "701"} {
		item, err := f.inbox.BySurfaceRef(context.Background(), "telegram", ref)
		if err != nil || item == nil || item.ID != res.Inbox.ItemID {
			t.Fatalf("ref %s = %+v, %v", ref, item, err)
		}
		for _, push := range item.Pushes {
			if push.Surface == "telegram" && (push.Status != state.PushFailed || push.SurfaceRef != "700") {
				t.Fatalf("telegram push = %+v", push)
			}
		}
	}
}

// fakeLocalSurface is a daemon-rendered surface (the dashboard's shape).
type fakeLocalSurface struct {
	mu    sync.Mutex
	live  bool
	err   error
	items []string
}

func (s *fakeLocalSurface) Name() string { return "dashboard" }
func (s *fakeLocalSurface) Live() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.live
}
func (s *fakeLocalSurface) Push(_ context.Context, item *state.InboxItem) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items = append(s.items, item.ID)
	return s.err
}

func TestInboxLocalSurfaceReceiptsPresenceAndBroadcastOptIn(t *testing.T) {
	ctx := context.Background()
	f := newInboxFixture(t, config.HumanConfig{Broadcast: true})
	dash := &fakeLocalSurface{}
	f.inbox.AddSurface(dash)

	// Closed: no push, presence says so.
	res, _ := f.delivery.Notify(ctx, NotifyParams{FromPeer: "alpha", ToPeer: "prass", Text: "one"})
	f.settle()
	if strings.Join(res.Inbox.Surfaces, ",") != "slack,telegram" || len(dash.items) != 0 {
		t.Fatalf("closed dashboard pushed: %+v %v", res.Inbox, dash.items)
	}
	f.inbox.SyncPresence(ctx)
	if d, _ := f.human.Metadata["surfaces"].(map[string]any)["dashboard"].(map[string]any); d["live"] != false {
		t.Fatalf("surfaces = %+v", f.human.Metadata["surfaces"])
	}

	// Open: pushed and receipted, presence live.
	dash.live = true
	f.inbox.SyncPresence(ctx)
	if f.human.Metadata["surfaces_live"] != 3 {
		t.Fatalf("surfaces_live = %v", f.human.Metadata["surfaces_live"])
	}
	res, _ = f.delivery.Notify(ctx, NotifyParams{FromPeer: "alpha", ToPeer: "prass", Text: "two"})
	f.settle()
	if strings.Join(res.Inbox.Surfaces, ",") != "dashboard,slack,telegram" || len(dash.items) != 1 {
		t.Fatalf("open dashboard: %+v %v", res.Inbox, dash.items)
	}
	pushed := false
	for _, r := range f.stages(t, res.DeliveryID) {
		if r.Stage == "surface_pushed" && r.Detail["surface"] == "dashboard" && r.Detail["verified"] == true {
			pushed = true
		}
	}
	if !pushed {
		t.Fatalf("no dashboard surface_pushed: %v", stageNames(f.stages(t, res.DeliveryID)))
	}

	// A push that times out is a missing receipt.
	dash.err = context.DeadlineExceeded
	res, _ = f.delivery.Notify(ctx, NotifyParams{FromPeer: "alpha", ToPeer: "prass", Text: "three"})
	f.settle()
	failed := false
	for _, r := range f.stages(t, res.DeliveryID) {
		if r.Stage == "surface_failed" && r.Detail["surface"] == "dashboard" && r.Detail["error_class"] == "no_receipt" {
			failed = true
		}
	}
	if !failed {
		t.Fatalf("no dashboard surface_failed: %v", f.stages(t, res.DeliveryID))
	}

	// Broadcasts reach the dashboard only when it opted in.
	dash.err, dash.items = nil, nil
	_, _ = f.delivery.Broadcast(ctx, "alpha", "deploy at noon", nil, true)
	f.settle()
	if len(dash.items) != 0 {
		t.Fatalf("dashboard took a broadcast it did not opt in to: %v", dash.items)
	}
}

// itemTexts lists the texts of the inbox_item frames a surface was handed.
func itemTexts(frames []map[string]any) []string {
	var out []string
	for _, f := range frames {
		if item, _ := f["item"].(map[string]any); item != nil {
			out = append(out, item["text"].(string))
		}
	}
	return out
}

func (f *inboxFixture) notifyHuman(t *testing.T, text string) string {
	t.Helper()
	res, err := f.delivery.Notify(context.Background(), NotifyParams{FromPeer: "alpha", ToPeer: "prass", Text: text, DeliveryID: "notif-delivery-" + text})
	if err != nil {
		t.Fatal(err)
	}
	f.settle()
	time.Sleep(2 * time.Millisecond) // distinct created_at (millisecond precision)
	return res.Inbox.ItemID
}

// TestInboxCatchUpPushesWhatASurfaceMissed (#480): items stored while a
// surface was offline reach it when it reconnects, oldest first, once.
func TestInboxCatchUpPushesWhatASurfaceMissed(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{})
	ctx := context.Background()
	f.notifyHuman(t, "before")
	f.transport.connected[f.telegram.PeerID] = false
	f.notifyHuman(t, "a")
	read := f.notifyHuman(t, "b")
	f.notifyHuman(t, "c")
	item, _ := f.store.InboxItem(ctx, read)
	if err := f.inbox.MarkRead(ctx, item, "cli"); err != nil {
		t.Fatal(err)
	}

	f.transport.connected[f.telegram.PeerID] = true
	f.inbox.CatchUp(f.telegram, time.Now())
	f.settle()
	if got := strings.Join(itemTexts(f.transport.framesFor(f.telegram.PeerID)), ","); got != "before,a,c" {
		t.Fatalf("telegram saw %s, want before,a,c (read items skipped, oldest first)", got)
	}
	if rows := f.stages(t, "notif-delivery-a"); stageNames(rows)[len(rows)-1] != "surface_pushed" {
		t.Fatalf("catch-up push not traced: %v", stageNames(rows))
	}

	f.inbox.CatchUp(f.telegram, time.Now()) // a second connect pushes nothing again
	f.settle()
	if n := len(f.transport.framesFor(f.telegram.PeerID)); n != 3 {
		t.Fatalf("repeat catch-up re-pushed: %d frames", n)
	}
	if n := len(f.transport.framesFor(f.slack.PeerID)); n != 4 {
		t.Fatalf("slack was live throughout and must not be caught up: %d frames", n)
	}
}

// TestInboxCatchUpIsBoundedToTheNewest: a long outage pushes only the newest
// items, in order, and the older ones do not trickle in on later connects.
func TestInboxCatchUpIsBoundedToTheNewest(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{})
	f.inbox.catchUpLimit = 2
	f.transport.connected[f.telegram.PeerID] = false
	for _, text := range []string{"1", "2", "3", "4"} {
		f.notifyHuman(t, text)
	}
	f.transport.connected[f.telegram.PeerID] = true
	f.inbox.CatchUp(f.telegram, time.Now())
	f.settle()
	if got := strings.Join(itemTexts(f.transport.framesFor(f.telegram.PeerID)), ","); got != "3,4" {
		t.Fatalf("telegram saw %s, want 3,4", got)
	}

	f.transport.connected[f.telegram.PeerID] = false
	f.notifyHuman(t, "5")
	f.transport.connected[f.telegram.PeerID] = true
	f.inbox.CatchUp(f.telegram, time.Now())
	f.settle()
	if got := strings.Join(itemTexts(f.transport.framesFor(f.telegram.PeerID)), ","); got != "3,4,5" {
		t.Fatalf("telegram saw %s, want 3,4,5 (1 and 2 predate what it already has)", got)
	}
}

// TestInboxCatchUpKeepsBroadcastOptIn: a broadcast the surface did not opt
// into is not pushed by catch-up either.
func TestInboxCatchUpKeepsBroadcastOptIn(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{Broadcast: true})
	f.transport.connected[f.telegram.PeerID] = false
	if _, err := f.delivery.Broadcast(context.Background(), "alpha", "deploy at noon", nil, true); err != nil {
		t.Fatal(err)
	}
	f.settle()
	f.transport.connected[f.telegram.PeerID] = true
	f.inbox.CatchUp(f.telegram, time.Now())
	f.settle()
	if frames := f.transport.framesFor(f.telegram.PeerID); len(frames) != 0 {
		t.Fatalf("telegram did not opt into broadcasts, got %+v", frames)
	}
}

// TestInboxPushIsOncePerSurface: a catch-up racing the item's own push
// renders it once.
func TestInboxPushIsOncePerSurface(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{})
	id := f.notifyHuman(t, "x")
	item, _ := f.store.InboxItem(context.Background(), id)
	if f.inbox.claimPush(context.Background(), item.ID, "telegram") {
		f.inbox.push(item, surfaceTarget{name: "telegram", peer: f.telegram})
	}
	if n := len(f.transport.framesFor(f.telegram.PeerID)); n != 1 {
		t.Fatalf("item pushed %d times to one surface", n)
	}
}

// TestInboxCatchUpSurvivesALivePushFirst: an item pushed live after the
// surface reconnected, and recorded before the catch-up runs, must not hide
// the items it missed while it was down.
func TestInboxCatchUpSurvivesALivePushFirst(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{})
	f.notifyHuman(t, "seen")
	f.transport.connected[f.telegram.PeerID] = false
	f.notifyHuman(t, "missed")
	liveSince := time.Now()
	f.transport.connected[f.telegram.PeerID] = true
	f.notifyHuman(t, "live") // pushed and recorded before the catch-up starts
	f.inbox.CatchUp(f.telegram, liveSince)
	f.settle()
	if got := strings.Join(itemTexts(f.transport.framesFor(f.telegram.PeerID)), ","); got != "seen,live,missed" {
		t.Fatalf("telegram saw %s, want seen,live,missed", got)
	}
}

// TestInboxCatchUpSurvivesAStoreRacingTheConnect: an item stored just before
// the surface went live whose push lands after it must not hide what the
// surface missed either.
func TestInboxCatchUpSurvivesAStoreRacingTheConnect(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{})
	ctx := context.Background()
	f.notifyHuman(t, "seen")
	f.transport.connected[f.telegram.PeerID] = false
	f.notifyHuman(t, "missed")
	racer := &state.InboxItem{ID: state.NewInboxItemID(), Kind: InboxNotify, TraceID: "notif-delivery-racer", TraceKind: "notify",
		FromPeerID: string(f.alpha.PeerID), FromName: "alpha", ToPeerID: string(f.human.PeerID), ToName: "prass", Text: "racer"}
	if err := f.store.InsertInboxItem(ctx, racer); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	liveSince := time.Now()
	time.Sleep(2 * time.Millisecond)
	f.transport.connected[f.telegram.PeerID] = true
	if !f.inbox.claim(racer.ID, "telegram") {
		t.Fatal("claim")
	}
	f.inbox.push(racer, surfaceTarget{name: "telegram", peer: f.telegram}) // its push lands after the connect
	f.inbox.CatchUp(f.telegram, liveSince)
	f.settle()
	if got := strings.Join(itemTexts(f.transport.framesFor(f.telegram.PeerID)), ","); got != "seen,racer,missed" {
		t.Fatalf("telegram saw %s, want seen,racer,missed", got)
	}
}

// TestInboxCatchUpBoundCountsOnlyWhatTheSurfaceTakes: broadcasts a surface
// did not opt into do not use up the catch-up bound.
func TestInboxCatchUpBoundCountsOnlyWhatTheSurfaceTakes(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{Broadcast: true})
	f.inbox.catchUpLimit = 1
	f.transport.connected[f.telegram.PeerID] = false
	f.notifyHuman(t, "missed")
	if _, err := f.delivery.Broadcast(context.Background(), "alpha", "deploy at noon", nil, true); err != nil {
		t.Fatal(err)
	}
	f.settle()
	f.transport.connected[f.telegram.PeerID] = true
	f.inbox.CatchUp(f.telegram, time.Now())
	f.settle()
	if got := strings.Join(itemTexts(f.transport.framesFor(f.telegram.PeerID)), ","); got != "missed" {
		t.Fatalf("telegram saw %q, want missed", got)
	}
}

// TestInboxCatchUpBoundIgnoresLiveItems: items stored once the surface was
// live are pushed live; with their receipts outstanding they must not use up
// the bound meant for what the surface missed.
func TestInboxCatchUpBoundIgnoresLiveItems(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{})
	ctx := context.Background()
	f.inbox.catchUpLimit = 1
	f.transport.connected[f.telegram.PeerID] = false
	f.notifyHuman(t, "missed")
	liveSince := time.Now()
	f.transport.connected[f.telegram.PeerID] = true
	live := &state.InboxItem{ID: state.NewInboxItemID(), Kind: InboxNotify, TraceID: "notif-delivery-live", TraceKind: "notify",
		FromPeerID: string(f.alpha.PeerID), FromName: "alpha", ToPeerID: string(f.human.PeerID), ToName: "prass", Text: "live"}
	time.Sleep(2 * time.Millisecond)
	if err := f.store.InsertInboxItem(ctx, live); err != nil {
		t.Fatal(err)
	}
	if !f.inbox.claim(live.ID, "telegram") { // its live push is still awaiting a receipt
		t.Fatal("claim")
	}
	f.inbox.CatchUp(f.telegram, liveSince)
	f.settle()
	f.inbox.release(live.ID, "telegram")
	if got := strings.Join(itemTexts(f.transport.framesFor(f.telegram.PeerID)), ","); got != "missed" {
		t.Fatalf("telegram saw %q, want missed", got)
	}
}

// TestInboxCatchUpBoundHoldsOnTimestampTies: items stored in the same
// millisecond are still ordered, so one left out by the bound stays out.
func TestInboxCatchUpBoundHoldsOnTimestampTies(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{})
	ctx := context.Background()
	f.inbox.catchUpLimit = 2
	stamp := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	for _, text := range []string{"1", "2", "3"} {
		if err := f.store.InsertInboxItem(ctx, &state.InboxItem{ID: state.NewInboxItemID(), Kind: InboxNotify, TraceID: "notif-delivery-tie" + text,
			TraceKind: "notify", FromName: "alpha", ToPeerID: string(f.human.PeerID), ToName: "prass", Text: text, CreatedAt: stamp}); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(2 * time.Millisecond)
	f.inbox.CatchUp(f.telegram, time.Now())
	f.settle()
	time.Sleep(2 * time.Millisecond)
	f.inbox.CatchUp(f.telegram, time.Now())
	f.settle()
	if got := strings.Join(itemTexts(f.transport.framesFor(f.telegram.PeerID)), ","); got != "2,3" {
		t.Fatalf("telegram saw %s, want 2,3 (1 stays out)", got)
	}
}

// #591: the inbox plugs into the tracker's settle socket. An ask the human
// holds stops looking answerable when it moves away or closes, comes back
// answerable when a failed hand-off is undone, and each change is traced and
// published.
func TestInboxItemFollowsItsAsksAnswerability(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{})
	ctx := context.Background()
	f.asks.SetOnSettled(f.inbox.AskSettled)
	cid, _ := f.asks.Register(ctx, RegisterAskParams{FromPeerID: f.alpha.PeerID, ToPeerID: f.human.PeerID, Text: "merge?"})
	res, err := f.delivery.DeliverAsk(ctx, DeliverAskParams{FromPeer: "alpha", ToPeer: "prass", Text: "merge?", CorrelationID: cid})
	if err != nil {
		t.Fatal(err)
	}
	f.settle()
	item, _ := f.store.InboxItem(ctx, res.Inbox.ItemID)
	if !f.inbox.Answerable(item) {
		t.Fatal("a fresh ask to the human is not answerable")
	}
	updates := func() []map[string]any {
		f.settle()
		f.reg.mu.Lock()
		defer f.reg.mu.Unlock()
		var out []map[string]any
		for _, e := range f.reg.events {
			if e.typ == "inbox_updated" && e.payload["item_id"] == item.ID {
				out = append(out, e.payload)
			}
		}
		return out
	}

	// Moved away (a failed hand-off), then back.
	if _, err := f.asks.Claim(cid); err != nil {
		t.Fatal(err)
	}
	_, hop, err := f.asks.Reassign(ctx, cid, ReassignParams{By: "operator", To: f.beta.PeerID, ToName: f.beta.DisplayName, Reason: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if f.inbox.Answerable(item) {
		t.Fatal("answerable after the ask moved away")
	}
	if !f.asks.UndoDelegation(ctx, cid, hop) {
		t.Fatal("undo refused")
	}
	f.asks.Release(cid)
	// Published in the order the tracker reported them.
	if got := updates(); len(got) != 2 || got[0]["answerable"] != false || got[0]["reason"] != "moved" || got[1]["answerable"] != true || got[1]["reason"] != "returned" {
		t.Fatalf("updates after move and undo = %v", got)
	}

	// Closed by someone other than the human (the operator's cancel).
	f.asks.Resolve(ctx, cid, "cancelled", nil, nil)
	if got := updates(); len(got) != 3 || got[2]["answerable"] != false || got[2]["reason"] != "cancelled" {
		t.Fatalf("updates after cancel = %v", got)
	}
	if f.inbox.Answerable(item) {
		t.Fatal("answerable after the ask closed")
	}
	if stages := f.stages(t, cid); stages[len(stages)-1].Stage != "inbox_settled" {
		t.Fatalf("last stage = %s, want inbox_settled", stages[len(stages)-1].Stage)
	}

	// An ask the human is not party to changes nothing.
	other, _ := f.asks.Register(ctx, RegisterAskParams{FromPeerID: f.alpha.PeerID, ToPeerID: f.beta.PeerID, Text: "x"})
	f.asks.Close(ctx, other, "ack")
	if got := updates(); len(got) != 3 {
		t.Fatalf("an unrelated close published %v", got)
	}
}

// Events can reach the inbox out of the tracker's order (two goroutines
// unlocking at once); the older one is ignored, so the newest state stands.
func TestInboxIgnoresAnOlderSettle(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{})
	ctx := context.Background()
	cid, _ := f.asks.Register(ctx, RegisterAskParams{FromPeerID: f.alpha.PeerID, ToPeerID: f.human.PeerID, Text: "merge?"})
	if _, err := f.delivery.DeliverAsk(ctx, DeliverAskParams{FromPeer: "alpha", ToPeer: "prass", Text: "merge?", CorrelationID: cid}); err != nil {
		t.Fatal(err)
	}
	f.settle()
	ask, _ := f.asks.Get(cid)
	moved := *ask
	moved.ToPeerID, moved.ToPeerName = f.beta.PeerID, f.beta.DisplayName
	f.inbox.AskSettled(AskSettled{Ask: ask, Reason: "returned", MovedFrom: f.beta.PeerID, Seq: 2})
	f.inbox.AskSettled(AskSettled{Ask: &moved, Reason: "moved", MovedFrom: f.human.PeerID, Seq: 1})
	f.settle()
	f.reg.mu.Lock()
	defer f.reg.mu.Unlock()
	var reasons []any
	for _, e := range f.reg.events {
		if e.typ == "inbox_updated" {
			reasons = append(reasons, e.payload["reason"])
		}
	}
	if len(reasons) != 1 || reasons[0] != "returned" {
		t.Fatalf("published %v, want only the newer returned", reasons)
	}
	f.reg.mu.Unlock()

	// After a close, an older move that arrives late is ignored too.
	closed := *ask
	closed.Closed, closed.CloseReason = true, "cancelled"
	f.inbox.AskSettled(AskSettled{Ask: &closed, Reason: "cancelled", Seq: 4})
	f.inbox.AskSettled(AskSettled{Ask: ask, Reason: "returned", MovedFrom: f.beta.PeerID, Seq: 3})
	f.settle()
	f.reg.mu.Lock()
	var after []any
	for _, e := range f.reg.events {
		if e.typ == "inbox_updated" {
			after = append(after, e.payload["answerable"])
		}
	}
	if len(after) != 2 || after[1] != false {
		t.Fatalf("answerable published after the close = %v, want [true false]", after)
	}
}

// A progress thread never panics on a missing tracker or an ask the tracker
// no longer holds (#477): it is simply unthreaded.
func TestProgressThreadWithoutAnAsk(t *testing.T) {
	if got := (&Inbox{}).progressThread("ask-gone", "repow-a"); got != "" {
		t.Fatalf("no tracker: %q", got)
	}
	in := &Inbox{asks: NewAskTracker(0)}
	if got := in.progressThread("ask-gone", "repow-a"); got != "" {
		t.Fatalf("unknown ask: %q", got)
	}
}

// The human's notify to a peer whose inbox hands it over at once (an idle
// ACP peer reads it before the send returns) is recorded as its sent item
// read: the receipt is taken from the stored message, not the one loaded
// before the send (#1433 review).
func TestAHumansNotifyReadBeforeItsItemExistsIsRecordedRead(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{})
	ctx := context.Background()
	f.delivery.WithMessages(NewMessages(f.store))
	f.transport.receipts[f.alpha.PeerID] = func(frame map[string]any) map[string]any {
		id, _ := frame["message_id"].(string)
		if _, err := f.store.MarkPeerMessageRead(ctx, id); err != nil {
			t.Error(err)
		}
		return map[string]any{"status": "queued"}
	}
	res, err := f.delivery.Notify(ctx, NotifyParams{FromPeer: "prass", ToPeer: "alpha", Text: "ship it", Surface: "dashboard", BypassCircle: true})
	if err != nil || !res.Queued() {
		t.Fatalf("notify: %+v %v", res, err)
	}
	item, err := f.store.OutboundItemByTrace(ctx, res.DeliveryID)
	if err != nil || item == nil || item.ReadAt == "" {
		t.Fatalf("sent item %+v %v, want read", item, err)
	}
}

// A notify queued in a peer's own inbox (an ACP peer) has not been shown:
// its recall hits are not used up, so the next delivery may still carry
// them (#1433 review).
func TestAQueuedNotifyLeavesItsRecallUnshown(t *testing.T) {
	f := newInboxFixture(t, config.HumanConfig{})
	ctx := context.Background()
	f.beta.Role = proto.RoleOrchestrator
	f.delivery.recall = testRecall(t, 3600)
	var recalls []string
	status := "queued"
	f.transport.receipts[f.beta.PeerID] = func(frame map[string]any) map[string]any {
		r, _ := frame["recall"].(string)
		recalls = append(recalls, r)
		return map[string]any{"status": status}
	}
	send := func() {
		t.Helper()
		if _, err := f.delivery.Notify(ctx, NotifyParams{FromPeer: "alpha", ToPeer: "beta", Text: testflightReport, BypassCircle: true}); err != nil {
			t.Fatal(err)
		}
	}
	send()
	send()
	if len(recalls) != 2 || recalls[0] == "" || recalls[1] == "" {
		t.Fatalf("recalls %q, want both queued sends to carry the hit", recalls)
	}
	status = "accepted" // delivered: shown, so the next within the window has none
	send()
	send()
	if len(recalls) != 4 || recalls[2] == "" || recalls[3] != "" {
		t.Fatalf("recalls %q, want the delivered one to use the hit up", recalls)
	}
}
