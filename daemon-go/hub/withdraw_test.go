package hub

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

func (s *inboxStack) itemFor(t *testing.T, cid string) *state.InboxItem {
	t.Helper()
	items, err := s.store.ListInbox(context.Background(), state.InboxFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for i := range items {
		if items[i].CorrelationID == cid && items[i].Direction == state.InboxIn {
			return &items[i]
		}
	}
	t.Fatalf("no inbox item for %s", cid)
	return nil
}

func ackAs(t *testing.T, s *inboxStack, from, id, message string) *http.Response {
	t.Helper()
	body := map[string]any{"correlation_id": id, "from_peer": from}
	if message != "" {
		body["message"] = message
	}
	return postJSON(t, s.srv.URL+"/ack", body)
}

// The asker acks its own ask to the human: the ask is withdrawn on its
// authority (a thread to the human is protected from the wire's cancel, never
// from its own asker). The human's item reads withdrawn, read and out of
// needs_reply on every surface; nothing is pushed back to the asker, and the
// human gets no separate "stop work" notice.
func TestAskerAcksItsOwnAskToWithdrawIt(t *testing.T) {
	s := newInboxStack(t)
	refs := []string{"700"}
	surface := s.connect(t, map[string]any{"display_name": "telegram", "circle": "default", "backend": "claude-code",
		"role": "service", "path": "/telegram", "capabilities": []string{proto.CapInboxSurface}},
		func(map[string]any, int) map[string]any {
			return map[string]any{"status": "pushed", "surface_ref": refs[0], "surface_refs": refs}
		})
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	cid := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "build it?"}))["correlation_id"].(string)
	s.waitStage(t, cid, "surface_pushed")

	got := decodeBody(t, ackAs(t, s, string(alpha.id), cid, "found it myself"))
	if got["ok"] != true || got["closed"] != "withdrawn" {
		t.Fatalf("ack = %+v", got)
	}
	if ask, _ := s.asks.Get(cid); !ask.Closed || ask.CloseReason != "cancelled" {
		t.Fatalf("ask = %+v", ask)
	}
	item := s.itemFor(t, cid)
	if item.Resolution != "withdrawn" || item.ResolvedBy != string(alpha.id) || item.ResolutionReason != "found it myself" || item.ReadAt == "" || item.ReadSurface != "sender" {
		t.Fatalf("item = %+v", item)
	}
	view := decodeBody(t, httpGet(t, s.srv.URL+"/inbox/"+item.ID))
	if view["resolution"] != "withdrawn" || view["read"] != true || view["answerable"] != false || view["resolved_by_name"] != "alpha-claude-code" {
		t.Fatalf("item view = %+v", view)
	}
	if open := decodeBody(t, httpGet(t, s.srv.URL+"/inbox?needs_reply=1")); len(anyList(open["items"])) != 0 {
		t.Fatalf("needs_reply still lists it: %+v", open)
	}
	if unread := decodeBody(t, httpGet(t, s.srv.URL+"/inbox?unread=1")); len(anyList(unread["items"])) != 0 {
		t.Fatalf("unread still lists it: %+v", unread)
	}
	if items, _ := s.store.ListInbox(context.Background(), state.InboxFilter{}); len(items) != 1 {
		t.Fatalf("the human got more than the withdrawn item: %+v", items)
	}
	frame := surface.waitFrame(func(f map[string]any) bool { return f["type"] == "inbox_resolved" })
	if frame["item_id"] != item.ID || frame["resolution"] != "withdrawn" || frame["by"] != "@alpha-claude-code" || len(anyList(frame["refs"])) != 1 {
		t.Fatalf("surface frame = %+v", frame)
	}
	alpha.mu.Lock()
	defer alpha.mu.Unlock()
	for _, f := range alpha.frames {
		if text, _ := f["text"].(string); strings.Contains(text, "cancelled") {
			t.Fatalf("the asker got its own withdrawal pushed back: %+v", f)
		}
	}
}

// The asker withdraws an ask another agent holds: the holder is told to stop,
// the asker is not told what it just did.
func TestAskerWithdrawsAnAskAnAgentHolds(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)
	cid := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": string(beta.id), "text": "look at this"}))["correlation_id"].(string)
	beta.waitFrame(func(f map[string]any) bool { return f["correlation_id"] == cid })

	if got := decodeBody(t, ackAs(t, s, string(alpha.id), cid, "")); got["closed"] != "withdrawn" {
		t.Fatalf("ack = %+v", got)
	}
	beta.waitFrame(func(f map[string]any) bool {
		text, _ := f["text"].(string)
		return strings.Contains(text, "cancelled by @alpha-claude-code") && strings.Contains(text, "Stop work")
	})
	if beta2 := decodeBody(t, ackAs(t, s, string(beta.id), cid, "")); beta2["ok"] != true {
		t.Fatalf("the holder's bare re-ack of a closed ask = %+v", beta2)
	}
}

// A notice to the human is resolved by its sender's ack of the delivery id
// notify_peer returned; acking it again is a conflict. An ask's inbox item
// id withdraws the ask.
func TestSenderAcksItsNoticeAndItsAskItem(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	sent := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "CI is red"}))

	if got := decodeBody(t, ackAs(t, s, string(alpha.id), sent["delivery_id"].(string), "")); got["closed"] != "resolved" {
		t.Fatalf("ack = %+v", got)
	}
	item, _ := s.store.InboxItem(context.Background(), sent["inbox_item_id"].(string))
	if item.Resolution != "resolved" || item.ReadAt == "" {
		t.Fatalf("item = %+v", item)
	}
	if resp := ackAs(t, s, string(alpha.id), item.ID, ""); resp.StatusCode != http.StatusConflict {
		t.Fatalf("second ack = %d, want 409", resp.StatusCode)
	}

	cid := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "q"}))["correlation_id"].(string)
	askItem := s.itemFor(t, cid)
	if got := decodeBody(t, ackAs(t, s, string(alpha.id), askItem.ID, "")); got["closed"] != "withdrawn" {
		t.Fatalf("ack by item id = %+v", got)
	}
	if ask, _ := s.asks.Get(cid); !ask.Closed {
		t.Fatal("acking the ask's item did not withdraw the ask")
	}
}

// An operator or orchestrator cancel of an ask the human holds marks the
// human's item withdrawn instead of sending them a notice.
func TestCancelOfAHumanAskMarksTheItem(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	cid := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "q"}))["correlation_id"].(string)
	result, err := s.h.cancelAsk(context.Background(), operator, cid, "stale")
	if err != nil {
		t.Fatal(err)
	}
	if result.Notified["@prass"] != "inbox_withdrawn" {
		t.Fatalf("notified = %+v", result.Notified)
	}
	item := s.itemFor(t, cid)
	if item.Resolution != "withdrawn" || item.ResolvedBy != "operator" || item.ResolutionReason != "stale" {
		t.Fatalf("item = %+v", item)
	}
	if items, _ := s.store.ListInbox(context.Background(), state.InboxFilter{}); len(items) != 1 {
		t.Fatalf("the human got a notice as well: %+v", items)
	}
}

// Only the sender closes its own notice: another peer's ack of it (by
// delivery or item id) is a 403, and leaves it open. An id naming nothing is a
// 404. (Who may ack an ask is unchanged.)
func TestOnlyTheSenderClosesItsOwn(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)
	note := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "fyi"}))

	for _, id := range []string{note["delivery_id"].(string), note["inbox_item_id"].(string)} {
		if resp := ackAs(t, s, string(beta.id), id, ""); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("beta acking %s = %d, want 403", id, resp.StatusCode)
		}
	}
	if resp := ackAs(t, s, string(alpha.id), "notif-delivery-00000000", ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown id = %d, want 404", resp.StatusCode)
	}
	if item, _ := s.store.InboxItem(context.Background(), note["inbox_item_id"].(string)); item.Resolution != "" {
		t.Fatalf("a refused ack resolved the notice: %+v", item)
	}
}

// An asker acking an ask that was already answered withdraws nothing: a bare
// ack is the old idempotent ok (no "closed"), one with a message is a 410.
// Attachments on a sender's close are refused.
func TestAskerAckOfAnAnsweredAskWithdrawsNothing(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)
	cid := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": string(beta.id), "text": "q"}))["correlation_id"].(string)
	beta.waitFrame(func(f map[string]any) bool { return f["correlation_id"] == cid })
	if got := decodeBody(t, ackAs(t, s, string(beta.id), cid, "42")); got["ok"] != true {
		t.Fatalf("beta's answer = %+v", got)
	}

	got := decodeBody(t, ackAs(t, s, string(alpha.id), cid, ""))
	if got["ok"] != true || got["closed"] != nil {
		t.Fatalf("asker's bare ack of an answered ask = %+v, want plain ok", got)
	}
	if resp := ackAs(t, s, string(alpha.id), cid, "thanks"); resp.StatusCode != http.StatusGone {
		t.Fatalf("asker's ack with a message of an answered ask = %d, want 410", resp.StatusCode)
	}

	open := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "q2"}))["correlation_id"].(string)
	resp := postJSON(t, s.srv.URL+"/ack", map[string]any{"correlation_id": open, "from_peer": string(alpha.id),
		"attachments": []map[string]any{{"path": "/tmp/x"}}})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("close with attachments = %d, want 422", resp.StatusCode)
	}
	if ask, _ := s.asks.Get(open); ask.Closed {
		t.Fatal("a refused close closed the ask")
	}
}

// The sender's reply with withdraw=true on what it sent withdraws it (#1036),
// as its ack did (#732): with legacy ack gone (#1039), it is how a sender
// keeps the human's inbox honest. Its message is the reason.
func TestSenderReplyWithdrawsWhatItSent(t *testing.T) {
	s := newMailStack(t)
	alpha, beta := s.agent(t, "alpha"), s.agent(t, "beta")
	from := string(alpha.id)
	reply := func(id, message string, want int) map[string]any {
		t.Helper()
		body := map[string]any{"from_peer": from, "message_id": id, "withdraw": true}
		if message != "" {
			body["message"] = message
		}
		return s.mail(t, "reply", want, body)
	}

	// A send to the human that expects a reply, withdrawn by the id send
	// named it by (the human's item).
	asked := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": from, "to": "human", "message": "build it?", "expect_reply": true})
	cid, _ := asked["thread_id"].(string)
	msgID, _ := firstRecipient(t, asked)["inbox_item"].(string)
	if cid == "" || msgID == "" {
		t.Fatalf("send = %+v", asked)
	}
	if got := reply(msgID, "found it myself", http.StatusOK); got["outcome"] != "withdrawn" {
		t.Fatalf("reply on its own question = %+v", got)
	}
	if ask, _ := s.asks.Get(cid); !ask.Closed || ask.CloseReason != "cancelled" {
		t.Fatalf("ask = %+v", ask)
	}
	item := s.itemFor(t, cid)
	if item.Resolution != "withdrawn" || item.ResolvedBy != from || item.ResolutionReason != "found it myself" || item.ReadAt == "" {
		t.Fatalf("the human's item = %+v", item)
	}
	if open := decodeBody(t, httpGet(t, s.srv.URL+"/inbox?needs_reply=1")); len(anyList(open["items"])) != 0 {
		t.Fatalf("needs_reply still lists it: %+v", open)
	}
	// Nothing is left open on it: a second reply is refused, not sent.
	reply(cid, "again", http.StatusUnprocessableEntity)

	// Mail to the human, resolved by its sender; twice is a conflict.
	note := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": from, "to": "human", "message": "CI is red"})
	noteID, _ := firstRecipient(t, note)["inbox_item"].(string)
	if got := reply(noteID, "", http.StatusOK); got["outcome"] != "resolved" {
		t.Fatalf("reply on its own notice = %+v", got)
	}
	reply(noteID, "", http.StatusConflict)

	// A question another agent holds, withdrawn by its thread id: the
	// holder is told to stop.
	held := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": from, "to": string(beta.id), "message": "look at this", "expect_reply": true})
	thread, _ := held["thread_id"].(string)
	beta.waitFrame(func(f map[string]any) bool { return f["correlation_id"] == thread })
	if got := reply(thread, "", http.StatusOK); got["outcome"] != "withdrawn" {
		t.Fatalf("reply on its own thread = %+v", got)
	}
	beta.waitFrame(func(f map[string]any) bool {
		text, _ := f["text"].(string)
		return strings.Contains(text, "cancelled by @alpha") && strings.Contains(text, "Stop work")
	})

	// The same by the message id send printed for it.
	again := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": from, "to": string(beta.id), "message": "and this", "expect_reply": true})
	againID, _ := firstRecipient(t, again)["message_id"].(string)
	if !strings.HasPrefix(againID, "msg-") {
		t.Fatalf("send = %+v", again)
	}
	if got := reply(againID, "", http.StatusOK); got["outcome"] != "withdrawn" {
		t.Fatalf("reply on its own message = %+v", got)
	}
	if ask, _ := s.asks.Get(again["thread_id"].(string)); !ask.Closed {
		t.Fatal("the reply by message id left the question open")
	}

	// Plain mail to an agent leaves nothing to withdraw.
	mail := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": from, "to": string(beta.id), "message": "fyi"})
	reply(firstRecipient(t, mail)["message_id"].(string), "", http.StatusConflict)

	// Another's mail is not the caller's to withdraw: beta's withdraw is
	// refused, and its plain reply is an ordinary reply.
	s.mail(t, "reply", http.StatusUnprocessableEntity, map[string]any{"from_peer": string(beta.id), "message_id": firstRecipient(t, mail)["message_id"], "message": "x", "withdraw": true})
	got := s.mail(t, "reply", http.StatusOK, map[string]any{"from_peer": string(beta.id), "message_id": firstRecipient(t, mail)["message_id"], "message": "thanks"})
	if got["outcome"] != "sent" {
		t.Fatalf("the recipient's reply = %+v", got)
	}
}

// The sender's plain reply on what it sent never withdraws it (#1052): it
// adds to the thread, the holder and the human's thread get the follow-up,
// and the question stays open and needing them.
func TestSenderPlainReplyNeverWithdraws(t *testing.T) {
	s := newMailStack(t)
	alpha, beta := s.agent(t, "alpha"), s.agent(t, "beta")
	from := string(alpha.id)
	ctx := context.Background()

	// To the human, by every id send gave.
	asked := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": from, "to": "human", "message": "build it?", "expect_reply": true})
	cid := asked["thread_id"].(string)
	for _, id := range []string{cid, firstRecipient(t, asked)["inbox_item"].(string)} {
		got := s.mail(t, "reply", http.StatusOK, map[string]any{"from_peer": from, "message_id": id, "message": "also, the file is X"})
		if got["outcome"] != "added" || got["thread_id"] != cid {
			t.Fatalf("plain own reply by %s = %+v", id, got)
		}
	}
	if ask, _ := s.asks.Get(cid); ask.Closed {
		t.Fatalf("a plain reply closed the question: %+v", ask)
	}
	if item := s.itemFor(t, cid); item.Resolution != "" || item.ReadAt != "" {
		t.Fatalf("a plain reply settled the human's item: %+v", item)
	}
	if open := decodeBody(t, httpGet(t, s.srv.URL+"/inbox?needs_reply=1")); len(anyList(open["items"])) != 1 {
		t.Fatalf("the question no longer needs the human: %+v", open)
	}
	items, _ := s.store.ListInbox(ctx, state.InboxFilter{})
	followUps := 0
	for _, it := range items {
		if it.Text == "also, the file is X" && it.InReplyTo == cid {
			followUps++
		}
	}
	if followUps != 2 {
		t.Fatalf("the human has no follow-up on the thread: %+v", items)
	}

	// Mail to the human (no thread): the follow-up threads under it, and
	// it is not resolved.
	note := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": from, "to": "human", "message": "CI is red"})
	noteItem := firstRecipient(t, note)["inbox_item"].(string)
	if got := s.mail(t, "reply", http.StatusOK, map[string]any{"from_peer": from, "message_id": noteItem, "message": "it was flaky"}); got["outcome"] != "added" {
		t.Fatalf("plain own reply on mail to the human = %+v", got)
	}
	if item, _ := s.store.InboxItem(ctx, noteItem); item.Resolution != "" {
		t.Fatalf("a plain reply resolved the human's mail: %+v", item)
	}
	items, _ = s.store.ListInbox(ctx, state.InboxFilter{})
	threaded := false
	for _, it := range items {
		threaded = threaded || it.Text == "it was flaky" && it.InReplyTo == noteItem
	}
	if !threaded {
		t.Fatalf("the follow-up is not under the human's mail: %+v", items)
	}

	// To an agent: the holder gets the follow-up on the thread, and still
	// holds the question.
	held := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": from, "to": string(beta.id), "message": "look at this", "expect_reply": true})
	thread := held["thread_id"].(string)
	for _, id := range []string{thread, firstRecipient(t, held)["message_id"].(string)} {
		if got := s.mail(t, "reply", http.StatusOK, map[string]any{"from_peer": from, "message_id": id, "message": "also " + id}); got["outcome"] != "added" {
			t.Fatalf("plain own reply by %s = %+v", id, got)
		}
		beta.waitFrame(func(f map[string]any) bool { return strings.Contains(fmt.Sprint(f["text"]), "also "+id) })
	}
	if ask, _ := s.asks.Get(thread); ask.Closed || ask.ToPeerID != beta.id {
		t.Fatalf("a plain reply closed or moved the question: %+v", ask)
	}
	// A plain reply carries words; empty is refused, never a withdraw.
	s.mail(t, "reply", http.StatusUnprocessableEntity, map[string]any{"from_peer": from, "message_id": thread})
	if ask, _ := s.asks.Get(thread); ask.Closed {
		t.Fatal("an empty own reply withdrew the question")
	}
}
