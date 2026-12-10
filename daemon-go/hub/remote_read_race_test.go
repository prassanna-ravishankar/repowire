package hub

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// #1150: the human's mail to a pull-mode agent on another machine, read
// before home has heard the create's answer. The read receipt the target
// pushes then has to find the human's send already recorded at home.
func TestAReadBeforeTheSendReturnsReachesHome(t *testing.T) {
	t.Skip("#1150: home records the human's send after /remote/notify returns, so this read's push gets 404 and is lost; step 2 records it first")
	_, alpha, beta := humanMesh(t)
	bob := beta.agent(t, "bob", "team", nil)
	ctx := context.Background()
	if err := beta.h.messages.SetMode(ctx, bob.id, service.MessageDeliveryPull); err != nil {
		t.Fatal(err)
	}
	var pushed atomic.Int32
	settled := make(chan struct{}, 1)
	beta.h.remote.link.(*meshLink).served = func(path string) {
		if path == "/remote/settled" {
			settled <- struct{}{}
		}
	}
	alpha.h.remote.link.(*meshLink).served = func(path string) {
		if path != "/remote/notify" {
			return
		}
		// Bob reads it within the round trip: beta pushes the receipt home
		// while home still waits for the create's answer.
		msgs, _ := beta.store.ListPeerMessages(ctx, state.PeerMessageFilter{PeerID: string(bob.id)})
		if len(msgs) != 1 {
			t.Errorf("bob's mail = %+v", msgs)
			return
		}
		if code, out := beta.post(t, "/messages/"+msgs[0].ID+"/read", map[string]any{}); code != http.StatusOK {
			t.Errorf("bob reads = %d %+v", code, out)
		}
		// Home answers the push before it hears the create's answer.
		select {
		case <-settled:
			pushed.Add(1)
		case <-time.After(3 * time.Second):
			t.Error("beta never pushed the read receipt")
		}
	}
	code, sent := alpha.post(t, "/conversation", map[string]any{"to": bob.name + "@beta", "text": "quick one", "idempotency_key": "race", "surface": "dashboard"})
	if items := humansSends(t, alpha); len(items) != 1 {
		t.Fatalf("the human's sends %+v", items)
	}
	if code != http.StatusOK || pushed.Load() != 1 {
		t.Fatalf("send = %d %+v (read in the window: %d)", code, sent, pushed.Load())
	}
	sentRead(t, alpha, sent["id"].(string), true)
}

// Today a definite refusal of the human's cross-machine mail is an error and
// leaves nothing in the human's conversation (#1150 step 2 records the send
// first and resolves it not_delivered with the same reason).
func TestARefusedCrossMachineSendIsAnErrorAndRecordsNothingToday(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	bob := beta.agent(t, "bob", "team", nil)
	alpha.h.remote.link.(*meshLink).refuse = func(path string) int {
		if path == "/remote/notify" {
			return http.StatusConflict
		}
		return 0
	}
	code, out := alpha.post(t, "/conversation", map[string]any{"to": bob.name + "@beta", "text": "refused", "idempotency_key": "no", "surface": "dashboard"})
	if code == http.StatusOK || !strings.Contains(strings.ToLower(errorText(out)), "remote/notify on beta") {
		t.Fatalf("refused send = %d %+v", code, out)
	}
	if items := humansSends(t, alpha); len(items) != 0 {
		t.Fatalf("the human's conversation recorded %+v", items)
	}
}

// humansSends are the human's own sends in their conversation, as a client
// reads it (ListInbox lists only what reached the human).
func humansSends(t *testing.T, d *remoteDaemon) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, raw := range anyList(decodeBody(t, httpGet(t, d.srv.URL+"/conversation?peer=*"))["items"]) {
		item, _ := raw.(map[string]any)
		if from, _ := item["from"].(map[string]any); from["role"] == "human" {
			out = append(out, item)
		}
	}
	return out
}

// errorText is a route error's detail as a client reads it.
func errorText(out map[string]any) string {
	for _, k := range []string{"detail", "error"} {
		if s, ok := out[k].(string); ok {
			return s
		}
	}
	return ""
}
