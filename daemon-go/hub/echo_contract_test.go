package hub

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// The echo contract a surface builds on (#v0.22.3 Telegram echo): a send of
// the human's from one surface is announced with whose it is and where it was
// written, and another surface that shows it as one of its own messages can
// record that, so a reply to its echo continues the send's thread.
func TestHumanSendEchoContract(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	carol := s.connect(t, map[string]any{"display_name": "carol", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/carol"}, nil)
	stream := s.openStream(t, "")

	sent := decodeBody(t, postJSON(t, s.srv.URL+"/conversation", map[string]any{"to": string(carol.id), "text": "ship it", "idempotency_key": "e1", "surface": "ios"}))
	id, _ := sent["id"].(string)
	ev := stream.waitEvent(t, func(e map[string]any) bool { return e["type"] == "conversation_item" && e["item_id"] == id })
	if ev["from_role"] != "human" || ev["surface"] != "app" {
		t.Fatalf("conversation_item for the human's send = %v", ev)
	}

	first := carol.waitFrame(func(f map[string]any) bool { return strings.HasPrefix(fmt.Sprint(f["text"]), "ship it") })
	postJSON(t, s.srv.URL+"/ack", map[string]any{"correlation_id": first["correlation_id"], "from_peer": string(carol.id), "message": "shipped"}).Body.Close()

	// Telegram echoes it as its messages 501 and 510 (a split) and records
	// that.
	resp := postJSON(t, s.srv.URL+"/inbox/"+id+"/rendered", map[string]any{"surface": "telegram", "surface_ref": "501", "surface_refs": []string{"510"}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("rendered = %d", resp.StatusCode)
	}
	resp.Body.Close()
	// A swipe-reply to the echo continues the thread: mail to carol, linked
	// to the send (it arrives with the "replying to" context line), opening
	// nothing (#994).
	out := decodeBody(t, postJSON(t, s.srv.URL+"/inbox/reply", map[string]any{"surface": "telegram", "surface_ref": "501", "ref": "502", "text": "and the docs"}))
	if out["item_id"] != id || out["action"] != "replied" {
		t.Fatalf("reply to the echo = %v", out)
	}
	// It names the human's own reply as their item, for the read receipt.
	if sent, _ := out["sent_item"].(string); sent == "" || sent == id {
		t.Fatalf("reply names no sent item of its own: %v", out)
	}
	carol.waitFrame(func(f map[string]any) bool {
		return f["text"] != nil && f["from_role"] == "human" && strings.Contains(fmt.Sprint(f["text"]), "and the docs")
	})

	pushTime := func() string {
		got, err := http.Get(s.srv.URL + "/inbox/" + id)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range decodeBody(t, got)["pushes"].([]any) {
			if push := p.(map[string]any); push["surface"] == "telegram" {
				return fmt.Sprint(push["ts"])
			}
		}
		return ""
	}
	before := pushTime()
	time.Sleep(5 * time.Millisecond) // a rewrite would carry a later time
	// A reply to the echo's second part continues the thread too.
	if out := decodeBody(t, postJSON(t, s.srv.URL+"/inbox/reply", map[string]any{"surface": "telegram", "surface_ref": "510", "ref": "511", "text": "and the part two"})); out["item_id"] != id {
		t.Fatalf("reply to the echo's second part = %v", out)
	}
	// A later record that adds another message the item took there (a
	// secondary ref) keeps the push: a swipe-reply to that message continues
	// the same thread, and the echo stays the ref edits anchor to (#1444).
	resp = postJSON(t, s.srv.URL+"/inbox/"+id+"/rendered", map[string]any{"surface": "telegram", "surface_ref": "501", "surface_refs": []string{"503"}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("rendered with another ref = %d", resp.StatusCode)
	}
	resp.Body.Close()
	out = decodeBody(t, postJSON(t, s.srv.URL+"/inbox/reply", map[string]any{"surface": "telegram", "surface_ref": "503", "ref": "504", "text": "and the tests"}))
	if out["item_id"] != id || out["action"] != "replied" {
		t.Fatalf("reply to the added ref = %v", out)
	}
	carol.waitFrame(func(f map[string]any) bool {
		return f["from_role"] == "human" && strings.Contains(fmt.Sprint(f["text"]), "and the tests")
	})
	got, err := http.Get(s.srv.URL + "/inbox/" + id)
	if err != nil {
		t.Fatal(err)
	}
	item := decodeBody(t, got)
	pushes, _ := item["pushes"].([]any)
	telegram := ""
	for _, p := range pushes {
		if push := p.(map[string]any); push["surface"] == "telegram" {
			telegram = fmt.Sprint(push["surface_ref"])
		}
	}
	if telegram != "501" {
		t.Fatalf("pushes = %v, want telegram's primary ref still the echo 501", pushes)
	}
	// Only a ref was added: the push keeps its time, which reconnect
	// catch-up reads as its cutoff.
	if after := pushTime(); before == "" || after != before {
		t.Fatalf("telegram push time %q became %q", before, after)
	}

	if resp := postJSON(t, s.srv.URL+"/inbox/nope/rendered", map[string]any{"surface": "telegram", "surface_ref": "9"}); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown item = %d", resp.StatusCode)
	}
	if resp := postJSON(t, s.srv.URL+"/inbox/"+id+"/rendered", map[string]any{"surface": "telegram"}); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("missing surface_ref = %d", resp.StatusCode)
	}
}

// A pushed item names its sender by label (#832), so a bridge's header reads
// as the app does ("Carol"), not @carol-claude-code.
func TestPushedItemsCarryLabels(t *testing.T) {
	s := newInboxStack(t)
	bridge := s.connect(t, map[string]any{"display_name": "telegram", "circle": "default", "backend": "claude-code",
		"role": "service", "path": "/telegram", "capabilities": []string{proto.CapInboxSurface}}, telegramSurface)
	carol := s.connect(t, map[string]any{"display_name": "carol", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/carol"}, nil)
	postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(carol.id), "to_peer": "human", "text": "deployed"}).Body.Close()
	f := bridge.waitFrame(func(f map[string]any) bool {
		item, _ := f["item"].(map[string]any)
		return f["type"] == "inbox_item" && item["text"] == "deployed"
	})
	if item := f["item"].(map[string]any); item["from_label"] != "Carol" {
		t.Fatalf("pushed item = %v", item)
	}
}

// The read receipt contract the bridges build on (mail PR 6): a send written
// on Telegram, once its agent has it, is announced as read with the surface
// it came from and the id POST /conversation returned, so the bridge can put
// 👀 on the human's own message.
func TestHumanSendReadReceiptContract(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	carol := s.connect(t, map[string]any{"display_name": "carol", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/carol"}, nil)
	stream := s.openStream(t, "")

	sent := decodeBody(t, postJSON(t, s.srv.URL+"/conversation", map[string]any{"to": string(carol.id), "text": "ship it", "idempotency_key": "telegram:77", "surface": "telegram", "ref": "77"}))
	id, _ := sent["id"].(string)
	if id == "" {
		t.Fatalf("the send names no item: %v", sent)
	}
	carol.waitFrame(func(f map[string]any) bool { return strings.Contains(fmt.Sprint(f["text"]), "ship it") })
	stream.waitEvent(t, func(e map[string]any) bool {
		return e["type"] == "conversation_item" && e["item_id"] == id && e["from_role"] == "human" &&
			e["surface"] == "telegram" && e["state"] == "read"
	})
}

// A caveat recorded on a send is announced, though its state stays the
// same, so an echo already shown elsewhere can say it (#1435 review).
func TestASendsCaveatIsAnnounced(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	carol := s.connect(t, map[string]any{"display_name": "carol", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/carol"}, nil)
	// In pull mode the send waits unread, so its caveat stands.
	if _, err := s.h.setMessageDelivery(context.Background(), string(carol.id), "pull"); err != nil {
		t.Fatal(err)
	}
	stream := s.openStream(t, "")
	sent := decodeBody(t, postJSON(t, s.srv.URL+"/conversation", map[string]any{"to": string(carol.id), "text": "ship it", "idempotency_key": "c1", "surface": "ios"}))
	id, _ := sent["id"].(string)
	first := stream.waitEvent(t, func(e map[string]any) bool { return e["type"] == "conversation_item" && e["item_id"] == id })
	if first["delivery"] != nil {
		t.Fatalf("a plain send announced a caveat: %v", first)
	}
	s.inbox.MarkSentUncertain(context.Background(), id, "delivery to carol is uncertain; do not resend")
	stream.waitEvent(t, func(e map[string]any) bool {
		return e["type"] == "conversation_item" && e["item_id"] == id && e["delivery"] == "uncertain"
	})
}
