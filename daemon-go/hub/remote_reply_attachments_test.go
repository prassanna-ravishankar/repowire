package hub

import (
	"net/http"
	"testing"
)

// #1205, today: a reply with attachments that settles an ask from another
// machine is accepted, and only its text crosses. The asker hears the reply
// without the files, and the holder is told nothing. The fix carries them
// across, or refuses the reply, never drops them silently.
func TestAReplyWithAttachmentsToARemoteAskDropsThemToday(t *testing.T) {
	_, alpha, beta, asker, bob, cid := heldAsk(t)
	withStore(t, alpha)
	withStore(t, beta)
	log := beta.upload(t, "build.log", "ok 42")

	code, out := beta.post(t, "/ack", map[string]any{"correlation_id": cid, "from_peer": string(bob.id), "message": "42, log attached", "attachments": []map[string]any{log}})
	if code != http.StatusOK || out["error"] != nil || out["warning"] != nil {
		t.Fatalf("bob's reply = %d %+v", code, out)
	}
	frame := asker.next(t, "42, log attached")
	if paths := attachmentPaths(frame); len(paths) != 0 {
		t.Fatalf("the asker's frame lists %v", paths)
	}
	// Beta took the file: it is on the closed ask there, so the drop is at
	// the hop, not in the reply.
	if ask, _ := beta.asks.Get(cid); !ask.Closed || ask.CloseReason != "ack_with_msg" || len(ask.ReplyAttachments) != 1 {
		t.Fatalf("the ask on beta = %+v", ask)
	}
}
