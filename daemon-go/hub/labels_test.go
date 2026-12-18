package hub

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

// Every surface reads the same label for an agent (#832): /peers rows,
// conversation rows, items and their parties, and inbox items. A label two
// agents would share falls back to each one's display name; the human has
// none; an agent on another machine reads "<label> on <machine>".
func TestLabelsAreTheSameEverywhere(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	carol := alpha.agent(t, "repowire-3", "proj", nil)
	apiA := alpha.agent(t, "api", "proj", nil)
	apiB := alpha.agentAs(t, "api_", "proj", proto.RoleAgent, nil) // reads "Api" too
	bob := beta.agent(t, "bob", "1", nil)
	postJSON(t, alpha.srv.URL+"/notify", map[string]any{"from_peer": string(carol.id), "to_peer": "prass", "text": "hello"}).Body.Close()
	if status, out := beta.post(t, "/ask", map[string]any{"from_peer": string(bob.id), "to_peer": "human", "text": "which branch?"}); status != 200 {
		t.Fatalf("remote ask = %d %+v", status, out)
	}
	waitInbox(t, alpha, func(it state.InboxItem) bool { return it.Text == "which branch?" })
	remoteID := string(proto.RemotePeerID("beta", string(bob.id)))

	labels := map[string]string{}
	for _, raw := range anyList(decodeBody(t, httpGet(t, alpha.srv.URL+"/peers"))["peers"]) {
		row := raw.(map[string]any)
		labels[fmt.Sprint(row["peer_id"])] = fmt.Sprint(row["label"])
		if row["role"] == "human" && (row["label"] != nil || row["remote_label"] != nil) {
			t.Fatalf("the human has a label: %+v", row)
		}
		// As a viewer on another machine reads it, built here (#832).
		if row["peer_id"] == string(carol.id) && (row["remote_label"] != "Repowire 3 on alpha" || row["remote_name"] != carol.name+"@alpha") {
			t.Fatalf("carol's row for a viewer elsewhere = %v / %v", row["remote_label"], row["remote_name"])
		}
		if row["peer_id"] == string(apiA.id) && row["remote_label"] != apiA.name+"@alpha" {
			t.Fatalf("a label that fell back reads name@machine elsewhere: %v", row["remote_label"])
		}
	}
	if labels[string(carol.id)] != "Repowire 3" {
		t.Fatalf("carol's /peers label = %q (%s)", labels[string(carol.id)], carol.name)
	}
	if labels[string(apiA.id)] != apiA.name || labels[string(apiB.id)] != apiB.name {
		t.Fatalf("a shared label must fall back: %q=%q, %q=%q", apiA.name, labels[string(apiA.id)], apiB.name, labels[string(apiB.id)])
	}

	rows := map[string]map[string]any{}
	for _, raw := range anyList(decodeBody(t, httpGet(t, alpha.srv.URL+"/conversations"))["conversations"]) {
		row := raw.(map[string]any)
		rows[fmt.Sprint(row["peer"])] = row
	}
	if rows[string(carol.id)]["label"] != "Repowire 3" || rows[remoteID]["label"] != "Bob on beta" {
		t.Fatalf("conversation rows: carol %+v, bob %+v", rows[string(carol.id)], rows[remoteID])
	}

	conv := decodeBody(t, httpGet(t, alpha.srv.URL+"/conversation?peer="+string(carol.id)))
	first := anyList(conv["items"])[0].(map[string]any)
	from := first["from"].(map[string]any)
	to := first["to"].(map[string]any)
	if first["peer_label"] != "Repowire 3" || from["label"] != "Repowire 3" || to["label"] != nil {
		t.Fatalf("item = peer_label %v, from %+v, to %+v", first["peer_label"], from, to)
	}

	found := false
	for _, raw := range anyList(decodeBody(t, httpGet(t, alpha.srv.URL+"/inbox"))["items"]) {
		it := raw.(map[string]any)
		if it["text"] == "which branch?" {
			found = true
			if it["from_label"] != "Bob on beta" || it["to_label"] != nil {
				t.Fatalf("remote inbox item labels = %v / %v", it["from_label"], it["to_label"])
			}
		}
		if it["text"] == "hello" && it["from_label"] != "Repowire 3" {
			t.Fatalf("carol's inbox item from_label = %v", it["from_label"])
		}
	}
	if !found {
		t.Fatal("no remote inbox item")
	}
}

// A session that reported a name of its own reads by it as written; the
// address derived from it is what the peer is reached by.
func TestASessionTitleIsItsLabel(t *testing.T) {
	_, alpha, _ := humanMesh(t)
	app := alpha.agent(t, "app", "proj", nil)
	if name, ok := alpha.h.reg.ApplyNativeName(context.Background(), app.id, "Fix: the login flow"); !ok || name != "fix-the-login-flow" {
		t.Fatalf("the session name gave the address %q (%v)", name, ok)
	}
	for _, raw := range anyList(decodeBody(t, httpGet(t, alpha.srv.URL+"/peers"))["peers"]) {
		row := raw.(map[string]any)
		if row["peer_id"] != string(app.id) {
			continue
		}
		if row["label"] != "Fix: the login flow" || row["display_name"] != "fix-the-login-flow" || row["remote_label"] != "Fix: the login flow on alpha" {
			t.Fatalf("titled session reads label %v, address %v, elsewhere %v", row["label"], row["display_name"], row["remote_label"])
		}
		return
	}
	t.Fatal("the session is not listed")
}

// A session titled with the human's own name does not read as the human: it
// keeps the label its address gives.
func TestASessionTitledAsTheHumanKeepsItsAddressLabel(t *testing.T) {
	_, alpha, _ := humanMesh(t)
	_, humanName := alpha.h.humanPeer()
	if humanName == "" {
		t.Skip("this mesh has no human")
	}
	app := alpha.agent(t, "app", "proj", nil)
	title := "« " + strings.ToUpper(string(humanName)) + " »"
	alpha.h.reg.ApplyNativeName(context.Background(), app.id, title)
	for _, raw := range anyList(decodeBody(t, httpGet(t, alpha.srv.URL+"/peers"))["peers"]) {
		row := raw.(map[string]any)
		if row["peer_id"] != string(app.id) {
			continue
		}
		if row["label"] == title {
			t.Fatalf("a session titled %q reads by it", title)
		}
		return
	}
	t.Fatal("the session is not listed")
}
