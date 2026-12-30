package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// humanMesh is two machines with an owner's human each; alpha is home.
func humanMesh(t *testing.T) (*meshLink, *remoteDaemon, *remoteDaemon) {
	t.Helper()
	mesh, alpha, beta, _ := humanMeshLosing(t)
	return mesh, alpha, beta
}

// humanMeshLosing is humanMesh whose link drops requests to the path set
// in the returned switch (each daemon copies the link at start, so the
// switch is read per request).
func humanMeshLosing(t *testing.T) (*meshLink, *remoteDaemon, *remoteDaemon, *atomic.Value) {
	t.Helper()
	losing := &atomic.Value{}
	losing.Store("")
	mesh := newMesh()
	mesh.lose = func(path string) bool { return path == losing.Load().(string) }
	*mesh.home = "alpha"
	dir := t.TempDir()
	alpha := startDaemon(t, mesh, "alpha", filepath.Join(dir, "alpha.db"), daemonStart{relay: true, inbox: true})
	beta := startDaemon(t, mesh, "beta", filepath.Join(dir, "beta.db"), daemonStart{relay: true, inbox: true})
	return mesh, alpha, beta, losing
}

func waitInbox(t *testing.T, d *remoteDaemon, match func(state.InboxItem) bool) state.InboxItem {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		items, _ := d.store.ListInbox(context.Background(), state.InboxFilter{})
		for _, it := range items {
			if match(it) {
				return it
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: no matching inbox item in %+v", d.id, items)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The human sends to an agent on another machine (name@machine), in any
// circle: it is mail, as Send is here (#798), so the agent hears @human and
// holds no ask. Its reply comes back to the human's conversation at home,
// under the human's send.
func TestHumanSendsToAnAgentOnAnotherMachine(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	bob := beta.agent(t, "bob", "1", nil) // a reserved, local-only circle
	status, sent := alpha.post(t, "/conversation", map[string]any{"to": bob.name + "@beta", "text": "ship it?", "idempotency_key": "k1", "surface": "dashboard"})
	sentID, _ := sent["id"].(string)
	if status != 200 || sentID == "" || sent["correlation_id"] != nil || sent["warning"] != nil {
		t.Fatalf("send = %d %+v, want mail with its item and no ask", status, sent)
	}
	frame := bob.next(t, "ship it?")
	if frame["from_role"] != "human" || frame["correlation_id"] != nil || frame["type"] != string(proto.FrameNotify) {
		t.Fatalf("bob heard %+v, want mail from the human", frame)
	}
	if open, _ := beta.asks.PendingForPeer(context.Background(), bob.id, -1, "inbound"); len(open) != 0 {
		t.Fatalf("bob holds an ask: %+v", open)
	}
	mid, _ := frame["message_id"].(string)
	if code, out := beta.post(t, "/reply", map[string]any{"from_peer": string(bob.id), "message_id": mid, "message": "yes, shipped"}); code != 200 {
		t.Fatalf("bob's reply = %d %+v", code, out)
	}
	reply := waitInbox(t, alpha, func(it state.InboxItem) bool { return it.Direction == state.InboxIn && it.Text == "yes, shipped" })
	if reply.InReplyTo != sentID {
		t.Fatalf("the reply at home replies to %q, want the human's send %s", reply.InReplyTo, sentID)
	}
	sentItem, _ := alpha.store.InboxItem(context.Background(), sentID)
	if sentItem == nil || sentItem.Direction != state.InboxOut || sentItem.Kind != "notify" || sentItem.ToPeerID != string(proto.RemotePeerID("beta", string(bob.id))) {
		t.Fatalf("the human's send = %+v, want an outbound note to bob@beta", sentItem)
	}
	// Nothing of it landed in beta's own inbox.
	if items, _ := beta.store.ListInbox(context.Background(), state.InboxFilter{}); len(items) != 0 {
		t.Fatalf("beta's inbox holds %+v", items)
	}
}

// An agent on a machine that is not home asks plain human, from a reserved
// circle: the ask lands in Needs you at home, and the human's reply there
// reaches the agent.
func TestAgentAsksTheHumanAtHome(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	bob := beta.agent(t, "bob", "1", nil)
	status, asked := beta.post(t, "/ask", map[string]any{"from_peer": string(bob.id), "to_peer": "human", "text": "which branch?"})
	if status != 200 {
		t.Fatalf("ask = %d %+v", status, asked)
	}
	item := waitInbox(t, alpha, func(it state.InboxItem) bool { return it.Direction == state.InboxIn && it.Text == "which branch?" })
	if items, _ := beta.store.ListInbox(context.Background(), state.InboxFilter{}); len(items) != 0 {
		t.Fatalf("the ask also landed at beta: %+v", items)
	}
	if code, out := alpha.post(t, "/inbox/"+item.ID+"/reply", map[string]any{"surface": "dashboard", "text": "main"}); code != 200 {
		t.Fatalf("reply = %d %+v", code, out)
	}
	bob.next(t, "main")
}

// Home offline: the ask fails loud, never into the wrong inbox. Home not
// known yet (relay off or not answered): the local inbox, as today.
func TestHumanAtHomeOfflineOrUnknown(t *testing.T) {
	mesh, _, beta := humanMesh(t)
	bob := beta.agent(t, "bob", "1", nil)
	*mesh.home = "gamma" // pinned, not connected
	if status, out := beta.post(t, "/ask", map[string]any{"from_peer": string(bob.id), "to_peer": "human", "text": "anyone?"}); status != 503 || fmt.Sprint(out["detail"]) == "" || !strings.Contains(fmt.Sprint(out), "home_offline") || !strings.Contains(fmt.Sprint(out), "Home machine gamma is offline") {
		t.Fatalf("an ask to an offline home = %d %+v, want 503 home_offline", status, out)
	}
	if items, _ := beta.store.ListInbox(context.Background(), state.InboxFilter{}); len(items) != 0 {
		t.Fatalf("it landed in beta's inbox: %+v", items)
	}
	*mesh.home = ""
	if status, out := beta.post(t, "/ask", map[string]any{"from_peer": string(bob.id), "to_peer": "human", "text": "local?"}); status != 200 {
		t.Fatalf("home unknown = %d %+v", status, out)
	}
	waitInbox(t, beta, func(it state.InboxItem) bool { return it.Text == "local?" })
}

// An agent never passes for the human on another machine: the daemon
// refuses a circle named like the human principal's marker at connect, and
// the target accepts the human role only as its own human sends it.
func TestOnlyTheHumanIsTheHumanPrincipal(t *testing.T) {
	_, alpha, _ := humanMesh(t)
	asker := alpha.agent(t, "asker", "team", nil)
	if _, from, err := alpha.h.remoteCaller(string(asker.id), false, true); err != nil || from.IsHuman() {
		t.Fatalf("an agent's principal = %+v %v (asHuman never makes an agent the human)", from, err)
	}
	human, _ := alpha.h.humanPeer()
	if _, from, err := alpha.h.remoteCaller(string(human), false, true); err != nil || !from.IsHuman() {
		t.Fatalf("the human's principal on its front door = %+v %v", from, err)
	}
	// A from_peer naming the human in a request body is not the front door
	// (review of #804): POST /ask as the human to another machine is refused.
	if _, _, err := alpha.h.remoteCaller(string(human), false, false); err == nil {
		t.Fatal("the human principal was issued without the front door")
	}

}

// Review of #804 (1): a broadcast never reaches the human on another
// machine, as a local one never reaches the human.
func TestBroadcastNeverReachesTheHumanElsewhere(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	x := alpha.agent(t, "x", "proj", nil)
	y := beta.agent(t, "y", "proj", nil)
	if code, out := alpha.post(t, "/broadcast", map[string]any{"from_peer": string(x.id), "text": "rebasing"}); code != 200 {
		t.Fatalf("broadcast = %d %+v", code, out)
	}
	y.next(t, "rebasing")
	time.Sleep(200 * time.Millisecond)
	if items, _ := beta.store.ListInbox(context.Background(), state.InboxFilter{}); len(items) != 0 {
		t.Fatalf("the broadcast reached beta's human: %+v", items)
	}
}

// A send whose outcome is unknown is accepted with a warning, once: a retry
// under the same key gets the first result, never a second send.
func TestUncertainHumanSendIsAcceptedOnce(t *testing.T) {
	_, alpha, beta, losing := humanMeshLosing(t)
	bob := beta.agent(t, "bob", "1", nil)
	losing.Store("/remote/notify")
	body := map[string]any{"to": bob.name + "@beta", "text": "ship it?", "idempotency_key": "same", "surface": "dashboard"}
	code, first := alpha.post(t, "/conversation", body)
	if code != 200 || first["warning"] == nil || first["id"] == nil {
		t.Fatalf("uncertain send = %d %+v, want accepted with a warning", code, first)
	}
	code, again := alpha.post(t, "/conversation", body)
	if code != 200 || again["id"] != first["id"] || again["duplicate"] != true {
		t.Fatalf("retry = %d %+v, want the first send back", code, again)
	}
	// The Wire reads it as closed and uncertain, sent to bob on beta: never
	// an open thread the human holds (#1442).
	item, err := alpha.store.InboxItem(context.Background(), first["id"].(string))
	if err != nil || item == nil {
		t.Fatalf("sent item: %v", err)
	}
	wire := service.NewWire(alpha.asks, alpha.store, alpha.h.reg, alpha.store, config.Defaults().Wire.Stuck)
	thread, ok, err := wire.Thread(context.Background(), item.TraceID)
	if err != nil || !ok {
		t.Fatalf("thread %s: %v %v", item.TraceID, ok, err)
	}
	if thread.Open || thread.State != "remote_uncertain" || thread.Holder.PeerID != proto.RemotePeerID("beta", string(bob.id)) {
		t.Fatalf("thread = open %v, state %q, holder %q", thread.Open, thread.State, thread.Holder.PeerID)
	}
}

// Review of #804 (4, 5, 6): an orchestrator on a machine that is not home
// reaches the human there; a progress note threads under the human's ask;
// the human can reply to a cross-machine agent's note, and the reply
// reaches it from @human.
func TestHumanAtHomeFromAnyPeerWithThreadsAndReplies(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	orch := beta.agentAs(t, "orch", "1", proto.RoleOrchestrator, nil)
	if code, out := beta.post(t, "/notify", map[string]any{"from_peer": string(orch.id), "to_peer": "human", "text": "job failed"}); code != 200 {
		t.Fatalf("orchestrator to human = %d %+v", code, out)
	}
	waitInbox(t, alpha, func(it state.InboxItem) bool { return it.Text == "job failed" })

	bob := beta.agent(t, "bob", "1", nil)
	_, sent := alpha.post(t, "/conversation", map[string]any{"to": bob.name + "@beta", "text": "port the tests?", "idempotency_key": "k", "surface": "dashboard"})
	frame := bob.next(t, "port the tests?")
	// A note in reply to the human's mail names it; a reference that means
	// nothing at home is not carried.
	if code, out := beta.post(t, "/notify", map[string]any{"from_peer": string(bob.id), "to_peer": "human", "text": "CI running", "in_reply_to": frame["message_id"]}); code != 200 {
		t.Fatalf("threaded note = %d %+v", code, out)
	}
	note := waitInbox(t, alpha, func(it state.InboxItem) bool { return it.Text == "CI running" })
	if note.InReplyTo != sent["id"] {
		t.Fatalf("note replies to %q, want the human's send %v", note.InReplyTo, sent["id"])
	}
	if code, out := beta.post(t, "/notify", map[string]any{"from_peer": string(bob.id), "to_peer": "human", "text": "local ref", "in_reply_to": "msg-not-from-home"}); code != 200 {
		t.Fatalf("note with a local ref = %d %+v", code, out)
	}
	if local := waitInbox(t, alpha, func(it state.InboxItem) bool { return it.Text == "local ref" }); local.InReplyTo != "" {
		t.Fatalf("a reference home cannot read crossed: %q", local.InReplyTo)
	}
	if note.FromPeerID != string(proto.RemotePeerID("beta", string(bob.id))) {
		t.Fatalf("note sender = %q", note.FromPeerID)
	}
	plain := map[string]any{"from_peer": string(bob.id), "to_peer": "human", "text": "fyi: merged"}
	beta.post(t, "/notify", plain)
	merged := waitInbox(t, alpha, func(it state.InboxItem) bool { return it.Text == "fyi: merged" })
	if code, out := alpha.post(t, "/inbox/"+merged.ID+"/reply", map[string]any{"surface": "dashboard", "text": "thanks, ship it"}); code != 200 {
		t.Fatalf("reply to a cross-machine note = %d %+v", code, out)
	}
	if reply := bob.next(t, "thanks, ship it"); reply["from_role"] != "human" {
		t.Fatalf("bob heard %+v", reply)
	}
}

// Review of #804 (7): a from_peer of the human in a request body is not
// the human's front door, so it never carries the human principal.
func TestAskAsTheHumanByBodyIsRefusedAcrossMachines(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	bob := beta.agent(t, "bob", "1", nil)
	human, _ := alpha.h.humanPeer()
	if code, out := alpha.post(t, "/ask", map[string]any{"from_peer": string(human), "to_peer": bob.name + "@beta", "text": "I am the human"}); code != 403 {
		t.Fatalf("POST /ask as the human = %d %+v, want 403", code, out)
	}
	bob.quiet(t, 200*time.Millisecond)
}

// Display names collide, so surfaces address an agent on another machine
// as peer_id@machine: the target resolves it by peer_id.
func TestHumanSendsToAPeerIDOnAnotherMachine(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	bob := beta.agent(t, "bob", "1", nil)
	code, sent := alpha.post(t, "/conversation", map[string]any{"to": string(bob.id) + "@beta", "text": "by id?", "idempotency_key": "k", "surface": "dashboard"})
	if code != 200 || sent["id"] == nil {
		t.Fatalf("send by peer_id@machine = %d %+v", code, sent)
	}
	if frame := bob.next(t, "by id?"); frame["from_role"] != "human" {
		t.Fatalf("bob heard %+v", frame)
	}
	// An attachment that is not an upload in this machine's store is
	// refused, not sent without it (#1134).
	if code, out := alpha.post(t, "/conversation", map[string]any{"to": string(bob.id) + "@beta", "text": "see photo", "attachments": []map[string]any{{"name": "a.png"}}, "idempotency_key": "k2", "surface": "dashboard"}); code != 422 || !strings.Contains(fmt.Sprint(out), "attachment a.png is not in this machine's attachment store") {
		t.Fatalf("a send with attachments elsewhere = %d %+v, want 422", code, out)
	}
	bob.quiet(t, 200*time.Millisecond)
}

// Forward works to an agent on another machine (#812): a message is sent on
// quoted, and an open text ask the human holds is delegated there. Its
// answer comes back to its asker here; while it is held there, nothing here
// can close it, and the refusal says why.
func TestForwardToAnAgentOnAnotherMachine(t *testing.T) {
	mesh, alpha, beta := humanMesh(t)
	carol := alpha.agent(t, "carol", "proj", nil)
	bob := beta.agent(t, "bob", "1", nil)
	note := decodeBody(t, postJSON(t, alpha.srv.URL+"/notify", map[string]any{"from_peer": string(carol.id), "to_peer": "prass", "text": "the build is red on main"}))
	code, fwd := alpha.post(t, "/conversation", map[string]any{"forward": note["inbox_item_id"], "to": bob.name + "@beta", "text": "can you look?", "idempotency_key": "f1", "surface": "dashboard"})
	if code != 200 || fwd["forwarded"] != "sent" || fwd["kept_ask"] != nil {
		t.Fatalf("forward of a note = %d %+v", code, fwd)
	}
	if frame := bob.next(t, "the build is red on main"); frame["from_role"] != "human" {
		t.Fatalf("bob heard %+v", frame)
	}
	asked := decodeBody(t, postJSON(t, alpha.srv.URL+"/ask", map[string]any{"from_peer": string(carol.id), "to_peer": "prass", "text": "which port?"}))
	cid := asked["correlation_id"].(string)
	var held state.InboxItem
	held = waitInbox(t, alpha, func(it state.InboxItem) bool { return it.CorrelationID == cid && it.Kind == "ask" })
	code, fwd = alpha.post(t, "/conversation", map[string]any{"forward": held.ID, "to": bob.name + "@beta", "text": "you own ports", "idempotency_key": "f2", "surface": "dashboard"})
	if code != 200 || fwd["forwarded"] != "delegated" || fwd["correlation_id"] != cid || fwd["kept_ask"] != nil {
		t.Fatalf("forward of an open ask = %d %+v, want delegated", code, fwd)
	}
	frame := bob.next(t, "which port?")
	if !strings.Contains(fmt.Sprint(frame["text"]), "you own ports") || frame["correlation_id"] == nil || frame["correlation_id"] == cid {
		t.Fatalf("bob got %+v, want the ask delegated under its own cross-machine id", frame)
	}
	ask, ok := alpha.asks.Get(cid)
	if !ok || ask.Closed || ask.ToPeerID != proto.RemotePeerID("beta", string(bob.id)) {
		t.Fatalf("the ask after the forward = %+v, want held by bob@beta", ask)
	}
	// Held on a machine too old to let it go: the asker cannot withdraw it
	// from here, and is told why (#1145).
	mesh.mu.Lock()
	mesh.old["beta"] = true
	mesh.mu.Unlock()
	code, out := alpha.post(t, "/ack", map[string]any{"correlation_id": cid, "from_peer": string(carol.id), "message": "never mind"})
	if code != 409 || out["error"] != "held_elsewhere" || !strings.Contains(fmt.Sprint(out["detail"]), "held on machine beta") || !strings.Contains(fmt.Sprint(out["detail"]), "cannot withdraw it") {
		t.Fatalf("withdraw while held there = %d %+v", code, out)
	}
	if code, out := beta.post(t, "/ack", map[string]any{"correlation_id": frame["correlation_id"], "from_peer": string(bob.id), "message": "8377"}); code != 200 {
		t.Fatalf("bob's ack = %d %+v", code, out)
	}
	answer := carol.next(t, "8377")
	if !strings.Contains(fmt.Sprint(answer["text"]), "#"+cid+" from @"+bob.name+"@beta via @prass") {
		t.Fatalf("carol got %+v, want the answer on her ask", answer)
	}
	eventually(t, func() bool { a, ok := alpha.asks.Get(cid); return ok && a.Closed && a.CloseReason == "ack_with_msg" })
	// A question carries more than text: it goes as a quoted copy, and stays.
	qa := decodeBody(t, postJSON(t, alpha.srv.URL+"/ask", map[string]any{"from_peer": string(carol.id), "to_peer": "prass", "text": "ship?", "question": map[string]any{"kind": "choice", "options": []map[string]any{{"id": "y", "label": "yes"}, {"id": "n", "label": "no"}}}}))
	qcid, _ := qa["correlation_id"].(string)
	qitem := waitInbox(t, alpha, func(it state.InboxItem) bool { return it.CorrelationID == qcid && qcid != "" })
	code, fwd = alpha.post(t, "/conversation", map[string]any{"forward": qitem.ID, "to": bob.name + "@beta", "idempotency_key": "f3", "surface": "dashboard"})
	if code != 200 || fwd["forwarded"] != "sent" || fwd["kept_ask"] != qcid {
		t.Fatalf("forward of a question = %d %+v, want a copy with kept_ask", code, fwd)
	}
	bob.next(t, "ship?")
}

// Home names an agent on another machine by its remote: id, and every item,
// row, open ask, party and event that does also carries remote (or
// from_remote / to_remote): the id in its parts, so clients never parse it.
func TestRemoteAgentsAreNamedInParts(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	bob := beta.agent(t, "bob", "1", nil)
	if status, out := beta.post(t, "/ask", map[string]any{"from_peer": string(bob.id), "to_peer": "human", "text": "which branch?"}); status != 200 {
		t.Fatalf("ask = %d %+v", status, out)
	}
	item := waitInbox(t, alpha, func(it state.InboxItem) bool { return it.Direction == state.InboxIn && it.Text == "which branch?" })
	remoteID := string(proto.RemotePeerID("beta", string(bob.id)))
	want := fmt.Sprint(map[string]any{"machine": "beta", "peer_id": string(bob.id), "address": string(bob.id) + "@beta"})
	same := func(where string, got any) {
		t.Helper()
		if fmt.Sprint(got) != want {
			t.Fatalf("%s = %v, want %s", where, got, want)
		}
	}
	if item.FromPeerID != remoteID {
		t.Fatalf("home records the agent as %q, want %q", item.FromPeerID, remoteID)
	}
	for _, raw := range anyList(decodeBody(t, httpGet(t, alpha.srv.URL+"/inbox"))["items"]) {
		if row, _ := raw.(map[string]any); row["id"] == item.ID {
			same("inbox from_remote", row["from_remote"])
			if row["to_remote"] != nil {
				t.Fatalf("the human's side has to_remote: %+v", row)
			}
		}
	}
	found := false
	for _, raw := range anyList(decodeBody(t, httpGet(t, alpha.srv.URL+"/conversations"))["conversations"]) {
		if row, _ := raw.(map[string]any); row["peer"] == remoteID {
			same("conversations row remote", row["remote"])
			found = true
		} else if row["remote"] != nil {
			t.Fatalf("a local row has remote: %+v", row)
		}
	}
	if !found {
		t.Fatal("no conversations row for the remote agent")
	}
	conv := decodeBody(t, httpGet(t, alpha.srv.URL+"/conversation?peer="+remoteID))
	same("conversation remote", conv["remote"])
	items := anyList(conv["items"])
	if len(items) == 0 {
		t.Fatalf("conversation = %+v", conv)
	}
	first, _ := items[0].(map[string]any)
	from, _ := first["from"].(map[string]any)
	to, _ := first["to"].(map[string]any)
	same("item remote", first["remote"])
	same("item from.remote", from["remote"])
	if to["remote"] != nil {
		t.Fatalf("the human's party has remote: %+v", to)
	}
	asks := anyList(conv["open_asks"])
	if len(asks) != 1 {
		t.Fatalf("open_asks = %+v", conv["open_asks"])
	}
	ask, _ := asks[0].(map[string]any)
	same("open ask remote", ask["remote"])
	seen := false
	for _, ev := range getEventsT(t, alpha.srv.URL+"/events") {
		if ev["peer_id"] == remoteID || ev["peer"] == remoteID {
			same("event "+fmt.Sprint(ev["type"])+" remote", ev["remote"])
			seen = true
		}
	}
	if !seen {
		t.Fatal("no event names the remote agent")
	}
}

// offline closes a test agent's socket and waits until its daemon marks it
// offline.
func offline(t *testing.T, d *remoteDaemon, a *testAgent) {
	t.Helper()
	_ = a.conn.CloseNow()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if p, ok := d.h.reg.GetPeer(a.id); ok && p.Status == proto.StatusOffline {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s never went offline", a.name)
}

// A send to an offline agent on another (online) machine does what a send
// to an offline agent here does: the human's waits for it, an agent's notify
// is queued for its return, and an agent's ask fails in the same words.
func TestSendToAnOfflineAgentOnAnotherMachine(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	carol := alpha.agent(t, "carol", "team", nil)
	dave := alpha.agent(t, "dave", "team", nil)
	bob := beta.agent(t, "bob", "team", nil)
	offline(t, alpha, dave)
	offline(t, beta, bob)

	code, sent := alpha.post(t, "/conversation", map[string]any{"to": bob.name + "@beta", "text": "when you're back: rebase", "idempotency_key": "off1", "surface": "dashboard"})
	if code != 200 || sent["id"] == nil {
		t.Fatalf("the human's send to an offline agent elsewhere = %d %+v, want it held", code, sent)
	}

	code, local := alpha.post(t, "/ask", map[string]any{"from_peer": string(carol.id), "to_peer": dave.name, "text": "ping"})
	localDetail := fmt.Sprint(local["detail"])
	code2, far := alpha.post(t, "/ask", map[string]any{"from_peer": string(carol.id), "to_peer": bob.name + "@beta", "text": "ping"})
	farDetail := fmt.Sprint(far["detail"])
	if code != 503 || code != code2 || localDetail != "Peer "+dave.name+" has no live connection." || farDetail != "Peer "+bob.name+"@beta has no live connection." {
		t.Fatalf("an agent's ask to an offline agent: here %d %q, elsewhere %d %q", code, localDetail, code2, farDetail)
	}

	code, note := alpha.post(t, "/notify", map[string]any{"from_peer": string(carol.id), "to_peer": bob.name + "@beta", "text": "fyi: main is green"})
	if code != 200 || note["delivery_state"] != "queued" {
		t.Fatalf("an agent's notify to an offline agent elsewhere = %d %+v, want queued", code, note)
	}

	remoteID := string(proto.RemotePeerID("beta", string(bob.id)))
	for _, raw := range anyList(decodeBody(t, httpGet(t, alpha.srv.URL+"/conversations"))["conversations"]) {
		if row, _ := raw.(map[string]any); row["peer"] == remoteID && row["display_name"] != bob.name+"@beta" {
			t.Fatalf("the held send's row display_name = %v", row["display_name"])
		}
	}
	if code, out := alpha.post(t, "/conversation", map[string]any{"to": "nobody@beta", "text": "hi", "idempotency_key": "off2", "surface": "dashboard"}); code != 404 || out["detail"] != "Unknown peer: nobody on beta" {
		t.Fatalf("the human's send to no such agent = %d %+v", code, out)
	}
	back := beta.agent(t, "bob", "team", &bob.id)
	back.next(t, "when you're back: rebase")
	back.next(t, "fyi: main is green")
}

// Forwarding an ask the human holds from an agent on another machine to an
// agent here delegates it, as a local ask is: the agent here answers, and
// the answer settles back to the asker on its machine (#812 S3).
func TestForwardARemoteAgentsAskToAnAgentHere(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	carol := alpha.agent(t, "carol", "proj", nil)
	bob := beta.agent(t, "bob", "1", nil)
	status, asked := beta.post(t, "/ask", map[string]any{"from_peer": string(bob.id), "to_peer": "human", "text": "deploy now?"})
	if status != 200 {
		t.Fatalf("ask = %d %+v", status, asked)
	}
	held := waitInbox(t, alpha, func(it state.InboxItem) bool { return it.Direction == state.InboxIn && it.Text == "deploy now?" })
	code, fwd := alpha.post(t, "/conversation", map[string]any{"forward": held.ID, "to": carol.name, "text": "you know the deploy", "idempotency_key": "fh", "surface": "dashboard"})
	if code != 200 || fwd["forwarded"] != "delegated" || fwd["correlation_id"] != held.CorrelationID || fwd["kept_ask"] != nil {
		t.Fatalf("forward of a remote agent's ask here = %d %+v, want delegated", code, fwd)
	}
	frame := carol.next(t, "deploy now?")
	if frame["correlation_id"] != held.CorrelationID {
		t.Fatalf("carol got %+v, not the ask", frame)
	}
	if ask, ok := alpha.asks.Get(held.CorrelationID); !ok || ask.Closed || ask.ToPeerID != carol.id {
		t.Fatalf("the ask after the forward = %+v, want held by carol", ask)
	}
	if code, out := alpha.post(t, "/ack", map[string]any{"correlation_id": held.CorrelationID, "from_peer": string(carol.id), "message": "yes, deploy"}); code != 200 {
		t.Fatalf("carol's ack = %d %+v", code, out)
	}
	// The answer settles back to bob's machine, and bob gets it.
	eventually(t, func() bool {
		ask, ok := beta.asks.Get(asked["correlation_id"].(string))
		return ok && ask.Closed && ask.ReplyText != nil && *ask.ReplyText == "yes, deploy"
	})
	if ask, ok := alpha.asks.Get(held.CorrelationID); !ok || !ask.Closed {
		t.Fatalf("the ask at home is still open: %+v", ask)
	}
	bob.next(t, "yes, deploy")
}

// A remote agent's conversation row is shown as name@machine, never by its
// remote: id, whichever item is newest.
func TestRemoteConversationRowsShowNameAtMachine(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	bob := beta.agent(t, "bob", "1", nil)
	if status, out := beta.post(t, "/ask", map[string]any{"from_peer": string(bob.id), "to_peer": "human", "text": "which branch?"}); status != 200 {
		t.Fatalf("ask = %d %+v", status, out)
	}
	item := waitInbox(t, alpha, func(it state.InboxItem) bool { return it.Direction == state.InboxIn && it.Text == "which branch?" })
	remoteID := string(proto.RemotePeerID("beta", string(bob.id)))
	check := func(when string) {
		t.Helper()
		for _, raw := range anyList(decodeBody(t, httpGet(t, alpha.srv.URL+"/conversations"))["conversations"]) {
			if row, _ := raw.(map[string]any); row["peer"] == remoteID {
				if row["display_name"] != bob.name+"@beta" {
					t.Fatalf("%s: row display_name = %v, want %s@beta", when, row["display_name"], bob.name)
				}
				return
			}
		}
		t.Fatalf("%s: no row for %s", when, remoteID)
	}
	check("after its ask")
	if code, out := alpha.post(t, "/inbox/"+item.ID+"/reply", map[string]any{"surface": "dashboard", "text": "main"}); code != 200 {
		t.Fatalf("reply = %d %+v", code, out)
	}
	bob.next(t, "main")
	check("after the human's reply")
	if code, out := alpha.post(t, "/conversation", map[string]any{"to": bob.name + "@beta", "text": "and tag it", "idempotency_key": "r2", "surface": "dashboard"}); code != 200 {
		t.Fatalf("send = %d %+v", code, out)
	}
	check("after the human's send")
	if status, out := beta.post(t, "/notify", map[string]any{"from_peer": string(bob.id), "to_peer": "human", "text": "tagged v1"}); status != 200 {
		t.Fatalf("notify = %d %+v", status, out)
	}
	waitInbox(t, alpha, func(it state.InboxItem) bool { return it.Text == "tagged v1" })
	check("after its notify")
	conv := decodeBody(t, httpGet(t, alpha.srv.URL+"/conversation?peer="+remoteID))
	for _, raw := range anyList(conv["items"]) {
		it, _ := raw.(map[string]any)
		if name := fmt.Sprint(it["peer_name"]); strings.HasPrefix(name, "remote:") {
			t.Fatalf("item %v peer_name = %s", it["id"], name)
		}
		for _, side := range []string{"from", "to"} {
			if party, _ := it[side].(map[string]any); strings.HasPrefix(fmt.Sprint(party["name"]), "remote:") {
				t.Fatalf("item %v %s.name = %v", it["id"], side, party["name"])
			}
		}
	}
}

// With no name recorded anywhere, a remote agent's row has no display_name
// (never its remote: id): surfaces say "an agent on <remote.machine>".
func TestRemoteRowWithoutANameIsUnnamed(t *testing.T) {
	_, alpha, _ := humanMesh(t)
	h := alpha.h
	id := string(proto.RemotePeerID("beta", "p-9"))
	if row := h.conversationRow(id, "", h.lookup()); row.DisplayName != "" {
		t.Fatalf("display_name = %q", row.DisplayName)
	}
	if row := h.conversationRow(id, "bob@beta", h.lookup()); row.DisplayName != "bob@beta" {
		t.Fatalf("display_name = %q", row.DisplayName)
	}
}

// Clients send to remote.address, as the daemon gives it: a send, a forward
// (of a note and of an ask the human holds) and a reply all take it.
func TestRemoteAddressIsAcceptedEverywhere(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	carol := alpha.agent(t, "carol", "proj", nil)
	bob := beta.agent(t, "bob", "1", nil)
	if status, out := beta.post(t, "/ask", map[string]any{"from_peer": string(bob.id), "to_peer": "human", "text": "which branch?"}); status != 200 {
		t.Fatalf("ask = %d %+v", status, out)
	}
	asked := waitInbox(t, alpha, func(it state.InboxItem) bool { return it.Direction == state.InboxIn && it.Text == "which branch?" })
	address := ""
	for _, raw := range anyList(decodeBody(t, httpGet(t, alpha.srv.URL+"/conversations"))["conversations"]) {
		if row, _ := raw.(map[string]any); row["remote"] != nil {
			address, _ = row["remote"].(map[string]any)["address"].(string)
		}
	}
	if address != string(bob.id)+"@beta" {
		t.Fatalf("remote.address = %q", address)
	}
	if code, out := alpha.post(t, "/conversation", map[string]any{"to": address, "text": "send by address", "idempotency_key": "a1", "surface": "dashboard"}); code != 200 {
		t.Fatalf("send = %d %+v", code, out)
	}
	bob.next(t, "send by address")
	note := decodeBody(t, postJSON(t, alpha.srv.URL+"/notify", map[string]any{"from_peer": string(carol.id), "to_peer": "prass", "text": "note to pass on"}))
	if code, out := alpha.post(t, "/conversation", map[string]any{"forward": note["inbox_item_id"], "to": address, "idempotency_key": "a2", "surface": "dashboard"}); code != 200 || out["forwarded"] != "sent" {
		t.Fatalf("forward of a note = %d %+v", code, out)
	}
	bob.next(t, "note to pass on")
	held := decodeBody(t, postJSON(t, alpha.srv.URL+"/ask", map[string]any{"from_peer": string(carol.id), "to_peer": "prass", "text": "held one"}))
	heldItem := waitInbox(t, alpha, func(it state.InboxItem) bool { return it.CorrelationID == held["correlation_id"] && it.Kind == "ask" })
	if code, out := alpha.post(t, "/conversation", map[string]any{"forward": heldItem.ID, "to": address, "idempotency_key": "a3", "surface": "dashboard"}); code != 200 || out["forwarded"] != "delegated" {
		t.Fatalf("forward of a held ask = %d %+v", code, out)
	}
	bob.next(t, "held one")
	// "@" before no name, or before everyone, names nobody: the reply
	// fails, and the ask stays open (#1465).
	for i, to := range []string{"@", "@*", "@*@alpha", "*@alpha", "@alpha"} {
		if code, out := alpha.post(t, "/conversation", map[string]any{"to": to, "text": "main", "in_reply_to": asked.ID, "idempotency_key": fmt.Sprint("a5-", i), "surface": "dashboard"}); code == 200 {
			t.Fatalf("reply to %q = %d %+v", to, code, out)
		}
		if ask, ok := alpha.asks.Get(asked.CorrelationID); !ok || ask.Closed {
			t.Fatalf("a reply to %q closed the ask", to)
		}
	}
	bob.quiet(t, 200*time.Millisecond)
	if code, out := alpha.post(t, "/conversation", map[string]any{"to": address, "text": "main", "in_reply_to": asked.ID, "idempotency_key": "a4", "surface": "dashboard"}); code != 200 {
		t.Fatalf("reply = %d %+v", code, out)
	}
	bob.next(t, "main")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if ask, ok := alpha.asks.Get(asked.CorrelationID); ok && ask.Closed {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the reply by address did not answer the ask")
}

// Another machine's /peers rows carry address, peer_id@machine, as home
// routes to them; sending to it works, and so does a machine's own address
// for one of its own peers.
func TestPeersRowsCarryTheirAddress(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	carol := alpha.agent(t, "carol", "proj", nil)
	bob := beta.agent(t, "bob", "1", nil)
	address := ""
	for _, raw := range anyList(decodeBody(t, httpGet(t, beta.srv.URL+"/peers"))["peers"]) {
		if row, _ := raw.(map[string]any); row["peer_id"] == string(bob.id) {
			address, _ = row["address"].(string)
		}
	}
	if address != proto.Address(string(bob.id), "beta") {
		t.Fatalf("bob's row address = %q", address)
	}
	if code, out := alpha.post(t, "/conversation", map[string]any{"to": address, "text": "from the row", "idempotency_key": "row1", "surface": "dashboard"}); code != 200 {
		t.Fatalf("send to a row's address = %d %+v", code, out)
	}
	bob.next(t, "from the row")
	own := proto.Address(string(carol.id), "alpha")
	if code, out := alpha.post(t, "/conversation", map[string]any{"to": own, "text": "to my own", "idempotency_key": "row2", "surface": "dashboard"}); code != 200 {
		t.Fatalf("send to this machine's own address = %d %+v", code, out)
	}
	carol.next(t, "to my own")
	if code, out := alpha.post(t, "/notify", map[string]any{"from_peer": string(carol.id), "to_peer": own, "text": "self by address"}); code != 200 {
		t.Fatalf("notify to own address = %d %+v", code, out)
	}
}

// A local agent no longer registered, with no name recorded, has no
// display_name either: never its peer_id. Surfaces say "an agent".
func TestLocalRowWithoutANameIsUnnamed(t *testing.T) {
	_, alpha, _ := humanMesh(t)
	if row := alpha.h.conversationRow("repow-gone-12345678", "", alpha.h.lookup()); row.DisplayName != "" {
		t.Fatalf("display_name = %q", row.DisplayName)
	}
	if row := alpha.h.conversationRow("repow-gone-12345678", "dave", alpha.h.lookup()); row.DisplayName != "dave" {
		t.Fatalf("display_name = %q", row.DisplayName)
	}
}

// A notify queued for an agent that is away shows "queued for its next
// turn" at All while it waits, and the row goes once it is delivered. The
// human's own presence never shows, even under the Peers filter.
func TestQueuedRowShowsOnlyWhileWaiting(t *testing.T) {
	_, alpha, _ := humanMesh(t)
	carol := alpha.agent(t, "carol", "proj", nil)
	dave := alpha.agent(t, "dave", "proj", nil)
	offline(t, alpha, dave)
	sent := decodeBody(t, postJSON(t, alpha.srv.URL+"/notify", map[string]any{"from_peer": string(carol.id), "to_peer": dave.name, "text": "when you're back"}))
	if sent["delivery_state"] != "queued" {
		t.Fatalf("notify = %+v", sent)
	}
	queuedRows := func() int {
		n := 0
		for _, q := range []string{"", "&types=delivery"} {
			for _, raw := range anyList(decodeBody(t, httpGet(t, alpha.srv.URL+"/conversation?peer="+string(dave.id)+"&zoom=all&limit=200"+q))["items"]) {
				if it := raw.(map[string]any); it["excerpt"] == "queued for its next turn" && it["type"] == "delivery" {
					n++
				}
			}
		}
		return n
	}
	if n := queuedRows(); n != 2 {
		t.Fatalf("queued rows while waiting = %d, want one in the default view and one under types=delivery", n)
	}
	back := alpha.agent(t, "dave", "proj", &dave.id)
	back.next(t, "when you're back")
	deadline := time.Now().Add(3 * time.Second)
	for queuedRows() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the queued row stayed after delivery")
		}
		time.Sleep(20 * time.Millisecond)
	}
	humanID, _ := alpha.h.humanPeer()
	for _, raw := range anyList(decodeBody(t, httpGet(t, alpha.srv.URL+"/conversation?peer=*&zoom=all&types=peer&limit=200"))["items"]) {
		it := raw.(map[string]any)
		if from, _ := it["from"].(map[string]any); from["peer_id"] == string(humanID) {
			t.Fatalf("the human's presence is shown: %+v", it)
		}
	}
}

// A note to the human that cites a message from a third machine carries no
// reference home: only what home itself sent is named in home's terms.
func TestReplyRefFromAnotherMachineIsNotCarriedHome(t *testing.T) {
	mesh, alpha, beta := humanMesh(t)
	gamma := startDaemon(t, mesh, "gamma", filepath.Join(t.TempDir(), "gamma.db"), daemonStart{relay: true, inbox: true})
	bob := beta.agent(t, "bob", "team", nil)
	carol := gamma.agent(t, "carol", "team", nil)
	if code, out := gamma.post(t, "/notify", map[string]any{"from_peer": string(carol.id), "to_peer": bob.name + "@beta", "text": "from gamma"}); code != 200 {
		t.Fatalf("carol to bob = %d %+v", code, out)
	}
	frame := bob.next(t, "from gamma")
	if frame["message_id"] == nil {
		t.Fatalf("bob's frame has no message_id: %+v", frame)
	}
	if code, out := beta.post(t, "/notify", map[string]any{"from_peer": string(bob.id), "to_peer": "human", "text": "carol says hi", "in_reply_to": frame["message_id"]}); code != 200 {
		t.Fatalf("bob to the human = %d %+v", code, out)
	}
	if note := waitInbox(t, alpha, func(it state.InboxItem) bool { return it.Text == "carol says hi" }); note.InReplyTo != "" {
		t.Fatalf("a reference from gamma crossed home: %q", note.InReplyTo)
	}
}

// sentRead waits until the human's send id at home reads read by its agent, or not.
func sentRead(t *testing.T, d *remoteDaemon, id string, want bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		item, _ := d.store.InboxItem(context.Background(), id)
		if read := item != nil && item.ReadSurface == state.ReadByRecipient; read == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: the human's send %s read by its agent = %v, want %v (%+v)", d.id, id, !want, want, item)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The human's mail to an agent on another machine reads read once the agent
// has it, as it does here (#1137): pushed into its context, it is read when
// the send returns.
func TestHumansMailElsewhereReadsReadWhenPushed(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	bob := beta.agent(t, "bob", "team", nil)
	_, sent := alpha.post(t, "/conversation", map[string]any{"to": bob.name + "@beta", "text": "ship it?", "idempotency_key": "r1", "surface": "dashboard"})
	bob.next(t, "ship it?")
	id, _ := sent["id"].(string)
	item, _ := alpha.store.InboxItem(context.Background(), id)
	if item == nil || item.ReadSurface != state.ReadByRecipient {
		t.Fatalf("the human's send after the push = %+v, want read by its agent at once", item)
	}
}

// An agent that pulls its mail reads it later: the read crosses back to
// home then, and only from the machine the mail went to.
func TestHumansMailElsewhereReadsReadWhenFetched(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	bob := beta.agent(t, "bob", "team", nil)
	ctx := context.Background()
	if err := beta.h.messages.SetMode(ctx, bob.id, service.MessageDeliveryPull); err != nil {
		t.Fatal(err)
	}
	_, sent := alpha.post(t, "/conversation", map[string]any{"to": bob.name + "@beta", "text": "read when you can", "idempotency_key": "r2", "surface": "dashboard"})
	id, _ := sent["id"].(string)
	sentRead(t, alpha, id, false)
	msgs, _ := beta.store.ListPeerMessages(ctx, state.PeerMessageFilter{PeerID: string(bob.id)})
	if len(msgs) != 1 || msgs[0].ReadAt != "" {
		t.Fatalf("bob's mail = %+v, want one unread", msgs)
	}
	item, _ := alpha.store.InboxItem(ctx, id)
	// Another machine cannot say it was read; nor can it read as anything but read.
	alien := beta.h.remote.link.(*meshLink).from("gamma")
	if code, _, _ := alien.MachineRequest(ctx, "alpha", "POST", "/remote/settled", []byte(fmt.Sprintf(`{"id":%q,"close_reason":"read"}`, item.TraceID))); code != 404 {
		t.Fatalf("a read from another machine = %d, want 404", code)
	}
	link := beta.h.remote.link.(*meshLink)
	if code, _, _ := link.MachineRequest(ctx, "alpha", "POST", "/remote/settled", []byte(fmt.Sprintf(`{"id":%q,"close_reason":"answered"}`, item.TraceID))); code != 422 {
		t.Fatalf("a note settled as answered = %d, want 422", code)
	}
	sentRead(t, alpha, id, false)
	if code, out := beta.post(t, "/messages/"+msgs[0].ID+"/read", map[string]any{}); code != 200 {
		t.Fatalf("bob reads = %d %+v", code, out)
	}
	sentRead(t, alpha, id, true)
}

// Only the human's mail has a read receipt at home: an agent's note read on
// another machine sends nothing back.
func TestAgentsNoteElsewhereSendsNoReadBack(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	var settled atomic.Int32
	// beta's own copy of the link: the read is beta's to send.
	beta.h.remote.link.(*meshLink).lose = func(path string) bool {
		if path == "/remote/settled" {
			settled.Add(1)
		}
		return false
	}
	carol := alpha.agent(t, "carol", "team", nil)
	bob := beta.agent(t, "bob", "team", nil)
	ctx := context.Background()
	if err := beta.h.messages.SetMode(ctx, bob.id, service.MessageDeliveryPull); err != nil {
		t.Fatal(err)
	}
	if code, out := alpha.post(t, "/notify", map[string]any{"from_peer": string(carol.id), "to_peer": bob.name + "@beta", "text": "fyi"}); code != 200 {
		t.Fatalf("carol's note = %d %+v", code, out)
	}
	msgs, _ := beta.store.ListPeerMessages(ctx, state.PeerMessageFilter{PeerID: string(bob.id)})
	if len(msgs) != 1 {
		t.Fatalf("bob's mail = %+v", msgs)
	}
	if code, _ := beta.post(t, "/messages/"+msgs[0].ID+"/read", map[string]any{}); code != 200 {
		t.Fatal("bob could not read")
	}
	time.Sleep(200 * time.Millisecond) // the read hook runs on its own worker
	if n := settled.Load(); n != 0 {
		t.Fatalf("an agent's note read elsewhere sent %d read receipts back", n)
	}
}

// An agent holding an ask from another machine hands it to an agent here
// with forward, as a local one: the answer reaches the asker on its machine
// (#812 S3). One held on another machine still cannot move from here.
func TestAgentForwardsARemoteAskToAnAgentHere(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	carol := alpha.agent(t, "carol", "team", nil)
	dave := alpha.agent(t, "dave", "team", nil)
	bob := beta.agent(t, "bob", "team", nil)
	status, asked := beta.post(t, "/ask", map[string]any{"from_peer": string(bob.id), "to_peer": carol.name + "@alpha", "text": "which port?"})
	if status != 200 {
		t.Fatalf("ask = %d %+v", status, asked)
	}
	frame := carol.next(t, "which port?")
	code, out := alpha.post(t, "/forward", map[string]any{"from_peer": string(carol.id), "message_id": frame["correlation_id"], "to": dave.name, "note": "you own ports"})
	if code != 200 || out["outcome"] != "delegated" {
		t.Fatalf("carol's forward = %d %+v, want delegated", code, out)
	}
	cid := frame["correlation_id"].(string)
	dave.next(t, "which port?")
	// beta's record of bob's ask is held on alpha: it cannot be moved from beta.
	erin := beta.agent(t, "erin", "team", nil)
	if code, out := beta.post(t, "/asks/"+asked["correlation_id"].(string)+"/delegate", map[string]any{"to_peer": erin.name}); code != 409 || out["error"] != "held_elsewhere" {
		t.Fatalf("delegating an ask held on another machine = %d %+v, want 409 held_elsewhere", code, out)
	}
	erin.quiet(t, 100*time.Millisecond)
	if code, out := alpha.post(t, "/ack", map[string]any{"correlation_id": cid, "from_peer": string(dave.id), "message": "8377"}); code != 200 {
		t.Fatalf("dave's ack = %d %+v", code, out)
	}
	bob.next(t, "8377")
}

// A chain across machines (#812): carol's ask, held by dave here, is
// delegated to bob on beta, survives a restart here, is handed on by bob to
// erin on beta (S3), and erin's answer settles back to carol.
func TestDelegationChainAcrossMachinesSettlesBackToTheAsker(t *testing.T) {
	mesh := newMesh()
	dir := t.TempDir()
	alphaDB := filepath.Join(dir, "alpha.db")
	alpha := startDaemon(t, mesh, "alpha", alphaDB, daemonStart{restore: true, relay: true})
	beta := newRemoteDaemon(t, mesh, "beta", filepath.Join(dir, "beta.db"))
	carol := alpha.agent(t, "carol", "team", nil)
	dave := alpha.agent(t, "dave", "team", nil)
	bob := beta.agent(t, "bob", "team", nil)
	erin := beta.agent(t, "erin", "team", nil)
	beta.agent(t, "zed", "1", nil) // a circle that is local to beta
	_, asked := alpha.post(t, "/ask", map[string]any{"from_peer": string(carol.id), "to_peer": dave.name, "text": "which port?"})
	cid := asked["correlation_id"].(string)
	dave.next(t, "which port?")

	// Circles hold across machines: dave cannot reach zed there.
	if code, out := alpha.post(t, "/forward", map[string]any{"from_peer": string(dave.id), "message_id": cid, "to": "zed-claude-code@beta"}); code == 200 {
		t.Fatalf("delegation outside dave's circle = %d %+v", code, out)
	}
	if ask, _ := alpha.asks.Get(cid); ask == nil || ask.ToPeerID != dave.id {
		t.Fatalf("a refused delegation moved the ask: %+v", ask)
	}

	code, out := alpha.post(t, "/forward", map[string]any{"from_peer": string(dave.id), "message_id": cid, "to": bob.name + "@beta", "note": "bob knows"})
	if code != 200 || out["outcome"] != "delegated" {
		t.Fatalf("dave's forward = %d %+v, want delegated", code, out)
	}
	frame := bob.next(t, "which port?")
	carrier, _ := frame["correlation_id"].(string)
	if carrier == "" || carrier == cid || !strings.Contains(fmt.Sprint(frame["text"]), "for @"+carol.name) {
		t.Fatalf("bob got %+v", frame)
	}
	// A nudge cannot reach it while it is held there (reassign and cancel
	// pull it back first, #1145).
	_, err := alpha.h.actionableAsk(context.Background(), cid, false) // what nudge checks first
	var re *routeError
	if !errors.As(err, &re) || re.status != http.StatusConflict || !strings.Contains(fmt.Sprint(re.detail), "held on machine beta") {
		t.Fatalf("nudge while held there = %v, want 409 held on machine beta", err)
	}

	// Restart here: the link is in the ask's record, and the carrier is not
	// an ask of its own.
	_ = carol.conn.CloseNow()
	_ = dave.conn.CloseNow()
	if err := alpha.asks.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	alpha.close()
	mesh.mu.Lock()
	delete(mesh.daemons, "alpha")
	mesh.mu.Unlock()
	alpha = startDaemon(t, mesh, "alpha", alphaDB, daemonStart{restore: true, relay: true})
	if ask, ok := alpha.asks.Get(cid); !ok || ask.Closed || ask.RemoteRow() != carrier {
		t.Fatalf("after a restart the ask is %+v, want held through %s", ask, carrier)
	}
	if _, ok := alpha.asks.Get(carrier); ok {
		t.Fatal("the carrier was restored as an ask of its own")
	}
	carol = alpha.agent(t, "carol", "team", &carol.id)

	if code, out := beta.post(t, "/forward", map[string]any{"from_peer": string(bob.id), "message_id": carrier, "to": erin.name}); code != 200 || out["outcome"] != "delegated" {
		t.Fatalf("bob's forward = %d %+v, want delegated", code, out)
	}
	erin.next(t, "which port?")
	if code, out := beta.post(t, "/ack", map[string]any{"correlation_id": carrier, "from_peer": string(erin.id), "message": "8377"}); code != 200 {
		t.Fatalf("erin's ack = %d %+v", code, out)
	}
	answer := carol.next(t, "8377")
	if !strings.Contains(fmt.Sprint(answer["text"]), "#"+cid) {
		t.Fatalf("carol got %+v, want the answer on her ask", answer)
	}
	eventually(t, func() bool { a, ok := alpha.asks.Get(cid); return ok && a.Closed })
	eventually(t, func() bool {
		row, err := alpha.store.GetOutbound(context.Background(), carrier)
		return err == nil && row.Delivered
	})
}

// A delegation the other machine refuses moves nothing: the ask stays with
// its holder, who is told, and the refused carrier is owed to no one.
func TestRefusedDelegationAcrossMachinesStaysWithTheHolder(t *testing.T) {
	mesh := newMesh()
	refusing := &atomic.Bool{}
	mesh.refuse = func(path string) int {
		if path == "/remote/ask" && refusing.Load() {
			return http.StatusConflict
		}
		return 0
	}
	dir := t.TempDir()
	alpha := newRemoteDaemon(t, mesh, "alpha", filepath.Join(dir, "alpha.db"))
	beta := newRemoteDaemon(t, mesh, "beta", filepath.Join(dir, "beta.db"))
	carol := alpha.agent(t, "carol", "team", nil)
	dave := alpha.agent(t, "dave", "team", nil)
	bob := beta.agent(t, "bob", "team", nil)
	_, asked := alpha.post(t, "/ask", map[string]any{"from_peer": string(carol.id), "to_peer": dave.name, "text": "which port?"})
	cid := asked["correlation_id"].(string)
	dave.next(t, "which port?")
	refusing.Store(true)
	code, out := alpha.post(t, "/forward", map[string]any{"from_peer": string(dave.id), "message_id": cid, "to": bob.name + "@beta"})
	if code != http.StatusConflict || !strings.Contains(fmt.Sprint(out["detail"]), "still yours") {
		t.Fatalf("a refused delegation = %d %+v", code, out)
	}
	ask, ok := alpha.asks.Get(cid)
	if !ok || ask.Closed || ask.ToPeerID != dave.id || len(ask.Delegations) != 0 {
		t.Fatalf("after the refusal the ask is %+v, want dave's", ask)
	}
	// dave still answers it, and carol gets it.
	if code, out := alpha.post(t, "/ack", map[string]any{"correlation_id": cid, "from_peer": string(dave.id), "message": "8377"}); code != 200 {
		t.Fatalf("dave's ack = %d %+v", code, out)
	}
	carol.next(t, "8377")
	bob.quiet(t, 100*time.Millisecond)
}

// lostNoteReply loses the create reply of a cross-machine note that landed.
type lostNoteReply struct{ machineLink }

func (l lostNoteReply) MachineRequest(ctx context.Context, machine, method, path string, body []byte) (int, []byte, error) {
	status, b, err := l.machineLink.MachineRequest(ctx, machine, method, path, body)
	if path == "/remote/notify" && err == nil && status == 200 {
		return 0, nil, errors.New("lost create reply")
	}
	return status, b, err
}

// A doubted send its recipient later reads is delivered on the Wire, as the
// receipt settles it in the conversation, held by its recipient; the doubt
// stays in its history (#1442 review).
func TestARecipientsReadSettlesTheWiresDoubt(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	alpha.h.remote.link = lostNoteReply{alpha.h.remote.link}
	bob := beta.agent(t, "bob", "team", nil)
	ctx := context.Background()
	if err := beta.h.messages.SetMode(ctx, bob.id, service.MessageDeliveryPull); err != nil {
		t.Fatal(err)
	}
	code, sent := alpha.post(t, "/conversation", map[string]any{"to": bob.name + "@beta", "text": "read later", "idempotency_key": "k", "surface": "dashboard"})
	if code != 200 || sent["warning"] == nil {
		t.Fatalf("sent: %d %+v", code, sent)
	}
	id := sent["id"].(string)
	item, err := alpha.store.InboxItem(ctx, id)
	if err != nil || item == nil {
		t.Fatalf("item: %v", err)
	}
	wire := service.NewWire(alpha.asks, alpha.store, alpha.h.reg, alpha.store, config.Defaults().Wire.Stuck)
	if got, _, _ := wire.Thread(ctx, item.TraceID); got.State != "remote_uncertain" {
		t.Fatalf("before the read: %q", got.State)
	}
	msgs, err := beta.store.ListPeerMessages(ctx, state.PeerMessageFilter{PeerID: string(bob.id)})
	if err != nil || len(msgs) != 1 {
		t.Fatalf("messages: %+v %v", msgs, err)
	}
	if code, out := beta.post(t, "/messages/"+msgs[0].ID+"/read", map[string]any{}); code != 200 {
		t.Fatalf("read: %d %+v", code, out)
	}
	sentRead(t, alpha, id, true)
	got, found, err := wire.Thread(ctx, item.TraceID)
	if err != nil || !found || got.State != "delivered" || got.Open || got.Holder.PeerID != proto.RemotePeerID("beta", string(bob.id)) {
		t.Fatalf("after the read: %q open %v holder %q found %v err %v; want delivered to bob", got.State, got.Open, got.Holder.PeerID, found, err)
	}
	doubted := false
	for _, st := range got.Stages {
		doubted = doubted || st.Stage == state.StageDeliveryUncertain
	}
	if !doubted {
		t.Fatal("the doubt left the thread's history")
	}
	// The receipt is the thread's latest activity, recorded against bob, so
	// a list by recent activity finds it (#1484 review).
	last := got.Stages[len(got.Stages)-1]
	if last.Stage != state.StageRecipientRead || last.Peer.PeerID != proto.RemotePeerID("beta", string(bob.id)) || got.LastAt.Format("2006-01-02T15:04:05.000Z") != last.At {
		t.Fatalf("last stage %+v, thread last at %v", last, got.LastAt)
	}
	page, err := wire.Threads(ctx, service.WireFilter{Since: time.Minute})
	if err != nil || len(page.Threads) != 1 || page.Threads[0].State != "delivered" {
		t.Fatalf("recent threads: %+v %v", page.Threads, err)
	}
}
