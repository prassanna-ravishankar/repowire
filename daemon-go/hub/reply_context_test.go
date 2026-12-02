package hub

import (
	"context"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/service"
)

// A human reply's in_reply_to reaches the agent as context, on every surface
// at once: a reply to a note or a closed ask says what it replies to; a
// reply that answers an open ask is the ask's answer, unchanged; an unknown
// reference adds nothing. read_message and the created trace carry it too.
func TestHumanReplyCarriesWhatItRepliesTo(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	ctx := context.Background()
	send := func(key, text, inReplyTo string) string {
		t.Helper()
		body := decodeBody(t, postJSON(t, s.srv.URL+"/conversation", map[string]any{"text": text, "to": string(alpha.id), "in_reply_to": inReplyTo, "idempotency_key": key}))
		cid, _ := body["correlation_id"].(string)
		if cid == "" {
			t.Fatalf("send %s = %+v", key, body)
		}
		return cid
	}
	frameFor := func(cid string) map[string]any {
		return alpha.waitFrame(func(f map[string]any) bool { return f["correlation_id"] == cid && f["type"] == "ask" })
	}

	// A note.
	note := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "Torale cleanup done: 1,832 old status notes deleted"}))
	cid := send("k1", "why did we do this?", note["inbox_item_id"].(string))
	f := frameFor(cid)
	if text, _ := f["text"].(string); !strings.HasPrefix(text, `(replying to your note: "Torale cleanup done: 1,832 old status notes deleted")`) || !strings.Contains(text, "why did we do this?") {
		t.Fatalf("reply to a note = %q", f["text"])
	}
	if row := s.waitStage(t, cid, "created"); row.Detail["in_reply_to"] != note["inbox_item_id"] {
		t.Fatalf("created stage = %+v", row.Detail)
	}
	if id, _ := f["message_id"].(string); id != "" {
		view, err := s.h.readMessage(ctx, id, alpha.id, true)
		if err != nil || !strings.Contains(view.ReplyingTo, "your note") || !strings.Contains(formatMessage(view), "replying to your note") {
			t.Fatalf("read_message = %+v %v", view, err)
		}
	} else {
		t.Fatalf("frame has no message_id: %+v", f)
	}

	// A closed ask.
	asked := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "which branch?"}))
	askCID := asked["correlation_id"].(string)
	held := s.itemFor(t, askCID)
	if _, ok := s.asks.Close(ctx, askCID, "expired"); !ok {
		t.Fatal("could not close the ask")
	}
	cid = send("k2", "main, sorry for the wait", held.ID)
	if text, _ := frameFor(cid)["text"].(string); !strings.HasPrefix(text, `(replying to your ask #`+askCID+`, now closed: "which branch?")`) {
		t.Fatalf("reply to a closed ask = %q", text)
	}

	// An open ask: the reply is its answer, as before.
	open := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "ship it?"}))
	openCID := open["correlation_id"].(string)
	answered := decodeBody(t, postJSON(t, s.srv.URL+"/conversation", map[string]any{"text": "yes", "to": string(alpha.id), "in_reply_to": s.itemFor(t, openCID).ID, "idempotency_key": "k3"}))
	if answered["answered"] != "acked" || answered["correlation_id"] != openCID {
		t.Fatalf("a reply to an open ask = %+v, want its answer", answered)
	}
	ack := alpha.waitFrame(func(f map[string]any) bool {
		text, _ := f["text"].(string)
		return f["type"] == "notify" && strings.Contains(text, "#"+openCID)
	})
	if text, _ := ack["text"].(string); strings.Contains(text, "(replying to") {
		t.Fatalf("an answer grew a reply line: %q", text)
	}

	// An unknown reference adds nothing.
	cid = send("k4", "hello again", "inb-nope")
	if text, _ := frameFor(cid)["text"].(string); strings.Contains(text, "(replying to") || !strings.Contains(text, "hello again") {
		t.Fatalf("unknown in_reply_to = %q", text)
	}
}

// in_reply_to resolves only what the recipient took part in: a peer cannot
// read another conversation's text by naming its id (review of #787).
func TestReplyContextOnlyForTheRecipientsOwnItems(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)
	secret := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(beta.id), "to_peer": "prass", "text": "the secret plan"}))
	cid := secret["correlation_id"].(string)
	for _, ref := range []string{cid, s.itemFor(t, cid).ID} {
		resp := postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": string(alpha.id), "text": "probe " + ref, "in_reply_to": ref})
		decodeBody(t, resp)
		f := alpha.waitFrame(func(f map[string]any) bool {
			text, _ := f["text"].(string)
			return strings.Contains(text, "probe "+ref)
		})
		if text, _ := f["text"].(string); strings.Contains(text, "secret plan") || strings.Contains(text, "(replying to") {
			t.Fatalf("in_reply_to %s leaked: %q", ref, text)
		}
	}
}
