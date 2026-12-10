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
// pushes finds the human's send, recorded before it went.
func TestAReadBeforeTheSendReturnsReachesHome(t *testing.T) {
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

// A definite refusal of the human's cross-machine mail is an error, and the
// send, recorded before it went, reads Not delivered (state failed) with the
// same reason the error gives (#1150).
func TestARefusedCrossMachineSendReadsNotDeliveredWithTheErrorsReason(t *testing.T) {
	_, alpha, beta := humanMesh(t)
	bob := beta.agent(t, "bob", "team", nil)
	alpha.h.remote.link.(*meshLink).refuse = func(path string) int {
		if path == "/remote/notify" {
			return http.StatusConflict
		}
		return 0
	}
	code, out := alpha.post(t, "/conversation", map[string]any{"to": bob.name + "@beta", "text": "refused", "idempotency_key": "no", "surface": "dashboard"})
	detail := errorText(out)
	if code == http.StatusOK || !strings.Contains(strings.ToLower(detail), "remote/notify on beta") {
		t.Fatalf("refused send = %d %+v", code, out)
	}
	items := humansSends(t, alpha)
	if len(items) != 1 || items[0]["state"] != "failed" {
		t.Fatalf("the human's sends %+v, want one failed", items)
	}
	resolution, _ := items[0]["resolution"].(map[string]any)
	if resolution["reason"] != detail {
		t.Fatalf("the row's reason %q, the error's %q", resolution["reason"], detail)
	}
	bob.quiet(t, 200*time.Millisecond)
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

// With the send recorded first, a read during delivery is reported twice:
// on the create receipt (#1149) and by the target's push. The receipt still
// counts when the push is lost.
func TestAReadDuringDeliveryRidesTheCreateReceiptWhenThePushIsLost(t *testing.T) {
	_, alpha, beta, losing := humanMeshLosing(t)
	bob := beta.agent(t, "bob", "team", nil)
	losing.Store("/remote/settled")
	code, sent := alpha.post(t, "/conversation", map[string]any{"to": bob.name + "@beta", "text": "pushed to you", "idempotency_key": "lost-push", "surface": "dashboard"})
	if code != http.StatusOK {
		t.Fatalf("send = %d %+v", code, sent)
	}
	bob.next(t, "pushed to you")
	sentRead(t, alpha, sent["id"].(string), true)
}
