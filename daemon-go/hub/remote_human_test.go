package hub

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/state"
)

// humanMesh is two machines with an owner's human each; alpha is home.
func humanMesh(t *testing.T) (*meshLink, *remoteDaemon, *remoteDaemon) {
	t.Helper()
	mesh := newMesh()
	*mesh.home = "alpha"
	dir := t.TempDir()
	alpha := startDaemon(t, mesh, "alpha", filepath.Join(dir, "alpha.db"), daemonStart{relay: true, inbox: true})
	beta := startDaemon(t, mesh, "beta", filepath.Join(dir, "beta.db"), daemonStart{relay: true, inbox: true})
	return mesh, alpha, beta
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
// circle: the agent hears @human, and its answer comes back to the human's
// conversation at home with the send's state (rfcs/machines.md slice 2).
func TestHumanSendsToAnAgentOnAnotherMachine(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	bob := beta.agent(t, "bob", "1", nil) // a reserved, local-only circle
	status, sent := alpha.post(t, "/conversation", map[string]any{"to": bob.name + "@beta", "text": "ship it?", "idempotency_key": "k1", "surface": "dashboard"})
	cid, _ := sent["correlation_id"].(string)
	sentID, _ := sent["id"].(string)
	if status != 200 || cid == "" || sentID == "" {
		t.Fatalf("send = %d %+v", status, sent)
	}
	frame := bob.next(t, "ship it?")
	if frame["from_role"] != "human" {
		t.Fatalf("bob heard %+v, want it from the human", frame)
	}
	if code, out := beta.post(t, "/ack", map[string]any{"correlation_id": frame["correlation_id"], "from_peer": string(bob.id), "message": "yes, shipped"}); code != 200 {
		t.Fatalf("ack = %d %+v", code, out)
	}
	waitInbox(t, alpha, func(it state.InboxItem) bool { return it.Direction == state.InboxIn && it.Text == "yes, shipped" })
	// The human's own send is in their conversation at home, answered.
	var sentItem *state.InboxItem
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		sentItem, _ = alpha.store.InboxItem(context.Background(), sentID)
		if sentItem != nil && sentItem.Resolution == "answered" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if sentItem == nil || sentItem.Direction != state.InboxOut || sentItem.Resolution != "answered" {
		t.Fatalf("the human's send = %+v, want an answered outbound item", sentItem)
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
	if status, out := beta.post(t, "/ask", map[string]any{"from_peer": string(bob.id), "to_peer": "human", "text": "anyone?"}); status < 400 {
		t.Fatalf("an ask to an offline home = %d %+v, want it refused", status, out)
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
	if _, from, err := alpha.h.remoteCaller(string(asker.id), false); err != nil || from.IsHuman() {
		t.Fatalf("an agent's principal = %+v %v", from, err)
	}
	human, _ := alpha.h.humanPeer()
	if _, from, err := alpha.h.remoteCaller(string(human), false); err != nil || !from.IsHuman() {
		t.Fatalf("the human's principal = %+v %v", from, err)
	}
}
