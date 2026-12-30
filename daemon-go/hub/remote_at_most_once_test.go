package hub

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

// silentAgent connects as name and reads frames without acking them, as a
// hook whose ack was lost with its socket.
func (d *remoteDaemon) silentAgent(t *testing.T, name, circle string) (proto.PeerID, *websocket.Conn, chan map[string]any) {
	t.Helper()
	ctx := context.Background()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(d.srv.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	if err := wsjson.Write(ctx, conn, proto.ConnectFrame{Type: proto.FrameConnect, DisplayName: proto.DisplayName(name), Circle: circle, Backend: proto.AgentClaudeCode, Role: proto.RoleAgent, Path: strp("/work/" + name)}); err != nil {
		t.Fatal(err)
	}
	var connected proto.ConnectedFrame
	if err := wsjson.Read(ctx, conn, &connected); err != nil || connected.Type != proto.FrameConnected {
		t.Fatalf("connect %s: %v %+v", name, err, connected)
	}
	frames := make(chan map[string]any, 4)
	go func() {
		for {
			var frame map[string]any
			if wsjson.Read(ctx, conn, &frame) != nil {
				return
			}
			if frame["type"] != "ping" {
				frames <- frame
			}
		}
	}()
	eventually(t, func() bool { return d.h.transport.IsConnected(connected.SessionID) })
	return connected.SessionID, conn, frames
}

// A cross-machine notify the recipient read, whose socket a reconnect then
// replaced before any receipt, is not sent again on the new socket: it
// settles uncertain (#1369). Before, the transport's re-send (#472) handed
// the replacement a second copy, breaking the at-most-once promise.
func TestACrossMachineNotifyThatMayHaveLandedIsNotSentAgain(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	asker := alpha.agent(t, "asker", "proj", nil)
	bobID, _, frames := beta.silentAgent(t, "bob", "proj")
	ctx := context.Background()
	target, _ := beta.h.reg.GetPeer(bobID)
	record, _, err := beta.store.CreateInbound(ctx, state.RemoteInbound{ID: newRemoteID("notif"), Kind: "notify", FromMachine: "alpha", From: state.RemotePrincipal{PeerID: string(asker.id), DisplayName: asker.name, Circle: "proj"}, ToPeerID: string(bobID), Text: "once only", CreatedAt: time.Now().Unix()})
	if err != nil {
		t.Fatal(err)
	}
	type dispatched struct {
		got state.RemoteInbound
		err error
	}
	done := make(chan dispatched, 1)
	go func() {
		got, _, err := beta.h.dispatchRemote(ctx, record, target, "", "", nil)
		done <- dispatched{got, err}
	}()
	select {
	case f := <-frames:
		if text, _ := f["text"].(string); !strings.Contains(text, "once only") {
			t.Fatalf("first frame = %v", f)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("bob never got the notify")
	}
	back := beta.agent(t, "bob", "proj", &bobID) // the replacement socket; it would ack
	select {
	case d := <-done:
		if d.err != nil || d.got.CloseReason != "uncertain" {
			t.Fatalf("dispatch = %+v %v, want uncertain", d.got, d.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the dispatch never settled")
	}
	back.quiet(t, 300*time.Millisecond)
}

// The human's cross-machine ask, read by its recipient whose socket a
// reconnect then replaced before any receipt, is neither sent again nor
// queued for replay: it stays open, uncertain at the transport (#1369).
// DeferUnreachable must not take the lost receipt for an unreachable peer.
func TestAHumansCrossMachineAskThatMayHaveLandedIsNotQueued(t *testing.T) {
	_, _, beta := twoMachines(t)
	bobID, _, frames := beta.silentAgent(t, "bob", "proj")
	ctx := context.Background()
	target, _ := beta.h.reg.GetPeer(bobID)
	record, _, err := beta.store.CreateInbound(ctx, state.RemoteInbound{ID: newRemoteID("ask"), Kind: "ask", FromMachine: "alpha", From: state.RemotePrincipal{PeerID: "human@alpha", DisplayName: "prass", Circle: state.RemoteHumanCircle}, ToPeerID: string(bobID), Text: "ask once", CreatedAt: time.Now().Unix()})
	if err != nil {
		t.Fatal(err)
	}
	queuedBefore, _ := beta.store.ListDeliveries(ctx, string(bobID), 100, time.Time{})
	type dispatched struct {
		got state.RemoteInbound
		err error
	}
	done := make(chan dispatched, 1)
	go func() {
		got, _, err := beta.h.dispatchRemote(ctx, record, target, "", "", nil)
		done <- dispatched{got, err}
	}()
	select {
	case f := <-frames:
		if text, _ := f["text"].(string); !strings.Contains(text, "ask once") {
			t.Fatalf("first frame = %v", f)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("bob never got the ask")
	}
	back := beta.agent(t, "bob", "proj", &bobID)
	select {
	case d := <-done:
		if d.err != nil || d.got.State != state.RemoteOpen {
			t.Fatalf("dispatch = %+v %v, want the ask left open", d.got, d.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the dispatch never settled")
	}
	if queued, _ := beta.store.ListDeliveries(ctx, string(bobID), 100, time.Time{}); len(queued) != len(queuedBefore) {
		t.Fatalf("queued %d -> %d: a copy waits for replay", len(queuedBefore), len(queued))
	}
	back.quiet(t, 300*time.Millisecond)
}

// The sender of a cross-machine ask whose agent's connection was replaced
// before it confirmed is told the delivery is uncertain, not that it went
// through: the ask is open there, and is not sent again (#1369 review).
func TestASenderHearsACrossMachineAskWhoseReceiptWasLostIsUncertain(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	asker := alpha.agent(t, "asker", "proj", nil)
	bobID, _, frames := beta.silentAgent(t, "bob", "proj")
	bob, _ := beta.h.reg.GetPeer(bobID)
	type result struct {
		sent SendResult
		err  error
	}
	done := make(chan result, 1)
	go func() {
		sent, err := alpha.h.sendMail(context.Background(), alpha.h.ask.delivery, SendRequest{FromPeer: string(asker.id), To: string(bob.DisplayName) + "@beta", Message: "maybe once", ExpectReply: true})
		done <- result{sent, err}
	}()
	select {
	case <-frames:
	case <-time.After(3 * time.Second):
		t.Fatal("bob never got the ask")
	}
	back := beta.agent(t, "bob", "proj", &bobID)
	select {
	case r := <-done:
		if r.err != nil || len(r.sent.Recipients) != 1 {
			t.Fatalf("send = %+v %v", r.sent, r.err)
		}
		// "before it confirmed": the receipt's own word, which this source
		// asked for (reads_delivery_uncertain), not the 502 an older one hears.
		if got, text := r.sent.Recipients[0], sendToolResult(r.sent); got.State != "uncertain" || !strings.Contains(text, "do not resend") || !strings.Contains(text, "before it confirmed") {
			t.Fatalf("send result %+v\n%s", got, text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the send never returned")
	}
	back.quiet(t, 300*time.Millisecond)
}

// A forward to another machine whose agent's connection ended before it
// confirmed stays delegated, is not sent again, and tells the forwarder
// the delivery is uncertain: do not forward again (#1369 review).
func TestAForwardAcrossMachinesWhoseReceiptWasLostWarns(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	carol := alpha.agent(t, "carol", "team", nil)
	dave := alpha.agent(t, "dave", "team", nil)
	bobID, _, frames := beta.silentAgent(t, "bob", "team")
	bob, _ := beta.h.reg.GetPeer(bobID)
	_, asked := alpha.post(t, "/ask", map[string]any{"from_peer": string(carol.id), "to_peer": dave.name, "text": "which port?"})
	cid := asked["correlation_id"].(string)
	dave.next(t, "which port?")
	type result struct {
		code int
		out  map[string]any
	}
	done := make(chan result, 1)
	go func() {
		code, out := alpha.post(t, "/forward", map[string]any{"from_peer": string(dave.id), "message_id": cid, "to": string(bob.DisplayName) + "@beta"})
		done <- result{code, out}
	}()
	select {
	case <-frames:
	case <-time.After(3 * time.Second):
		t.Fatal("bob never got the forwarded ask")
	}
	back := beta.agent(t, "bob", "team", &bobID)
	select {
	case r := <-done:
		delegated, _ := r.out["delegated"].(map[string]any)
		warning, _ := delegated["warning"].(string)
		if r.code != 200 || r.out["outcome"] != "delegated" || !strings.Contains(warning, "uncertain") || !strings.Contains(warning, "do not delegate again") {
			t.Fatalf("forward = %d %+v", r.code, r.out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the forward never returned")
	}
	back.quiet(t, 300*time.Millisecond)
}

// The forward tool shows a delegation's warning.
func TestTheForwardToolShowsADelegationsWarning(t *testing.T) {
	r := ForwardResult{Outcome: "delegated", ThreadID: "ask-1", Delegated: &DelegateResponse{DelegatedTo: "bob@beta", Warning: "delivery to bob@beta is uncertain; do not delegate again"}}
	if got := forwardToolResult(r); !strings.Contains(got, "forwarded thread ask-1 to @bob@beta") || !strings.Contains(got, "; delivery to bob@beta is uncertain; do not delegate again") {
		t.Fatalf("forward tool text = %q", got)
	}
	// A quoted copy whose delivery is uncertain says not to forward again:
	// each forward of it is new mail (#1369 review).
	quoted := ForwardResult{Outcome: "sent", Sent: &MailDelivery{To: "bob@beta", DeliveryID: "d-1", State: "uncertain"}}
	if got := forwardToolResult(quoted); !strings.Contains(got, "(uncertain); do not forward it again") {
		t.Fatalf("quoted forward tool text = %q", got)
	}
}

// An ask its agent answered before its connection ended unconfirmed is
// answered, not uncertain: the receipt carries the reply alone (#1369 review).
func TestACrossMachineAskAnsweredBeforeItsReceiptWasLostIsNotUncertain(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	asker := alpha.agent(t, "asker", "proj", nil)
	bobID, _, frames := beta.silentAgent(t, "bob", "proj")
	ctx := context.Background()
	target, _ := beta.h.reg.GetPeer(bobID)
	record, _, err := beta.store.CreateInbound(ctx, state.RemoteInbound{ID: newRemoteID("ask"), Kind: "ask", FromMachine: "alpha", From: state.RemotePrincipal{PeerID: string(asker.id), DisplayName: asker.name, Circle: "proj"}, ToPeerID: string(bobID), Text: "quick one", CreatedAt: time.Now().Unix()})
	if err != nil {
		t.Fatal(err)
	}
	type dispatched struct {
		got state.RemoteInbound
		out dispatchOutcome
		err error
	}
	done := make(chan dispatched, 1)
	go func() {
		got, out, err := beta.h.dispatchRemote(ctx, record, target, "", "", nil)
		done <- dispatched{got, out, err}
	}()
	select {
	case <-frames:
	case <-time.After(3 * time.Second):
		t.Fatal("bob never got the ask")
	}
	if code, out := beta.post(t, "/ack", map[string]any{"correlation_id": record.ID, "from_peer": string(bobID), "message": "done"}); code != 200 {
		t.Fatalf("bob's answer = %d %+v", code, out)
	}
	beta.agent(t, "bob", "proj", &bobID)
	select {
	case d := <-done:
		if d.err != nil || d.got.State == state.RemoteOpen || d.out.uncertain {
			t.Fatalf("dispatch = %+v %+v %v, want answered and not uncertain", d.got, d.out, d.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the dispatch never settled")
	}
}

// A human's forward of a held ask to another machine whose agent's
// connection ended before it confirmed answers delegated, with the warning:
// do not forward again (#1369 review).
func TestAHumansForwardAcrossMachinesWhoseReceiptWasLostWarns(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	carol := alpha.agent(t, "carol", "proj", nil)
	bobID, _, frames := beta.silentAgent(t, "bob", "1")
	bob, _ := beta.h.reg.GetPeer(bobID)
	asked := decodeBody(t, postJSON(t, alpha.srv.URL+"/ask", map[string]any{"from_peer": string(carol.id), "to_peer": "prass", "text": "which port?"}))
	cid := asked["correlation_id"].(string)
	held := waitInbox(t, alpha, func(it state.InboxItem) bool { return it.CorrelationID == cid && it.Kind == "ask" })
	type result struct {
		code int
		out  map[string]any
	}
	done := make(chan result, 1)
	go func() {
		code, out := alpha.post(t, "/conversation", map[string]any{"forward": held.ID, "to": string(bob.DisplayName) + "@beta", "text": "you own ports", "idempotency_key": "f-uncertain", "surface": "dashboard"})
		done <- result{code, out}
	}()
	select {
	case <-frames:
	case <-time.After(3 * time.Second):
		t.Fatal("bob never got the forwarded ask")
	}
	beta.agent(t, "bob", "1", &bobID)
	select {
	case r := <-done:
		warning, _ := r.out["warning"].(string)
		if r.code != 200 || r.out["forwarded"] != "delegated" || !strings.Contains(warning, "uncertain") || !strings.Contains(warning, "do not delegate again") {
			t.Fatalf("forward = %d %+v", r.code, r.out)
		}
		// The caveat is on the record by the time the answer names it, so
		// a reload renders it from history (#1435).
		id, _ := r.out["id"].(string)
		resp, err := http.Get(alpha.srv.URL + "/inbox/" + id)
		if err != nil {
			t.Fatal(err)
		}
		item := decodeBody(t, resp)
		if item["delivery"] != "uncertain" || item["delivery_warning"] != warning {
			t.Fatalf("GET /inbox/%s = %+v, want delivery uncertain with the warning", id, item)
		}
		// Pulled back to an agent here, the doubted hop is settled: the
		// item stops warning, though it is still open (#1435 review).
		erin := alpha.agent(t, "erin", "proj", nil)
		if _, err := alpha.h.reassignAsk(context.Background(), cid, erin.name, "erin owns it"); err != nil {
			t.Fatalf("reassign: %v", err)
		}
		resp, err = http.Get(alpha.srv.URL + "/inbox/" + id)
		if err != nil {
			t.Fatal(err)
		}
		if item := decodeBody(t, resp); item["delivery"] != nil {
			t.Fatalf("after the pullback GET /inbox/%s = %+v, want no caveat", id, item)
		}
		// And announced: the item's latest conversation_item no longer
		// carries it, so an echo elsewhere drops its caveat line.
		eventually(t, func() bool {
			var last map[string]any
			for _, e := range alpha.h.reg.GetEvents() {
				if e["type"] == "conversation_item" && e["item_id"] == id {
					last = e
				}
			}
			return last != nil && last["delivery"] == nil
		})
	case <-time.After(5 * time.Second):
		t.Fatal("the forward never returned")
	}
}

// An older source does not read delivery_uncertain, so a receipt carrying it
// would read as a plain delivery there. Without the source's word it reads
// it, the receiver answers an uncertain ask 502 (the older source's unknown
// outcome: warn, never resend), and the ask stays open, sent once (#1369
// review).
func TestAnOlderSourceHearsAnUncertainAskAsAnUnknownOutcome(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	bobID, _, frames := beta.silentAgent(t, "bob", "proj")
	epoch, err := beta.store.StoreEpoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	id := newRemoteID("ask")
	type called struct {
		status int
		err    error
	}
	done := make(chan called, 1)
	go func() {
		var receipt remoteReceipt
		req := remoteCreateRequest{ID: id, From: state.RemotePrincipal{PeerID: "repow-1-old", DisplayName: "old", Circle: "proj"}, ToPeer: string(bobID), Text: "from an older daemon", ExpectedEpoch: epoch}
		status, err := alpha.h.remote.machineCall(context.Background(), "beta", "/remote/ask", req, &receipt)
		done <- called{status, err}
	}()
	select {
	case <-frames:
	case <-time.After(3 * time.Second):
		t.Fatal("bob never got the ask")
	}
	back := beta.agent(t, "bob", "proj", &bobID)
	select {
	case c := <-done:
		if c.status != http.StatusBadGateway || c.err == nil || !strings.Contains(c.err.Error(), "delivery uncertain") {
			t.Fatalf("an older source heard %d %v, want 502 delivery uncertain", c.status, c.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the create never returned")
	}
	record, err := beta.store.GetInbound(context.Background(), id)
	if err != nil || record.State != state.RemoteOpen {
		t.Fatalf("inbound %+v %v, want the ask open", record, err)
	}
	// A repeat of the same create returns the recorded outcome, never a
	// plain success, and dispatches nothing (#1435).
	repeat := remoteCreateRequest{ID: id, From: state.RemotePrincipal{PeerID: "repow-1-old", DisplayName: "old", Circle: "proj"}, ToPeer: string(bobID), Text: "from an older daemon", ExpectedEpoch: epoch}
	var receipt remoteReceipt
	if status, err := alpha.h.remote.machineCall(context.Background(), "beta", "/remote/ask", repeat, &receipt); status != http.StatusBadGateway || err == nil {
		t.Fatalf("an older source's repeat heard %d %v, want 502", status, err)
	}
	repeat.ReadsUncertain = true
	if status, err := alpha.h.remote.machineCall(context.Background(), "beta", "/remote/ask", repeat, &receipt); err != nil || status != http.StatusOK || !receipt.DeliveryUncertain || receipt.State != state.RemoteOpen {
		t.Fatalf("a current source's repeat heard %d %+v %v, want delivery_uncertain", status, receipt, err)
	}
	back.quiet(t, 300*time.Millisecond)
}

// A reply through /inbox/{id}/reply to an agent on another machine whose
// connection ended before it confirmed answers with the warning, and its
// item carries it, as a send through /conversation does (#1435 review).
func TestAnInboxReplyAcrossMachinesWhoseReceiptWasLostKeepsItsCaveat(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	bobID, _, frames := beta.silentAgent(t, "bob", "1")
	if code, out := beta.post(t, "/notify", map[string]any{"from_peer": string(bobID), "to_peer": "human", "text": "fyi: merged"}); code != 200 {
		t.Fatalf("note = %d %+v", code, out)
	}
	merged := waitInbox(t, alpha, func(it state.InboxItem) bool { return it.Text == "fyi: merged" })
	type result struct {
		code int
		out  map[string]any
	}
	done := make(chan result, 1)
	go func() {
		code, out := alpha.post(t, "/inbox/"+merged.ID+"/reply", map[string]any{"surface": "dashboard", "text": "thanks, ship it"})
		done <- result{code, out}
	}()
	select {
	case <-frames:
	case <-time.After(3 * time.Second):
		t.Fatal("bob never got the reply")
	}
	beta.agent(t, "bob", "1", &bobID)
	select {
	case r := <-done:
		warning, _ := r.out["warning"].(string)
		if r.code != 200 || !strings.Contains(warning, "uncertain") {
			t.Fatalf("reply = %d %+v", r.code, r.out)
		}
		id, _ := r.out["sent_item"].(string)
		resp, err := http.Get(alpha.srv.URL + "/inbox/" + id)
		if err != nil {
			t.Fatal(err)
		}
		if item := decodeBody(t, resp); item["delivery"] != "uncertain" || item["delivery_warning"] != warning {
			t.Fatalf("GET /inbox/%s = %+v, want delivery uncertain with the warning", id, item)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the reply never returned")
	}
}

// A delegation to another machine whose outcome is uncertain records the
// caveat under the ask's claim, so a pullback, which takes the claim, always
// finds it to settle (#1435 review).
func TestAnUncertainDelegationRecordsItsCaveatUnderTheClaim(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	carol := alpha.agent(t, "carol", "proj", nil)
	bobID, _, frames := beta.silentAgent(t, "bob", "1")
	bob, _ := beta.h.reg.GetPeer(bobID)
	asked := decodeBody(t, postJSON(t, alpha.srv.URL+"/ask", map[string]any{"from_peer": string(carol.id), "to_peer": "prass", "text": "which port?"}))
	cid := asked["correlation_id"].(string)
	human, _ := alpha.h.ask.reg.GetPeerByName("prass", nil)
	if human == nil {
		t.Fatal("no human peer")
	}
	from := string(human.PeerID)
	var called, underClaim atomic.Bool
	done := make(chan error, 1)
	go func() {
		_, err := alpha.h.delegateAsk(context.Background(), cid, DelegateRequest{ToPeer: string(bob.DisplayName) + "@beta", FromPeer: &from, asHuman: true,
			uncertain: func(context.Context, string) {
				called.Store(true)
				if _, err := alpha.h.ask.asks.Claim(cid); err != nil {
					underClaim.Store(true)
				} else {
					alpha.h.ask.asks.Release(cid)
				}
			}})
		done <- err
	}()
	select {
	case <-frames:
	case <-time.After(3 * time.Second):
		t.Fatal("bob never got the delegated ask")
	}
	beta.agent(t, "bob", "1", &bobID)
	select {
	case err := <-done:
		if err != nil || !called.Load() || !underClaim.Load() {
			t.Fatalf("delegate: %v; uncertain called %v, under the claim %v", err, called.Load(), underClaim.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the delegation never returned")
	}
}

// A repeat create asks about its own dispatch: an inbox item's caveat on the
// same trace (the human forwarding the ask on) is not that (#1435 review).
func TestARepeatCreateReadsOnlyItsOwnDispatchDoubt(t *testing.T) {
	_, alpha, _ := humanMesh(t)
	ctx := context.Background()
	if err := alpha.h.store.RecordTrace(ctx, "ask-x1", "ask", state.StageDeliveryUncertain, "uncertain", "ask-x1", "", "", map[string]any{"item_id": "inb-1", "warning": "w"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := alpha.h.deliveryWasUncertain(ctx, "ask-x1"); got {
		t.Fatal("an item's caveat read as the dispatch's")
	}
	if err := alpha.h.store.RecordTrace(ctx, "ask-x1", "ask", state.StageDeliveryUncertain, "uncertain", "ask-x1", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := alpha.h.deliveryWasUncertain(ctx, "ask-x1"); !got {
		t.Fatal("the dispatch's own doubt went unread")
	}
}
