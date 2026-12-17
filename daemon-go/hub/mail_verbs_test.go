package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket/wsjson"

	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// mailStack is the inbox stack with the message store and the mail routes.
func newMailStack(t *testing.T) *inboxStack {
	t.Helper()
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	return s
}

// agent connects a Claude Code session in a pane: one whose Stop hook
// drains its durable queue.
func (s *inboxStack) agent(t *testing.T, name string) *wsClient {
	t.Helper()
	return s.runtime(t, name, "claude-code", "%"+name)
}

// runtime connects an agent of backend, in pane when one is given.
func (s *inboxStack) runtime(t *testing.T, name, backend, pane string) *wsClient {
	t.Helper()
	frame := map[string]any{"display_name": name, "circle": "1", "backend": backend, "role": "agent", "path": "/work/" + name}
	if pane != "" {
		// As a hook session does: registered with its pane (SessionStart),
		// then its ws-hook attaches by peer id.
		path := "/work/" + name
		id, display, err := s.h.reg.AllocateAndRegister(context.Background(), peer.AllocateParams{
			Circle: "1", Backend: proto.AgentType(backend), Path: &path, PaneID: &pane, Role: proto.RoleAgent})
		if err != nil {
			t.Fatal(err)
		}
		frame["peer_id"], frame["display_name"] = string(id), string(display)
	}
	return s.connect(t, frame, nil)
}

// mail posts a mail verb and returns its answer; want is the expected status.
func (s *inboxStack) mail(t *testing.T, verb string, want int, body map[string]any) map[string]any {
	t.Helper()
	resp := postJSON(t, s.srv.URL+"/"+verb, body)
	if resp.StatusCode != want {
		defer resp.Body.Close()
		var detail map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&detail)
		t.Fatalf("%s: status %d, want %d: %v", verb, resp.StatusCode, want, detail)
	}
	if want != http.StatusOK {
		resp.Body.Close()
		return nil
	}
	return decodeBody(t, resp)
}

func firstRecipient(t *testing.T, sent map[string]any) map[string]any {
	t.Helper()
	list := anyList(sent["recipients"])
	if len(list) == 0 {
		t.Fatalf("no recipients: %+v", sent)
	}
	return list[0].(map[string]any)
}

func (s *inboxStack) pendingInbound(t *testing.T, peer proto.PeerID) []any {
	t.Helper()
	return anyList(decodeBody(t, httpGet(t, s.srv.URL+"/asks/pending?peer_id="+url.QueryEscape(string(peer))))["asks"])
}

// Plain mail opens nothing; a reply goes to the sender with in_reply_to;
// there is nothing to wait on.
func TestSendIsMailAndReplyGoesToTheSender(t *testing.T) {
	s := newMailStack(t)
	alpha, beta := s.agent(t, "alpha"), s.agent(t, "beta")
	ctx := context.Background()

	sent := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": "beta-claude-code", "message": "the lexer is in"})
	got := firstRecipient(t, sent)
	mid, _ := got["message_id"].(string)
	if !strings.HasPrefix(mid, "msg-") || sent["thread_id"] != nil || s.asks.OpenCount() != 0 {
		t.Fatalf("send = %+v, open asks %d", sent, s.asks.OpenCount())
	}
	frame := beta.waitFrame(func(f map[string]any) bool { return f["message_id"] == mid })
	if frame["type"] != "notify" || strings.Contains(frame["text"].(string), "↳") {
		t.Fatalf("beta's frame = %+v", frame)
	}

	replied := s.mail(t, "reply", http.StatusOK, map[string]any{"from_peer": string(beta.id), "message_id": mid, "message": "thanks"})
	if replied["outcome"] != "sent" {
		t.Fatalf("reply = %+v", replied)
	}
	back := alpha.waitFrame(func(f map[string]any) bool {
		return f["type"] == "notify" && strings.Contains(f["text"].(string), "thanks")
	})
	rec, _ := s.h.messages.Get(ctx, back["message_id"].(string))
	if rec == nil || rec.InReplyTo != mid || rec.FromPeerID != string(beta.id) {
		t.Fatalf("alpha's record of the reply = %+v", rec)
	}
	// Its sender's reply adds to it (#1052); a withdraw finds nothing
	// waiting on plain mail (#1036).
	if got := s.mail(t, "reply", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "message_id": mid, "message": "me too"}); got["outcome"] != "added" {
		t.Fatalf("the sender's reply on its mail = %+v", got)
	}
	s.mail(t, "reply", http.StatusConflict, map[string]any{"from_peer": string(alpha.id), "message_id": mid, "message": "me too", "withdraw": true})
	s.mail(t, "wait", http.StatusUnprocessableEntity, map[string]any{"from_peer": string(alpha.id), "id": mid})
	s.mail(t, "reply", http.StatusConflict, map[string]any{"from_peer": string(beta.id), "message_id": mid, "option_id": "a"})

	// inbox(from=...) keeps one sender, by name or peer id.
	for _, from := range []string{"beta-claude-code", string(beta.id)} {
		list, err := s.h.listMessages(ctx, string(alpha.id), false, from, messagePage{})
		if err != nil || len(list.Messages) != 1 || list.Messages[0].From != "beta-claude-code" {
			t.Fatalf("alpha's mail from %s = %+v (%v)", from, list, err)
		}
	}
	if list, _ := s.h.listMessages(ctx, string(alpha.id), false, "gamma", messagePage{}); len(list.Messages) != 0 {
		t.Fatalf("mail from gamma = %+v", list.Messages)
	}
}

// expect_reply opens a thread: the recipient sees the reply hint naming its
// message (no Stop reminder: it is not a structured question), and the
// sender's wait returns the reply.
func TestSendExpectingAReplyWaitsForIt(t *testing.T) {
	s := newMailStack(t)
	alpha, beta := s.agent(t, "alpha"), s.agent(t, "beta")

	sent := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": "beta-claude-code", "message": "who owns the lexer?", "expect_reply": true})
	thread, _ := sent["thread_id"].(string)
	mid, _ := firstRecipient(t, sent)["message_id"].(string)
	if thread == "" || mid == "" {
		t.Fatalf("send = %+v", sent)
	}
	frame := beta.waitFrame(func(f map[string]any) bool { return f["message_id"] == mid })
	if text := frame["text"].(string); frame["type"] != "ask" || !strings.HasSuffix(text, proto.AskHint(mid, false)) {
		t.Fatalf("beta's frame = %+v", frame)
	}
	if pending := s.pendingInbound(t, beta.id); len(pending) != 0 {
		t.Fatalf("a plain ask is a Stop reminder: %+v", pending)
	}

	waited := make(chan map[string]any, 1)
	go func() {
		waited <- decodeBody(t, postJSON(t, s.srv.URL+"/wait", map[string]any{"from_peer": string(alpha.id), "id": mid, "timeout_seconds": 5}))
	}()
	if r := s.mail(t, "reply", http.StatusOK, map[string]any{"from_peer": string(beta.id), "message_id": mid, "message": "I do"}); r["outcome"] != "replied" || r["thread_id"] != thread {
		t.Fatalf("reply = %+v", r)
	}
	select {
	case got := <-waited:
		if got["status"] != "resolved" || got["reply"] != "I do" {
			t.Fatalf("wait = %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the wait never returned")
	}
	if ask, _ := s.asks.Get(thread); !ask.Closed {
		t.Fatal("the reply left the thread open")
	}
	// A deprecated bare ack keeps its meaning on another thread: it closes.
	again := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": "beta-claude-code", "message": "still there?", "expect_reply": true})
	if resp := ackAs(t, s, string(beta.id), again["thread_id"].(string), ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("bare ack = %d", resp.StatusCode)
	}
	if ask, _ := s.asks.Get(again["thread_id"].(string)); !ask.Closed {
		t.Fatal("a bare ack left the ask open")
	}
}

// A structured question stays a Stop reminder until answered, and reply
// with option_id answers it.
func TestReplyAnswersAQuestion(t *testing.T) {
	s := newMailStack(t)
	alpha, beta := s.agent(t, "alpha"), s.agent(t, "beta")
	question := map[string]any{"kind": "choice", "options": []map[string]any{{"id": "a", "title": "Rebase"}, {"id": "b", "title": "Merge"}}}
	sent := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": "beta-claude-code", "message": "which?", "question": question})
	thread := sent["thread_id"].(string)
	mid := firstRecipient(t, sent)["message_id"].(string)
	frame := beta.waitFrame(func(f map[string]any) bool { return f["message_id"] == mid })
	if !strings.HasSuffix(frame["text"].(string), proto.AskHint(mid, true)) {
		t.Fatalf("question frame = %+v", frame)
	}
	if pending := s.pendingInbound(t, beta.id); len(pending) != 1 || pending[0].(map[string]any)["correlation_id"] != thread {
		t.Fatalf("the question is not a reminder: %+v", pending)
	}
	if r := s.mail(t, "reply", http.StatusOK, map[string]any{"from_peer": string(beta.id), "message_id": mid, "option_id": "a"}); r["outcome"] != "answered" {
		t.Fatalf("reply = %+v", r)
	}
	if ask, _ := s.asks.Get(thread); !ask.Closed || ask.Answer == nil || ask.Answer.OptionID == nil || *ask.Answer.OptionID != "a" {
		t.Fatalf("answered ask = %+v", ask)
	}
	if pending := s.pendingInbound(t, beta.id); len(pending) != 0 {
		t.Fatalf("still reminded: %+v", pending)
	}
}

// A send to several peers expecting replies is one thread; wait returns once
// each has replied.
func TestSendToSeveralWaitsForEach(t *testing.T) {
	s := newMailStack(t)
	alpha, beta, gamma := s.agent(t, "alpha"), s.agent(t, "beta"), s.agent(t, "gamma")
	sent := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": []string{"beta-claude-code", "gamma-claude-code"}, "message": "ready?", "expect_reply": true})
	parent := sent["thread_id"].(string)
	if len(anyList(sent["recipients"])) != 2 {
		t.Fatalf("send = %+v", sent)
	}
	waited := make(chan map[string]any, 1)
	go func() {
		waited <- decodeBody(t, postJSON(t, s.srv.URL+"/wait", map[string]any{"from_peer": string(alpha.id), "id": parent, "timeout_seconds": 5}))
	}()
	for _, peer := range []*wsClient{beta, gamma} {
		frame := peer.waitFrame(ofType("ask"))
		s.mail(t, "reply", http.StatusOK, map[string]any{"from_peer": string(peer.id), "message_id": frame["message_id"], "message": "yes"})
	}
	select {
	case got := <-waited:
		if got["state"] != "complete" || got["rollup"].(map[string]any)["replied"] != float64(2) {
			t.Fatalf("wait = %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the wait never returned")
	}
	// Someone else cannot wait on it.
	s.mail(t, "wait", http.StatusForbidden, map[string]any{"from_peer": string(beta.id), "id": parent, "timeout_seconds": 0})
}

// forward hands an open thread on (the reply still reaches the asker) and
// sends other mail on, quoted.
func TestForward(t *testing.T) {
	s := newMailStack(t)
	alpha, beta, gamma := s.agent(t, "alpha"), s.agent(t, "beta"), s.agent(t, "gamma")

	sent := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": "beta-claude-code", "message": "review the parser?", "expect_reply": true})
	mid := firstRecipient(t, sent)["message_id"].(string)
	beta.waitFrame(func(f map[string]any) bool { return f["message_id"] == mid })
	fwd := s.mail(t, "forward", http.StatusOK, map[string]any{"from_peer": string(beta.id), "message_id": mid, "to": "gamma-claude-code", "note": "owns it"})
	if fwd["outcome"] != "delegated" {
		t.Fatalf("forward = %+v", fwd)
	}
	toGamma := gamma.waitFrame(ofType("ask"))
	s.mail(t, "reply", http.StatusOK, map[string]any{"from_peer": string(gamma.id), "message_id": toGamma["message_id"], "message": "looks fine"})
	alpha.waitFrame(func(f map[string]any) bool {
		text, _ := f["text"].(string)
		return strings.Contains(text, "looks fine")
	})

	note := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": "beta-claude-code", "message": "the build is green"})
	noteID := firstRecipient(t, note)["message_id"].(string)
	beta.waitFrame(func(f map[string]any) bool { return f["message_id"] == noteID })
	if r := s.mail(t, "forward", http.StatusOK, map[string]any{"from_peer": string(beta.id), "message_id": noteID, "to": "gamma-claude-code"}); r["outcome"] != "sent" {
		t.Fatalf("forward of mail = %+v", r)
	}
	gamma.waitFrame(func(f map[string]any) bool {
		text, _ := f["text"].(string)
		return f["type"] == "notify" && strings.HasPrefix(text, "[forwarded by @beta-claude-code, from @alpha-claude-code]\nthe build is green")
	})
}

// cc gets a copy naming the recipients; "*" is an announcement only.
func TestSendCcAndBroadcast(t *testing.T) {
	s := newMailStack(t)
	alpha, beta, gamma := s.agent(t, "alpha"), s.agent(t, "beta"), s.agent(t, "gamma")
	sent := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": "beta-claude-code", "cc": []string{"gamma-claude-code"}, "message": "merging now"})
	if len(anyList(sent["recipients"])) != 2 {
		t.Fatalf("send = %+v", sent)
	}
	gamma.waitFrame(func(f map[string]any) bool {
		text, _ := f["text"].(string)
		return strings.HasPrefix(text, "(cc; sent to @beta-claude-code)\nmerging now")
	})
	all := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": "*", "message": "freeze at 5"})
	if !strings.HasPrefix(all["broadcast"].(string), "sent=") {
		t.Fatalf("broadcast = %+v", all)
	}
	beta.waitFrame(func(f map[string]any) bool { return f["type"] == "broadcast" })
	s.mail(t, "send", http.StatusUnprocessableEntity, map[string]any{"from_peer": string(alpha.id), "to": "*", "message": "who?", "expect_reply": true})
}

// An agent's reply to the human's mail (which opened no thread) reaches the
// human threaded under their own message: in the conversation, and on the
// chat surface they wrote from, as an ask's reply is.
func TestReplyToTheHumansMailThreadsUnderIt(t *testing.T) {
	s := newMailStack(t)
	refs := []string{"900"}
	pushed := make(chan map[string]any, 4)
	s.connect(t, map[string]any{"display_name": "telegram", "circle": "default", "backend": "claude-code",
		"role": "service", "path": "/telegram", "capabilities": []string{proto.CapInboxSurface}},
		func(frame map[string]any, _ int) map[string]any {
			pushed <- frame
			return map[string]any{"status": "pushed", "surface_ref": refs[0], "surface_refs": refs}
		})
	alpha := s.agent(t, "alpha")

	sent := decodeBody(t, postJSON(t, s.srv.URL+"/conversation", map[string]any{"text": "ship it", "to": string(alpha.id), "idempotency_key": "tg1", "surface": "telegram", "ref": "555"}))
	itemID, mid := sent["id"].(string), sent["message_id"].(string)
	if sent["correlation_id"] != nil {
		t.Fatalf("the human's mail opened a thread: %+v", sent)
	}
	alpha.waitFrame(func(f map[string]any) bool { return f["message_id"] == mid })

	replied := s.mail(t, "reply", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "message_id": mid, "message": "shipped"})
	if replied["outcome"] != "sent" || replied["sent"].(map[string]any)["inbox_item"] == nil {
		t.Fatalf("reply = %+v", replied)
	}
	replyID := replied["sent"].(map[string]any)["inbox_item"].(string)
	item := s.conversationItem(t, string(alpha.id), replyID)
	if item["in_reply_to"] != itemID {
		t.Fatalf("the reply's in_reply_to = %v, want the human's item %s", item["in_reply_to"], itemID)
	}
	select {
	case frame := <-pushed:
		if frame["reply_to_ref"] != "555" {
			t.Fatalf("telegram push anchored at %v, want the human's message 555", frame["reply_to_ref"])
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the reply was never pushed to telegram")
	}
}

// An agent holding an open ask that sends its asker plain mail instead of a
// reply leaves the ask open; Stop does not remind it (not a question). When
// the agent is the asker and the human holds it, the human's needs-you
// count keeps it until they answer.
func TestPlainMailLeavesAnOpenAskOpen(t *testing.T) {
	s := newMailStack(t)
	alpha, beta := s.agent(t, "alpha"), s.agent(t, "beta")

	sent := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": "beta-claude-code", "message": "review?", "expect_reply": true})
	thread := sent["thread_id"].(string)
	s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(beta.id), "to": "alpha-claude-code", "message": "looking at it now"})
	if ask, _ := s.asks.Get(thread); ask.Closed {
		t.Fatal("plain mail closed the ask")
	}
	if pending := s.pendingInbound(t, beta.id); len(pending) != 0 {
		t.Fatalf("Stop reminds of a plain ask: %+v", pending)
	}

	// The human holds alpha's question: needs-you until they answer it.
	asked := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": "human", "message": "deploy to prod?", "expect_reply": true})
	humanThread := asked["thread_id"].(string)
	open := func() int {
		return len(anyList(s.conversation(t, "peer="+url.QueryEscape(string(alpha.id)))["open_asks"]))
	}
	if n := open(); n != 1 {
		t.Fatalf("needs-you = %d, want 1", n)
	}
	s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": "human", "message": "fyi: tests are green"})
	if n := open(); n != 1 {
		t.Fatalf("needs-you after plain mail = %d, want 1", n)
	}
	if ask, _ := s.asks.Get(humanThread); ask.Closed {
		t.Fatal("plain mail closed the question to the human")
	}
	if pending := s.pendingInbound(t, alpha.id); len(pending) != 0 {
		t.Fatalf("an agent is reminded of its own ask: %+v", pending)
	}
}

// A plain ask to a busy runtime waits in the queue, whatever the runtime,
// and is no reminder: a hook session takes it at Stop, and a runtime with no
// turn-end drain (OpenCode) gets it over its socket when it reports idle.
// Only a structured question is a reminder and counts as owed.
func TestBusyAskWaitsAndIsReplayedAtIdle(t *testing.T) {
	s := newMailStack(t)
	s.h.asks = s.asks
	ctx := context.Background()
	alpha := s.agent(t, "alpha")
	hooked, oc := s.agent(t, "beta"), s.runtime(t, "oc-opencode", "opencode", "")
	for _, id := range []proto.PeerID{hooked.id, oc.id} {
		if err := s.h.reg.UpdateStatus(ctx, id, proto.StatusBusy); err != nil {
			t.Fatal(err)
		}
	}
	var plain string
	for _, to := range []proto.PeerID{hooked.id, oc.id} {
		sent := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": string(to), "message": "review?", "expect_reply": true})
		if st := firstRecipient(t, sent)["state"]; st != "deferred" {
			t.Fatalf("send to busy %s = %+v", to, sent)
		}
		plain = firstRecipient(t, sent)["message_id"].(string)
		if queued, err := s.store.ListDeliveries(ctx, string(to), 10, time.Time{}); err != nil || len(queued) != 1 {
			t.Fatalf("%s's queue = %+v (%v)", to, queued, err)
		}
		if rows := s.pendingInbound(t, to); len(rows) != 0 {
			t.Fatalf("%s is reminded of a plain ask: %+v", to, rows)
		}
	}
	question := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": string(oc.id), "message": "which region?",
		"question": map[string]any{"kind": "choice", "options": []any{map[string]any{"id": "eu", "label": "EU"}}}})
	for id, want := range map[proto.PeerID]int{hooked.id: 0, oc.id: 1} {
		p, _ := s.h.reg.GetPeer(id)
		if owed, _ := s.h.owedInbound(ctx, p); len(owed) != want {
			t.Fatalf("%s owes %d, want %d", id, len(owed), want)
		}
	}
	if rows := s.pendingInbound(t, oc.id); len(rows) != 1 || rows[0].(map[string]any)["message_id"] != firstRecipient(t, question)["message_id"] {
		t.Fatalf("opencode's reminder = %+v", rows)
	}

	// OpenCode's turn ends: its status report replays the queue over its socket.
	if err := wsjson.Write(ctx, oc.conn, map[string]any{"type": "status", "status": "online", "turn_state": "idle"}); err != nil {
		t.Fatal(err)
	}
	oc.waitFrame(func(f map[string]any) bool { return f["message_id"] == plain })
	deadline := time.Now().Add(3 * time.Second)
	for {
		left, _ := s.store.ListDeliveries(ctx, string(oc.id), 10, time.Time{})
		if len(left) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("still queued after the replay: %+v", left)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// reply on one of the human's asks that became mail at upgrade reaches the
// human on its thread, by its correlation id or by the agent's message id,
// as the deprecated ack does.
func TestReplyToTheHumansOldAskReachesTheThread(t *testing.T) {
	s := newMailStack(t)
	ctx := context.Background()
	alpha := s.agent(t, "alpha")
	open, _ := humanAsk(t, s, string(alpha.id), "rebase please")
	frame := alpha.waitFrame(func(f map[string]any) bool { return f["correlation_id"] == open })
	if n, err := s.inbox.HumanSendsToMail(ctx); err != nil || n != 1 {
		t.Fatalf("became mail: %d, %v", n, err)
	}
	for i, id := range []string{open, frame["message_id"].(string)} {
		text := fmt.Sprintf("rebased %d", i)
		if got := s.mail(t, "reply", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "message_id": id, "message": text}); got["outcome"] != "replied" || got["thread_id"] != open {
			t.Fatalf("reply by %s = %+v", id, got)
		}
		deadline := time.Now().Add(3 * time.Second)
		for s.repliesOn(t, open) < i+1 {
			if time.Now().After(deadline) {
				t.Fatalf("reply by %s did not reach the human's thread", id)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

// repliesOn counts the agent messages the human has on thread cid.
func (s *inboxStack) repliesOn(t *testing.T, cid string) int {
	t.Helper()
	rows, err := s.store.InboxIndex(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range rows {
		if r.Direction == state.InboxIn && r.CorrelationID == cid && r.Kind != "ask" {
			n++
		}
	}
	return n
}

// Only the thread's people reply, forward or wait on it; only its
// recipient reads a message.
func TestMailVerbsRefuseOutsiders(t *testing.T) {
	s := newMailStack(t)
	ctx := context.Background()
	alpha, beta, gamma := s.agent(t, "alpha"), s.agent(t, "beta"), s.agent(t, "gamma")
	sent := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": "beta-claude-code", "message": "review?", "expect_reply": true})
	thread, mid := sent["thread_id"].(string), firstRecipient(t, sent)["message_id"].(string)

	s.mail(t, "reply", http.StatusForbidden, map[string]any{"from_peer": string(gamma.id), "message_id": thread, "message": "me!"})
	s.mail(t, "reply", http.StatusNotFound, map[string]any{"from_peer": string(gamma.id), "message_id": mid, "message": "me!"})
	s.mail(t, "forward", http.StatusForbidden, map[string]any{"from_peer": string(gamma.id), "message_id": thread, "to": "alpha-claude-code"})
	s.mail(t, "forward", http.StatusNotFound, map[string]any{"from_peer": string(gamma.id), "message_id": mid, "to": "alpha-claude-code"})
	s.mail(t, "wait", http.StatusForbidden, map[string]any{"from_peer": string(gamma.id), "id": thread, "timeout_seconds": 1})
	s.mail(t, "wait", http.StatusNotFound, map[string]any{"from_peer": string(gamma.id), "id": mid, "timeout_seconds": 1})
	if _, err := s.h.readMessage(ctx, mid, gamma.id, true); err == nil {
		t.Fatal("gamma read beta's message")
	}
	// The asker is in the thread, but the ask is beta's to forward.
	resp := postJSON(t, s.srv.URL+"/forward", map[string]any{"from_peer": string(alpha.id), "message_id": thread, "to": "gamma-claude-code"})
	defer resp.Body.Close()
	var detail map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&detail)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(fmt.Sprint(detail), "not yours") {
		t.Fatalf("asker forwards: %d %v", resp.StatusCode, detail)
	}
	if ask, _ := s.asks.Get(thread); ask.Closed || ask.ToPeerID != beta.id {
		t.Fatalf("the ask moved: %+v", ask)
	}
	// The asker's reply with withdraw=true withdraws its own thread (#1036).
	if got := s.mail(t, "reply", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "message_id": thread, "message": "not needed", "withdraw": true}); got["outcome"] != "withdrawn" {
		t.Fatalf("the asker's reply = %+v", got)
	}
}

// A peer named twice (directly, through a circle, on cc) gets one copy; a
// circle: entry scopes only its own members.
func TestSendDeduplicatesRecipients(t *testing.T) {
	s := newMailStack(t)
	alpha, beta, gamma := s.agent(t, "alpha"), s.agent(t, "beta"), s.agent(t, "gamma")
	sent := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id),
		"to": []string{"beta-claude-code", "circle:1", string(beta.id)}, "cc": []string{"gamma-claude-code", "beta-claude-code"}, "message": "standup"})
	got := map[string]int{}
	for _, r := range anyList(sent["recipients"]) {
		got[fmt.Sprint(r.(map[string]any)["to"])]++
	}
	if len(got) != 2 || got["beta-claude-code"] != 1 || got[string(gamma.id)] != 1 {
		t.Fatalf("recipients = %v", got)
	}
	_ = gamma
}

// Copies are linked: a cc of a send that opened a thread names it and links
// to its message; a forwarded copy links to the message it forwards and
// claims no thread.
func TestCopiesCarryTheirLink(t *testing.T) {
	s := newMailStack(t)
	ctx := context.Background()
	alpha, beta, gamma := s.agent(t, "alpha"), s.agent(t, "beta"), s.agent(t, "gamma")
	sent := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": "beta-claude-code", "cc": []string{"gamma-claude-code"}, "message": "review?", "expect_reply": true})
	thread, mid := sent["thread_id"].(string), firstRecipient(t, sent)["message_id"].(string)
	cc := anyList(sent["recipients"])[1].(map[string]any)
	copyMsg, _ := s.h.messages.Get(ctx, cc["message_id"].(string))
	if copyMsg == nil || copyMsg.InReplyTo != mid || !strings.Contains(copyMsg.Text, "thread "+thread) {
		t.Fatalf("cc copy = %+v", copyMsg)
	}

	note := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": "beta-claude-code", "message": "fyi"})
	noteID := firstRecipient(t, note)["message_id"].(string)
	fwd := s.mail(t, "forward", http.StatusOK, map[string]any{"from_peer": string(beta.id), "message_id": noteID, "to": "gamma-claude-code"})
	sentFwd, _ := fwd["sent"].(map[string]any)
	rec, _ := s.h.messages.Get(ctx, fmt.Sprint(sentFwd["message_id"]))
	if fwd["outcome"] != "sent" || fwd["thread_id"] != nil || rec == nil || rec.InReplyTo != noteID {
		t.Fatalf("forward = %+v, gamma's record = %+v", fwd, rec)
	}
	_ = gamma
}

// A name that matches peers in several circles is refused, not guessed at,
// for a sender with no circle to scope it: it could be a second copy to a
// peer already named. (In a circle, the name resolves to one peer, and the
// send delivers to that one.)
func TestSendRefusesAnAmbiguousName(t *testing.T) {
	s := newMailStack(t)
	ctx := context.Background()
	var twins []proto.PeerID
	for _, c := range []string{"1", "2"} {
		w := s.connect(t, map[string]any{"display_name": "twin", "circle": c, "backend": "opencode", "role": "agent", "path": "/work/twin"}, nil)
		if _, ok := s.h.reg.ApplyNativeName(ctx, w.id, "lexer"); !ok {
			t.Fatal("rename")
		}
		twins = append(twins, w.id)
	}
	for _, body := range []map[string]any{
		{"to": []string{string(twins[0]), "lexer"}},
		{"to": string(twins[0]), "cc": []string{"lexer"}},
	} {
		body["from_peer"], body["message"] = "repowire-cli", "hi"
		resp := postJSON(t, s.srv.URL+"/send", body)
		var detail map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&detail)
		resp.Body.Close()
		if resp.StatusCode != http.StatusConflict || !strings.Contains(fmt.Sprint(detail), "ambiguous") {
			t.Fatalf("send %v: %d %v", body, resp.StatusCode, detail)
		}
	}
}

// The Stop drain and the socket replay share the peer's queue lock: the
// drain cannot hand out rows a replay is listing and writing.
func TestStopDrainWaitsForTheReplay(t *testing.T) {
	s := newMailStack(t)
	ctx := context.Background()
	alpha, beta := s.agent(t, "alpha"), s.agent(t, "beta")
	if err := s.h.reg.UpdateStatus(ctx, beta.id, proto.StatusBusy); err != nil {
		t.Fatal(err)
	}
	s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": string(beta.id), "message": "later"})

	unlock := s.h.lockQueue(beta.id) // a replay in progress
	drained := make(chan int, 1)
	go func() {
		rows, _ := s.h.drainReadable(ctx, beta.id, 10)
		drained <- len(rows)
	}()
	select {
	case n := <-drained:
		t.Fatalf("the drain ran during a replay (%d rows)", n)
	case <-time.After(200 * time.Millisecond):
	}
	unlock()
	if n := <-drained; n != 1 {
		t.Fatalf("drained %d rows after the replay, want 1", n)
	}
}

// A turn-ending report replays the queue before the peer reads idle, so a
// live send after the flip cannot overtake older queued mail.
func TestIdleReportReplaysBeforeTheFlip(t *testing.T) {
	s := newMailStack(t)
	ctx := context.Background()
	alpha, oc := s.agent(t, "alpha"), s.runtime(t, "oc-opencode", "opencode", "")
	if err := s.h.reg.UpdateStatus(ctx, oc.id, proto.StatusBusy); err != nil {
		t.Fatal(err)
	}
	sent := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": string(oc.id), "message": "older"})
	older := firstRecipient(t, sent)["message_id"]

	online, idle := proto.StatusOnline, proto.TurnIdle
	queuedAtFlip := -1
	s.h.reportStatus(ctx, oc.id, &online, &idle, func(ctx context.Context, id proto.PeerID, st *proto.PeerStatus, ts *proto.TurnState) error {
		left, _ := s.store.ListDeliveries(ctx, string(id), 10, time.Time{})
		queuedAtFlip = len(left)
		return s.h.reg.ReportStatus(ctx, id, st, ts)
	})
	if queuedAtFlip != 0 {
		t.Fatalf("%d row(s) still queued when the peer turned idle", queuedAtFlip)
	}
	oc.waitFrame(func(f map[string]any) bool { return f["message_id"] == older })
}

// A replayed frame is read only once its runtime takes it (#1045): a refused
// one stays unread in the peer's inbox, and one from a client that never acks
// counts as read once the wait for its receipt runs out, as a live send does.
func TestReplayedMailIsReadOnlyWhenTaken(t *testing.T) {
	s := newMailStack(t)
	s.h.replayAckTimeout = 300 * time.Millisecond
	ctx := context.Background()
	alpha := s.agent(t, "alpha")
	oc := s.runtime(t, "oc-opencode", "opencode", "")
	oc.mu.Lock()
	oc.ack = func(map[string]any) string { return "" } // this test acks by hand
	oc.mu.Unlock()
	if err := s.h.reg.UpdateStatus(ctx, oc.id, proto.StatusBusy); err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, body := range []string{"refused", "taken", "unacked"} {
		sent := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": string(oc.id), "message": body})
		ids[body] = firstRecipient(t, sent)["message_id"].(string)
	}

	if err := wsjson.Write(ctx, oc.conn, map[string]any{"type": "status", "status": "online", "turn_state": "idle"}); err != nil {
		t.Fatal(err)
	}
	for body, status := range map[string]string{"refused": "failed", "taken": "accepted"} {
		f := oc.waitFrame(func(f map[string]any) bool { return f["message_id"] == ids[body] })
		ack := map[string]any{"type": "delivery_ack", "delivery_id": f["delivery_id"], "message_type": f["type"], "status": status, "detail": "prompt refused"}
		if err := wsjson.Write(ctx, oc.conn, ack); err != nil {
			t.Fatal(err)
		}
	}
	oc.waitFrame(func(f map[string]any) bool { return f["message_id"] == ids["unacked"] })

	read := func(body string) bool {
		rec, _ := s.h.messages.Get(ctx, ids[body])
		return rec != nil && rec.ReadAt != ""
	}
	deadline := time.Now().Add(3 * time.Second)
	for !(read("taken") && read("unacked")) {
		if time.Now().After(deadline) {
			t.Fatalf("taken read=%v, unacked read=%v", read("taken"), read("unacked"))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if read("refused") {
		t.Fatal("a refused replay must stay unread")
	}
	if left, _ := s.store.ListDeliveries(ctx, string(oc.id), 10, time.Time{}); len(left) != 0 {
		t.Fatalf("replayed rows stay queued: %+v", left)
	}
}

// Each edge reads a decorated address ("@name", as message headers write it)
// once, and hands the inner operation a clean name: send (an ask and mail),
// /ask, the delegate route, and forward (an ask and mail) all reach the peer
// it names (#1468).
func TestEveryEdgeReadsADecoratedAddress(t *testing.T) {
	s := newMailStack(t)
	alpha, beta, gamma := s.agent(t, "alpha"), s.agent(t, "beta"), s.agent(t, "gamma")

	asked := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": "@beta-claude-code", "message": "send ask", "expect_reply": true})
	askMID := firstRecipient(t, asked)["message_id"].(string)
	beta.waitFrame(func(f map[string]any) bool { return f["message_id"] == askMID })
	if fwd := s.mail(t, "forward", http.StatusOK, map[string]any{"from_peer": string(beta.id), "message_id": askMID, "to": "@gamma-claude-code"}); fwd["outcome"] != "delegated" {
		t.Fatalf("forward of an ask = %+v", fwd)
	}
	gamma.waitFrame(func(f map[string]any) bool {
		return f["type"] == "ask" && strings.Contains(fmt.Sprint(f["text"]), "send ask")
	})

	note := s.mail(t, "send", http.StatusOK, map[string]any{"from_peer": string(alpha.id), "to": "@beta-claude-code", "message": "send mail"})
	noteMID := firstRecipient(t, note)["message_id"].(string)
	beta.waitFrame(func(f map[string]any) bool { return f["message_id"] == noteMID })
	if fwd := s.mail(t, "forward", http.StatusOK, map[string]any{"from_peer": string(beta.id), "message_id": noteMID, "to": "@gamma-claude-code"}); fwd["outcome"] != "sent" {
		t.Fatalf("forward of mail = %+v", fwd)
	}
	gamma.waitFrame(func(f map[string]any) bool {
		return f["type"] == "notify" && strings.Contains(fmt.Sprint(f["text"]), "send mail")
	})

	opened := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "@beta-claude-code", "text": "route ask"}))
	cid, _ := opened["correlation_id"].(string)
	if cid == "" {
		t.Fatalf("/ask = %+v", opened)
	}
	beta.waitFrame(func(f map[string]any) bool { return f["correlation_id"] == cid })
	resp := postJSON(t, s.srv.URL+"/asks/"+cid+"/delegate", map[string]any{"from_peer": string(beta.id), "to_peer": "@gamma-claude-code"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delegate = %d %+v", resp.StatusCode, decodeBody(t, resp))
	}
	resp.Body.Close()
	gamma.waitFrame(func(f map[string]any) bool { return f["correlation_id"] == cid })
}

// A reply reaches a sender who named itself "@name" on /notify: the sender
// recorded with no peer id is read where the reply addresses it (#1468).
func TestAReplyReachesASenderThatNamedItselfDecorated(t *testing.T) {
	s := newMailStack(t)
	alpha, beta := s.agent(t, "alpha"), s.agent(t, "beta")
	sent := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": "@alpha-claude-code", "to_peer": "beta-claude-code", "text": "ping"}))
	frame := beta.waitFrame(func(f map[string]any) bool {
		return f["type"] == "notify" && strings.Contains(fmt.Sprint(f["text"]), "ping")
	})
	mid, _ := frame["message_id"].(string)
	if mid == "" {
		t.Fatalf("notify = %+v, frame %+v", sent, frame)
	}
	s.mail(t, "reply", http.StatusOK, map[string]any{"from_peer": string(beta.id), "message_id": mid, "message": "pong"})
	alpha.waitFrame(func(f map[string]any) bool { return strings.Contains(fmt.Sprint(f["text"]), "pong") })
}
