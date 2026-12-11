package hub

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// #1205: a reply with attachments to an ask from another machine would
// cross as text alone, so it is refused, loudly, before anything is sent.
// The ask stays open, and a reply without the files still settles it.
func TestAReplyWithAttachmentsToARemoteAskIsRefusedAndTheAskStaysOpen(t *testing.T) {
	_, alpha, beta, asker, bob, cid := heldAsk(t)
	withStore(t, alpha)
	withStore(t, beta)
	log := beta.upload(t, "build.log", "ok 42")

	code, out := beta.post(t, "/ack", map[string]any{"correlation_id": cid, "from_peer": string(bob.id), "message": "42, log attached", "attachments": []map[string]any{log}})
	detail := errorText(out)
	if code != http.StatusUnprocessableEntity || !strings.Contains(detail, "stays open") || !strings.Contains(detail, "@alpha") || !strings.Contains(detail, "notify") {
		t.Fatalf("bob's reply = %d %+v", code, out)
	}
	if ask, _ := beta.asks.Get(cid); ask.Closed || ask.ReplyText != nil {
		t.Fatalf("the ask on beta = %+v", ask)
	}
	asker.quiet(t, 200*time.Millisecond)

	if code, out := beta.post(t, "/ack", map[string]any{"correlation_id": cid, "from_peer": string(bob.id), "message": "42"}); code != http.StatusOK {
		t.Fatalf("bob's reply without the file = %d %+v", code, out)
	}
	asker.next(t, "] 42")
}
