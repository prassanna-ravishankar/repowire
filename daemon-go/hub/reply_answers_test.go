package hub

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// A human reply whose in_reply_to names the asker's note about its open ask,
// or the ask itself, answers that ask on every path (#734): the human's own
// /ask (the app's and dashboard's Reply), the inbox reply route (a Telegram
// swipe-reply), and Telegram's plain text right under the note.
func TestHumanReplyToAnAskersNoteAnswersTheAsk(t *testing.T) {
	s := newInboxStack(t)
	var refs atomic.Int64
	refs.Store(800)
	s.connect(t, map[string]any{"display_name": "telegram", "circle": "default", "backend": "claude-code",
		"role": "service", "path": "/telegram", "capabilities": []string{proto.CapInboxSurface}},
		func(map[string]any, int) map[string]any {
			ref := strconv.FormatInt(refs.Add(1), 10)
			return map[string]any{"status": "pushed", "surface_ref": ref, "surface_refs": []string{ref}}
		})
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	ask := func(text string) string {
		return decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": text}))["correlation_id"].(string)
	}
	note := func(cid string) map[string]any {
		return decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "answer it now", "in_reply_to": cid}))
	}
	closed := func(cid string) bool {
		got, _ := s.asks.Get(cid)
		return got.Closed
	}

	// 1. The human's /ask in reply to the note.
	a1 := ask("ship it?")
	n1 := note(a1)
	got := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": "prass", "to_peer": string(alpha.id), "text": "yes", "in_reply_to": n1["inbox_item_id"]}))
	if got["answered"] != "acked" || got["correlation_id"] != a1 || !closed(a1) {
		t.Fatalf("reply to the note = %+v", got)
	}
	if item := s.itemFor(t, a1); item.ReplyText != "yes" {
		t.Fatalf("answer not recorded: %+v", item)
	}

	// 2. The human's /ask in reply to the ask itself, by correlation id.
	a2 := ask("rename it?")
	got = decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": "prass", "to_peer": string(alpha.id), "text": "no", "in_reply_to": a2}))
	if got["answered"] != "acked" || !closed(a2) {
		t.Fatalf("reply to the ask = %+v", got)
	}

	// 3. The inbox reply route on the note (a swipe-reply).
	a3 := ask("merge it?")
	n3 := note(a3)
	got = decodeBody(t, postJSON(t, s.srv.URL+"/inbox/"+n3["inbox_item_id"].(string)+"/reply", map[string]any{"surface": "telegram", "text": "go"}))
	if got["action"] != "acked" || got["correlation_id"] != a3 || !closed(a3) {
		t.Fatalf("inbox reply on the note = %+v", got)
	}

	// 4. Telegram's plain text right under the note (answer_only).
	a4 := ask("deploy it?")
	note(a4)
	var noteRef string
	deadline := time.Now().Add(2 * time.Second)
	for noteRef == "" && time.Now().Before(deadline) {
		for r := refs.Load(); r > 800; r-- {
			if found, _ := s.store.InboxItemBySurfaceRef(context.Background(), "telegram", strconv.FormatInt(r, 10)); found != nil && found.Kind == "notify" && found.InReplyTo == a4 {
				noteRef = strconv.FormatInt(r, 10)
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if noteRef == "" {
		t.Fatal("the note was never pushed")
	}
	got = decodeBody(t, postJSON(t, s.srv.URL+"/inbox/reply", map[string]any{"surface": "telegram", "surface_ref": noteRef, "ref": "999", "text": "Answered", "answer_only": true}))
	if got["action"] != "acked" || got["correlation_id"] != a4 || !closed(a4) {
		t.Fatalf("plain text under the note = %+v", got)
	}
}

// A note that points at nothing open, or at another peer's ask, does not
// redirect: the reply is a new ask to its target, as before.
func TestReplyToANoteThatNamesNoOpenAskOfItsSenderIsANewAsk(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)
	alphaAsk := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "q"}))["correlation_id"].(string)
	betaNote := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(beta.id), "to_peer": "prass", "text": "about alpha's", "in_reply_to": alphaAsk}))
	plain := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "fyi"}))

	for _, ref := range []any{betaNote["inbox_item_id"], plain["inbox_item_id"]} {
		got := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": "prass", "to_peer": string(beta.id), "text": "ok", "in_reply_to": ref}))
		if got["answered"] != nil || got["correlation_id"] == alphaAsk {
			t.Fatalf("reply to %v answered an ask: %+v", ref, got)
		}
	}
	if ask, _ := s.asks.Get(alphaAsk); ask.Closed {
		t.Fatal("another peer's note answered alpha's ask")
	}
	if resp := postJSON(t, s.srv.URL+"/inbox/reply", map[string]any{"surface": "telegram", "surface_ref": "1", "text": "x", "answer_only": true}); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("answer_only on nothing = %d", resp.StatusCode)
	}
}

// The redirect needs the human and the ask's asker: a reply addressed to
// someone else, or a non-human sender naming the ask, goes down the normal
// path. The dashboard speaks for the human, and the answer keeps its
// attachments and records the dashboard as its surface.
func TestReplyRedirectNeedsTheHumanAndTheAsker(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)
	ask := func() string {
		return decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "q"}))["correlation_id"].(string)
	}
	isOpen := func(cid string) bool { got, _ := s.asks.Get(cid); return !got.Closed }

	a1 := ask()
	got := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": "prass", "to_peer": string(beta.id), "text": "for beta", "in_reply_to": a1}))
	if got["answered"] != nil || got["correlation_id"] == a1 || !isOpen(a1) {
		t.Fatalf("a reply addressed to beta answered alpha's ask: %+v", got)
	}
	got = decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(beta.id), "to_peer": string(alpha.id), "text": "me too", "in_reply_to": a1}))
	if got["answered"] != nil || !isOpen(a1) {
		t.Fatalf("an agent's ask naming the human's ask answered it: %+v", got)
	}

	s.openStream(t, "?surface=dashboard")
	s.dashboardLive(t, true)
	attachment := map[string]any{"path": "/tmp/shot.png", "filename": "shot.png"}
	got = decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": "dashboard", "to_peer": string(alpha.id), "text": "see this",
		"in_reply_to": a1, "attachments": []any{attachment}}))
	if got["answered"] != "acked" || got["correlation_id"] != a1 || isOpen(a1) {
		t.Fatalf("the dashboard's reply = %+v", got)
	}
	closed, _ := s.asks.Get(a1)
	if len(closed.ReplyAttachments) != 1 {
		t.Fatalf("the answer lost its attachment: %+v", closed.ReplyAttachments)
	}
	if item := s.itemFor(t, a1); item.ReplySurface != "dashboard" || item.ReplyText != "see this" {
		t.Fatalf("item = %+v", item)
	}
}

// #994: the human replies to an agent's answer to their own message (the
// "Great" under an ack-with-message). The answer's ask is the human's own
// and already closed, so nothing is answered; the reply is mail on that
// thread: a message linked to the answer, in the agent's conversation,
// opening no ask. It used to open a new ask (ask-815f61fb).
func TestHumanReplyToAnAnswerStaysOnItsThread(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	ctx := context.Background()

	cid, _ := humanAsk(t, s, string(alpha.id), "check the release notes")
	postJSON(t, s.srv.URL+"/ack", map[string]any{"correlation_id": cid, "from_peer": string(alpha.id), "message": "notes check out"}).Body.Close()
	var answer string
	for deadline := time.Now().Add(3 * time.Second); answer == "" && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		rows, err := s.store.InboxIndex(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.Direction == state.InboxIn && r.Kind == "answer" && r.CorrelationID == cid {
				answer = r.ID
			}
		}
	}
	if answer == "" {
		t.Fatal("the agent's answer was not filed")
	}
	open := s.asks.OpenCount()

	great := decodeBody(t, postJSON(t, s.srv.URL+"/conversation", map[string]any{"text": "Great", "in_reply_to": answer, "idempotency_key": "g1"}))
	if great["replied"] != true || great["correlation_id"] != nil || great["answered"] != nil || great["peer"] != string(alpha.id) {
		t.Fatalf("reply to the answer = %+v", great)
	}
	if got := s.asks.OpenCount(); got != open {
		t.Fatalf("the reply opened an ask: %d open, was %d", got, open)
	}
	f := alpha.waitFrame(func(f map[string]any) bool { return f["message_id"] == great["message_id"] })
	if f["type"] != "notify" || !strings.Contains(fmt.Sprint(f["text"]), "(replying to") || !strings.Contains(fmt.Sprint(f["text"]), "Great") {
		t.Fatalf("frame = %+v", f)
	}
	if msg := mustMessage(t, s.store, great["message_id"].(string)); msg.InReplyTo != answer {
		t.Fatalf("the reply does not link to the answer: %+v", msg)
	}
	// The human's own copy is what they wrote, without the agent's context line.
	if mine, err := s.store.InboxItem(ctx, great["id"].(string)); err != nil || mine == nil || mine.Text != "Great" || mine.InReplyTo != answer {
		t.Fatalf("the human's item = %+v %v", mine, err)
	}

	// The inbox route (a Telegram swipe-reply) does the same.
	thanks := decodeBody(t, postJSON(t, s.srv.URL+"/inbox/"+answer+"/reply", map[string]any{"surface": "telegram", "text": "thanks"}))
	if thanks["action"] != "replied" || thanks["correlation_id"] != nil || s.asks.OpenCount() != open {
		t.Fatalf("inbox reply to the answer = %+v", thanks)
	}
}

// #1129: when the human's send turns out to answer an open ask they hold
// (the new ask's own answers-check, which a reply to a closed item can reach
// when an ask became answerable meanwhile), humanAsk names that ask's item
// and says it answered, never an empty id with the answered ask's cid.
func TestHumanAskThatAnswersNamesTheAnsweredItem(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	cid := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "ship it?"}))["correlation_id"].(string)
	item := s.itemFor(t, cid)
	human, _ := s.h.humanPeer()
	resp, err := s.h.humanAsk(context.Background(), human, string(alpha.id), "yes", nil, cid, "telegram", "")
	if err != nil {
		t.Fatal(err)
	}
	if resp.Answered != "acked" || resp.CorrelationID != cid || resp.ID != item.ID || resp.Peer != string(alpha.id) {
		t.Fatalf("humanAsk = %+v, want answered %s as %s", resp, cid, item.ID)
	}
	if got, _ := s.asks.Get(cid); !got.Closed {
		t.Fatal("the ask is still open")
	}
}
