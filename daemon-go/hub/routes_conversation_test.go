package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

func (s *inboxStack) conversation(t *testing.T, query string) map[string]any {
	t.Helper()
	return decodeBody(t, httpGet(t, s.srv.URL+"/conversation?"+query))
}

func itemIDs(body map[string]any) []string {
	var ids []string
	for _, raw := range anyList(body["items"]) {
		ids = append(ids, raw.(map[string]any)["id"].(string))
	}
	return ids
}

// One conversation at Direct, oldest first, with a delegate's answer placed
// where the human asked; every agent's with peer=*; paging and around.
func TestConversationDirect(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)

	// Spaced a few milliseconds apart: same-millisecond items order by id.
	a1 := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "first"}))
	time.Sleep(3 * time.Millisecond)
	ask := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "ship it?"}))
	time.Sleep(3 * time.Millisecond)
	decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(beta.id), "to_peer": "prass", "text": "beta's own"}))

	body := s.conversation(t, "peer="+string(alpha.id))
	ids := itemIDs(body)
	// Items made in the same millisecond order by id, so check membership.
	if len(ids) != 2 || (ids[0] != a1["inbox_item_id"] && ids[1] != a1["inbox_item_id"]) {
		t.Fatalf("alpha's conversation = %v", ids)
	}
	var last map[string]any
	for _, raw := range anyList(body["items"]) {
		if it := raw.(map[string]any); it["kind"] == "ask" {
			last = it
		}
	}
	if last["kind"] != "ask" || last["state"] != "open" || last["peer"] != string(alpha.id) || last["correlation_id"] != ask["correlation_id"] {
		t.Fatalf("the ask = %+v", last)
	}
	if open := anyList(body["open_asks"]); len(open) != 1 {
		t.Fatalf("open_asks = %+v", open)
	}
	if body["older"] != nil {
		t.Fatalf("one page has no older cursor: %+v", body["older"])
	}

	if all := itemIDs(s.conversation(t, "peer=*")); len(all) != 3 {
		t.Fatalf("every agent = %v", all)
	}

	page := s.conversation(t, "peer=*&limit=2")
	if len(itemIDs(page)) != 2 || page["older"] == nil {
		t.Fatalf("first page = %+v", page)
	}
	rest := s.conversation(t, "peer=*&limit=2&before="+url.QueryEscape(page["older"].(string)))
	if got := itemIDs(rest); len(got) != 1 || got[0] != a1["inbox_item_id"] {
		t.Fatalf("older page = %v", got)
	}

	around := s.conversation(t, "peer="+string(alpha.id)+"&around="+a1["inbox_item_id"].(string)+"&limit=3")
	if got := itemIDs(around); len(got) != 2 || got[0] != a1["inbox_item_id"] {
		t.Fatalf("around = %v", got)
	}
	if resp := httpGet(t, s.srv.URL+"/conversation?peer="+string(beta.id)+"&around="+a1["inbox_item_id"].(string)); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("around an item of another conversation = %d", resp.StatusCode)
	} else {
		var body map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if body["code"] != "not_in_zoom" {
			t.Fatalf("around miss body = %+v, want code not_in_zoom", body)
		}
	}
	for query, want := range map[string]int{"": 400, "peer=nobody": 404, "peer=*&zoom=loud": 400, "peer=*&before=x&around=y": 400,
		"peer=*&types=message": 400, "peer=*&zoom=all&types=gossip": 400} {
		if resp := httpGet(t, s.srv.URL+"/conversation?"+query); resp.StatusCode != want {
			t.Fatalf("%q = %d, want %d", query, resp.StatusCode, want)
		}
	}
}

// The picker: the Every agent totals row first, each peer with its two
// counts, and the orchestrator listed even with nothing yet.
func TestConversationsPicker(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	orch := s.connect(t, map[string]any{"display_name": "boss", "circle": "1", "backend": "claude-code", "role": "orchestrator", "path": "/work/boss"}, nil)
	decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "fyi"}))
	decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "q"}))

	rows := anyList(decodeBody(t, httpGet(t, s.srv.URL+"/conversations"))["conversations"])
	if len(rows) != 3 {
		t.Fatalf("rows = %+v", rows)
	}
	all, first, last := rows[0].(map[string]any), rows[1].(map[string]any), rows[2].(map[string]any)
	if all["peer"] != "*" || all["unread_count"] != float64(2) || all["open_asks_count"] != float64(1) || all["last_item_at"] == nil {
		t.Fatalf("totals row = %+v", all)
	}
	if first["peer"] != string(alpha.id) || first["display_name"] != "alpha-claude-code" || first["unread_count"] != float64(2) || first["open_asks_count"] != float64(1) || first["online"] != true {
		t.Fatalf("alpha's row = %+v", first)
	}
	if last["peer"] != string(orch.id) || last["role"] != "orchestrator" || last["last_item_at"] != nil {
		t.Fatalf("orchestrator row = %+v", last)
	}
}

// Chatter is Direct plus what it set off: the human asks alpha, alpha asks
// beta in reply to that, beta answers; both messages and the ask's close sit
// under the human's message. All has everything about alpha, filterable by
// type and paged by time.
func TestConversationChatterAndAll(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)

	human := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": "prass", "to_peer": string(alpha.id), "text": "is CI green?"}))
	humanCID := human["correlation_id"].(string)
	sub := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": string(beta.id), "text": "check CI", "in_reply_to": humanCID}))
	subCID := sub["correlation_id"].(string)
	beta.waitFrame(func(f map[string]any) bool { return f["correlation_id"] == subCID })
	decodeBody(t, postJSON(t, s.srv.URL+"/ack", map[string]any{"correlation_id": subCID, "from_peer": string(beta.id), "message": "green"}))
	s.waitStage(t, subCID, "closed")

	direct := s.conversation(t, "peer="+string(alpha.id))
	if ids := itemIDs(direct); len(ids) != 1 {
		t.Fatalf("direct = %v", ids)
	}
	anchor := itemIDs(direct)[0]
	chatter := s.conversation(t, "peer="+string(alpha.id)+"&zoom=chatter")
	var sawAsk, sawReply bool
	for _, raw := range anyList(chatter["items"]) {
		it := raw.(map[string]any)
		if it["source"] == "inbox" {
			continue
		}
		if it["direct_anchor"] != anchor || it["peer"] != string(alpha.id) {
			t.Fatalf("linked item not anchored under the human's message: %+v", it)
		}
		switch {
		case it["source"] == "message" && it["kind"] == "ask" && it["correlation_id"] == subCID:
			sawAsk = true
		case it["source"] == "message" && it["correlation_id"] == subCID:
			sawReply = true
		case it["type"] == "ask_flow":
			// An ask's close is state on the ask, not a row (v0.22.1).
			t.Fatalf("chatter shows an ask outcome as a row: %+v", it)
		}
	}
	if !sawAsk || !sawReply {
		t.Fatalf("chatter missed the sub-ask (%v) or its reply (%v): %+v", sawAsk, sawReply, chatter["items"])
	}

	// The human's own messages are inbox items only: no msg- copy at Chatter
	// or All, and no item of every agent's All names the human or nobody.
	humanID, _ := s.h.humanPeer()
	for _, q := range []string{"peer=" + string(alpha.id) + "&zoom=chatter", "peer=" + string(alpha.id) + "&zoom=all", "peer=*&zoom=all"} {
		seen := map[string]string{}
		for _, raw := range anyList(s.conversation(t, q)["items"]) {
			it := raw.(map[string]any)
			from := it["from"].(map[string]any)["peer_id"]
			toParty, _ := it["to"].(map[string]any)
			to := toParty["peer_id"]
			if it["source"] == "message" && (from == string(humanID) || to == string(humanID)) {
				t.Fatalf("%s: a copy of the human's message: %+v", q, it)
			}
			if key := fmt.Sprint(it["kind"], it["excerpt"]); it["kind"] != "activity" {
				if prev := seen[key]; prev != "" {
					t.Fatalf("%s: %s duplicates %s", q, it["id"], prev)
				}
				seen[key] = it["id"].(string)
			}
			if it["peer"] == "" || it["peer"] == string(humanID) {
				t.Fatalf("%s: item with no conversation: %+v", q, it)
			}
		}
	}

	all := s.conversation(t, "peer="+string(alpha.id)+"&zoom=all")
	types := map[string]bool{}
	for _, raw := range anyList(all["items"]) {
		it := raw.(map[string]any)
		types[it["type"].(string)] = true
		if it["source"] != "inbox" && it["direct_anchor"] == nil && it["created_at"].(string) > direct["items"].([]any)[0].(map[string]any)["created_at"].(string) {
			t.Fatalf("an all item after a direct item has no anchor: %+v", it)
		}
	}
	// By default All is the conversation and what needs attention: no peer
	// or system events, and delivery only as an attention row.
	if !types["message"] || types["peer"] || types["system"] {
		t.Fatalf("all types = %v", types)
	}
	for _, raw := range anyList(s.conversation(t, "peer="+string(alpha.id)+"&zoom=all&types=ask_flow")["items"]) {
		if raw.(map[string]any)["type"] != "ask_flow" {
			t.Fatalf("types filter let through %+v", raw)
		}
	}
	n := len(itemIDs(all))
	if n < 2 {
		t.Fatalf("all has %d items", n)
	}
	page := s.conversation(t, "peer="+string(alpha.id)+"&zoom=all&limit="+strconv.Itoa(n-1))
	if len(itemIDs(page)) != n-1 || page["older"] == nil {
		t.Fatalf("all page = %+v", page)
	}
	if around := s.conversation(t, "peer="+string(alpha.id)+"&zoom=all&around="+anchor); itemIDs(around)[len(itemIDs(around))-1] != anchor {
		t.Fatalf("around at all should end at the item: %v", itemIDs(around))
	}
	if resp := httpGet(t, s.srv.URL+"/conversation?peer=*&zoom=all&around=tr-x"); resp.StatusCode != 404 {
		t.Fatalf("around an activity item = %d, want 404 (use its direct_anchor)", resp.StatusCode)
	}
}

// An item has one home whatever the view or page (#741 review): a delegate's
// answer and a cross-peer reply sit where their thread started, in every
// view, page and count, and the picker never lists a conversation that
// opens empty.
func TestConversationPlacementIsStable(t *testing.T) {
	s := newInboxStack(t)
	ctx := context.Background()
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)
	human, _ := s.h.humanPeer()
	insert := func(it *state.InboxItem) string {
		t.Helper()
		if err := s.store.InsertInboxItem(ctx, it); err != nil {
			t.Fatal(err)
		}
		return it.ID
	}
	// The human asks alpha; beta (the delegate) answers; beta then notifies
	// in reply to alpha's earlier notify.
	out := insert(&state.InboxItem{Direction: state.InboxOut, Kind: "ask", FromPeerID: string(human), FromName: "prass", ToPeerID: string(alpha.id), ToName: "alpha", CorrelationID: "ask-h1", Text: "is CI green?", CreatedAt: "2026-12-01T10:00:00.000Z"})
	ans := insert(&state.InboxItem{Kind: "answer", FromPeerID: string(beta.id), FromName: "beta", CorrelationID: "ask-h1", Text: "green", CreatedAt: "2026-12-01T10:01:00.000Z"})
	a := insert(&state.InboxItem{Kind: "notify", FromPeerID: string(alpha.id), FromName: "alpha", Text: "A", CreatedAt: "2026-12-01T10:02:00.000Z"})
	b := insert(&state.InboxItem{Kind: "notify", FromPeerID: string(beta.id), FromName: "beta", Text: "B", InReplyTo: a, CreatedAt: "2026-12-01T10:03:00.000Z"})

	for _, q := range []string{"peer=*", "peer=*&limit=1", "peer=" + string(alpha.id), "peer=" + string(alpha.id) + "&limit=1", "peer=" + string(alpha.id) + "&around=" + b} {
		for _, raw := range anyList(s.conversation(t, q)["items"]) {
			if it := raw.(map[string]any); it["peer"] != string(alpha.id) {
				t.Fatalf("%s: %s placed in %v", q, it["id"], it["peer"])
			}
		}
	}
	if got := itemIDs(s.conversation(t, "peer="+string(alpha.id))); len(got) != 4 || got[0] != out || got[1] != ans || got[3] != b {
		t.Fatalf("alpha's conversation = %v", got)
	}
	// The answer replies to the human's ask item, so clients draw the link.
	if it := anyList(s.conversation(t, "peer="+string(alpha.id))["items"])[1].(map[string]any); it["in_reply_to"] != out {
		t.Fatalf("the delegate's answer in_reply_to = %v, want %s", it["in_reply_to"], out)
	}
	if resp := httpGet(t, s.srv.URL+"/conversation?peer="+string(beta.id)+"&around="+b); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("around b in beta's conversation = %d, want 404", resp.StatusCode)
	}
	rows := anyList(decodeBody(t, httpGet(t, s.srv.URL+"/conversations"))["conversations"])
	if len(rows) != 2 {
		t.Fatalf("picker lists a conversation with no items: %+v", rows)
	}
	row := rows[1].(map[string]any)
	if row["peer"] != string(alpha.id) || row["unread_count"] != float64(3) || row["last_item_at"] != "2026-12-01T10:03:00.000Z" {
		t.Fatalf("alpha's row = %+v", row)
	}

	// Pages by cursor both ways, and around with a small limit holds to it.
	first := s.conversation(t, "peer="+string(alpha.id)+"&limit=2")
	if first["older"] == nil || first["newer"] != nil {
		t.Fatalf("newest page cursors = %v / %v", first["older"], first["newer"])
	}
	older := s.conversation(t, "peer="+string(alpha.id)+"&limit=2&before="+url.QueryEscape(first["older"].(string)))
	if got := itemIDs(older); len(got) != 2 || got[0] != out || older["newer"] == nil || older["older"] != nil {
		t.Fatalf("older page = %v (%v, %v)", got, older["older"], older["newer"])
	}
	back := s.conversation(t, "peer="+string(alpha.id)+"&limit=2&after="+url.QueryEscape(older["newer"].(string)))
	if got := itemIDs(back); len(got) != 2 || got[1] != b || back["newer"] != nil {
		t.Fatalf("newer page = %v (%v)", got, back["newer"])
	}
	for _, limit := range []string{"1", "2"} {
		if got := itemIDs(s.conversation(t, "peer="+string(alpha.id)+"&limit="+limit+"&around="+ans)); len(got) > int(limit[0]-'0') {
			t.Fatalf("around with limit %s = %v", limit, got)
		}
	}
	for _, q := range []string{"limit=abc", "limit=0", "limit=9999", "after=x&before=y", "zoom=all&after=x"} {
		if resp := httpGet(t, s.srv.URL+"/conversation?peer=*&"+q); resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s = %d, want 400", q, resp.StatusCode)
		}
	}
}

// #745: an agent's progress note on the human's ask carries the ask's
// correlation id, but it is not an answer, so it is not drawn as a reply to
// the ask. The answer still is.
func TestProgressNoteIsNotAReplyToTheAsk(t *testing.T) {
	s := newInboxStack(t)
	ctx := context.Background()
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	human, _ := s.h.humanPeer()
	insert := func(it *state.InboxItem) string {
		t.Helper()
		if err := s.store.InsertInboxItem(ctx, it); err != nil {
			t.Fatal(err)
		}
		return it.ID
	}
	out := insert(&state.InboxItem{Direction: state.InboxOut, Kind: "ask", FromPeerID: string(human), FromName: "prass", ToPeerID: string(alpha.id), ToName: "alpha", CorrelationID: "ask-h1", Text: "is CI green?", CreatedAt: "2026-12-01T10:00:00.000Z"})
	note := insert(&state.InboxItem{Kind: "notify", FromPeerID: string(alpha.id), FromName: "alpha", CorrelationID: "ask-h1", Text: "running the suite", CreatedAt: "2026-12-01T10:01:00.000Z"})
	ans := insert(&state.InboxItem{Kind: "answer", FromPeerID: string(alpha.id), FromName: "alpha", CorrelationID: "ask-h1", Text: "green", CreatedAt: "2026-12-01T10:02:00.000Z"})
	byID := map[string]map[string]any{}
	for _, raw := range anyList(s.conversation(t, "peer="+string(alpha.id))["items"]) {
		it := raw.(map[string]any)
		byID[it["id"].(string)] = it
	}
	if got := byID[note]; got == nil || got["in_reply_to"] != nil || got["correlation_id"] != "ask-h1" {
		t.Fatalf("the progress note = %+v", got)
	}
	if got := byID[ans]; got == nil || got["in_reply_to"] != out {
		t.Fatalf("the answer = %+v, want in_reply_to %s", got, out)
	}
}

// The human's notify is part of their conversation, like their ask.
func TestConversationHumanNotify(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	sent := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": "prass", "to_peer": string(alpha.id), "text": "heads up"}))
	alpha.waitFrame(func(f map[string]any) bool { return f["text"] != nil })
	items := anyList(s.conversation(t, "peer="+string(alpha.id))["items"])
	if len(items) != 1 {
		t.Fatalf("items = %+v (sent %+v)", items, sent)
	}
	it := items[0].(map[string]any)
	if it["excerpt"] != "heads up" || it["from"].(map[string]any)["role"] != "human" {
		t.Fatalf("the human's notify = %+v", it)
	}
}

// An agent replies to the human's message by the msg- id it was delivered
// (the copy's id): Chatter still links the work to the human's item, and All
// anchors it there.
func TestConversationChatterFollowsDeliveredID(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)

	decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": "prass", "to_peer": string(alpha.id), "text": "please look"}))
	frame := alpha.waitFrame(func(f map[string]any) bool { id, _ := f["message_id"].(string); return id != "" })
	delivered := frame["message_id"].(string)
	decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": string(beta.id), "text": "unrelated"}))
	sub := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": string(beta.id), "text": "sub-work", "in_reply_to": delivered}))
	beta.waitFrame(func(f map[string]any) bool { return f["correlation_id"] == sub["correlation_id"] })

	direct := itemIDs(s.conversation(t, "peer="+string(alpha.id)))
	if len(direct) != 1 {
		t.Fatalf("direct = %v", direct)
	}
	for _, zoom := range []string{"chatter", "all"} {
		var found bool
		for _, raw := range anyList(s.conversation(t, "peer="+string(alpha.id)+"&zoom="+zoom)["items"]) {
			it := raw.(map[string]any)
			if it["excerpt"] == "sub-work" {
				found = true
				if it["direct_anchor"] != direct[0] {
					t.Fatalf("%s: sub-work anchored to %v, want %s", zoom, it["direct_anchor"], direct[0])
				}
			}
			if zoom == "chatter" && it["excerpt"] == "unrelated" {
				t.Fatalf("chatter linked an unrelated message: %+v", it)
			}
		}
		if !found {
			t.Fatalf("%s: no sub-work linked from %s", zoom, delivered)
		}
	}
}

// #762 item 5: the human's own sends carry their state on every surface:
// open while the agent holds them, then how they ended, with the closer and
// the reason. GET /conversations says the daemon supports it.
func TestHumanSendsCarryTheirState(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	// The human's asks (POST /ask, or a send to another machine); a send on
	// POST /conversation is mail (TestHumanSendIsMail).
	send := func(_, text string) (cid, item string) {
		t.Helper()
		return humanAsk(t, s, string(alpha.id), text)
	}
	stateOf := func(id string) map[string]any {
		t.Helper()
		for _, raw := range anyList(s.conversation(t, "peer="+string(alpha.id))["items"]) {
			if item := raw.(map[string]any); item["id"] == id {
				return item
			}
		}
		t.Fatalf("item %s is not in the conversation", id)
		return nil
	}
	waitState := func(id, want string) map[string]any {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for {
			item := stateOf(id)
			// A closed send's state shows from the tracker at once; wait
			// for its recorded outcome too.
			recorded := want == "open" || item["resolution"] != nil
			if (item["state"] == want && recorded) || time.Now().After(deadline) {
				if item["state"] != want {
					t.Fatalf("item %s state = %v, want %s: %+v", id, item["state"], want, item)
				}
				return item
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	acked, ackedItem := send("s1", "rebase please")
	waitState(ackedItem, "open")
	if resp := postJSON(t, s.srv.URL+"/ack", map[string]any{"correlation_id": acked, "from_peer": string(alpha.id), "message": "done"}); resp.StatusCode != 200 {
		t.Fatalf("ack %d", resp.StatusCode)
	}
	if res, _ := waitState(ackedItem, "answered")["resolution"].(map[string]any); res["by"] != string(alpha.id) {
		t.Fatalf("answered by = %+v", res)
	}

	declined, declinedItem := send("s2", "delete prod")
	if resp := postJSON(t, s.srv.URL+"/decline", map[string]any{"correlation_id": declined, "from_peer": string(alpha.id), "reason": "not my repo"}); resp.StatusCode != 200 {
		t.Fatalf("decline %d", resp.StatusCode)
	}
	if res, _ := waitState(declinedItem, "declined")["resolution"].(map[string]any); res["reason"] != "not my repo" {
		t.Fatalf("declined resolution = %+v", res)
	}

	withdrawn, withdrawnItem := send("s3", "never mind")
	if resp := postJSON(t, s.srv.URL+"/ack", map[string]any{"correlation_id": withdrawn, "from_peer": "prass"}); resp.StatusCode != 200 {
		t.Fatalf("the human's own ack %d", resp.StatusCode)
	}
	waitState(withdrawnItem, "withdrawn")

	caps, _ := decodeBody(t, httpGet(t, s.srv.URL+"/conversations"))["capabilities"].(map[string]any)
	if caps["forward"] != true || caps["outbound_state"] != true || caps["mail"] != true {
		t.Fatalf("capabilities = %+v", caps)
	}

	// A close inside the tracker (eviction, expiry) is recorded too.
	quiet, quietItem := send("s4", "status?")
	if _, ok := s.asks.Close(context.Background(), quiet, "expired"); !ok {
		t.Fatal("could not close")
	}
	waitState(quietItem, "expired")

	// Cancelled by the operator: closed, by them, with their reason, not
	// "withdrawn" (the human did not take it back).
	cancelled, cancelledItem := send("s5", "long job")
	if _, err := s.h.cancelAsk(context.Background(), operator, cancelled, "superseded by the plan"); err != nil {
		t.Fatal(err)
	}
	res, _ := waitState(cancelledItem, "closed")["resolution"].(map[string]any)
	if why, _ := res["reason"].(string); !strings.Contains(why, "superseded by the plan") || res["by"] == string(alpha.id) {
		t.Fatalf("operator cancel resolution = %+v", res)
	}

	// Sends from before outcomes were recorded: the startup sweep records
	// answered when the agent's answer reached the human, else lost, and
	// leaves a send that is still open alone.
	ctx := context.Background()
	human, _ := s.h.inbox.Human()
	legacy := func(id, cid string) {
		t.Helper()
		if err := s.store.InsertInboxItem(ctx, &state.InboxItem{
			ID: id, Direction: state.InboxOut, Kind: "ask", TraceID: cid, TraceKind: "ask", CorrelationID: cid,
			FromPeerID: string(human), FromName: "human", ToPeerID: string(alpha.id), ToName: "alpha-claude-code",
			Text: "legacy " + id, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		}); err != nil {
			t.Fatal(err)
		}
	}
	legacy("inb-legacy-a", "ask-legacy-a")
	legacy("inb-legacy-b", "ask-legacy-b")
	if err := s.store.InsertInboxItem(ctx, &state.InboxItem{
		ID: "inb-legacy-answer", Direction: state.InboxIn, Kind: "answer", TraceID: "ask-legacy-a", CorrelationID: "ask-legacy-a",
		FromPeerID: string(alpha.id), FromName: "alpha-claude-code", ToPeerID: string(human), Text: "done",
		CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	// The mail model's one-time step has run on this store: an ask the
	// human opens after it stays an ask across restarts.
	if _, err := s.h.inbox.HumanSendsToMail(ctx); err != nil {
		t.Fatal(err)
	}
	_, stillOpen := send("s6", "still working on it?")
	if _, err := s.h.inbox.SweepLost(ctx); err != nil {
		t.Fatal(err)
	}
	waitState("inb-legacy-a", "answered")
	waitState("inb-legacy-b", "lost")
	waitState(stillOpen, "open")
}

// A denied approval reads "Denied" on every surface, recorded with the
// surface it was denied from, not as a bare acknowledgement from "api".
func TestDeniedApprovalReadsDenied(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	asked := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{
		"from_peer": string(alpha.id), "to_peer": "prass", "text": "run rm -rf build?",
		"question": map[string]any{"kind": "choice", "scope": "tool_permission", "options": []any{
			map[string]any{"id": "allow", "title": "Allow"},
		}},
	}))
	cid := asked["correlation_id"].(string)
	item := s.itemFor(t, cid)
	if resp := postJSON(t, s.srv.URL+"/answer", map[string]any{"correlation_id": cid, "outcome": "denied", "surface": "dashboard"}); resp.StatusCode != 200 {
		t.Fatalf("deny = %d %+v", resp.StatusCode, decodeBody(t, resp))
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		for _, raw := range anyList(s.conversation(t, "peer="+string(alpha.id))["items"]) {
			it := raw.(map[string]any)
			if it["id"] != item.ID {
				continue
			}
			if it["question_scope"] != "tool_permission" {
				t.Fatalf("question_scope = %v", it["question_scope"])
			}
			if answer, _ := it["answer"].(map[string]any); answer != nil {
				if answer["text"] != "Denied" || answer["surface"] != "web" {
					t.Fatalf("answer = %+v, want Denied from web", answer)
				}
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("no answer recorded")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// internalStages are the trace stage and event names no human surface may
// show (v0.22.1).
var internalStages = []string{"route_decision", "route_shadow", "resolved_peer", "thread_input_accepted", "created", "routed",
	"websocket_sent", "hook_received", "inbox_stored", "inbox_read", "surface_pushed", "peer_contradiction", "retention_swept"}

// All is a superset of Direct: every Direct item is in All, with the same
// text, whatever the stage noise around it. No item at any zoom or filter
// carries an internal stage name, a nameless recipient, or a raw markdown
// marker in its excerpt.
func TestAllIsASupersetOfDirect(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)

	ask := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": "prass", "to_peer": string(alpha.id), "text": "We good?"}))
	cid := ask["correlation_id"].(string)
	alpha.waitFrame(func(f map[string]any) bool { return f["correlation_id"] == cid })
	decodeBody(t, postJSON(t, s.srv.URL+"/ack", map[string]any{"correlation_id": cid, "from_peer": string(alpha.id), "message": "**Yes**, all good:\n- `main` green\n- [docs](https://x.io)"}))
	postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "## Done\nshipped"}).Body.Close()
	// Stage noise between agents: each send writes several trace stages.
	for i := 0; i < 15; i++ {
		postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": string(beta.id), "text": fmt.Sprintf("chatter %d", i)}).Body.Close()
	}

	for _, peer := range []string{"*", string(alpha.id)} {
		direct := s.conversation(t, "peer="+peer+"&limit=200")
		all := s.conversation(t, "peer="+peer+"&zoom=all&limit=200")
		inAll := map[string]map[string]any{}
		for _, raw := range anyList(all["items"]) {
			it := raw.(map[string]any)
			inAll[it["id"].(string)] = it
		}
		directItems := anyList(direct["items"])
		if len(directItems) < 3 {
			t.Fatalf("%s: direct = %v", peer, itemIDs(direct))
		}
		for _, raw := range directItems {
			it := raw.(map[string]any)
			got, ok := inAll[it["id"].(string)]
			if !ok {
				t.Fatalf("%s: direct item %s (%v) is not in all", peer, it["id"], it["excerpt"])
			}
			if got["text"] != it["text"] || it["text"] == nil {
				t.Fatalf("%s: %s text differs: direct %q, all %q", peer, it["id"], it["text"], got["text"])
			}
		}
	}

	for _, q := range []string{"zoom=direct", "zoom=chatter", "zoom=all", "zoom=all&types=delivery", "zoom=all&types=ask_flow", "zoom=all&types=peer", "zoom=all&types=system", "zoom=all&types=turn"} {
		for _, peer := range []string{"*", string(alpha.id)} {
			if peer == "*" && q == "zoom=chatter" {
				continue
			}
			for _, raw := range anyList(s.conversation(t, "peer="+peer+"&"+q+"&limit=200")["items"]) {
				it := raw.(map[string]any)
				excerpt, _ := it["excerpt"].(string)
				for _, stage := range internalStages {
					if strings.Contains(excerpt, stage) {
						t.Fatalf("%s %s: %s shows the stage %q: %q", peer, q, it["id"], stage, excerpt)
					}
				}
				if strings.Contains(excerpt, "**") || strings.Contains(excerpt, "`") || strings.HasPrefix(excerpt, "#") {
					t.Fatalf("%s %s: %s excerpt keeps markdown: %q", peer, q, it["id"], excerpt)
				}
				if to, present := it["to"].(map[string]any); present && to["name"] == "" && to["peer_id"] == "" {
					t.Fatalf("%s %s: %s has an empty recipient: %+v", peer, q, it["id"], it)
				}
			}
		}
	}
}

// pageWalk follows a query's older cursors to the end, returning every item
// id in newest-first order and failing on a page that repeats an item.
func (s *inboxStack) pageWalk(t *testing.T, query string) []string {
	t.Helper()
	var ids []string
	seen := map[string]bool{}
	cursor := ""
	for page := 0; page < 500; page++ {
		q := query
		if cursor != "" {
			q += "&before=" + cursor
		}
		got := s.conversation(t, q)
		items := anyList(got["items"])
		for i := len(items) - 1; i >= 0; i-- { // items are oldest first
			id := items[i].(map[string]any)["id"].(string)
			if seen[id] {
				t.Fatalf("%s: %s repeated on page %d", query, id, page)
			}
			seen[id] = true
			ids = append(ids, id)
		}
		older, _ := got["older"].(string)
		if older == "" {
			return ids
		}
		cursor = older
	}
	t.Fatalf("%s: no end after 500 pages", query)
	return nil
}

// onePage is a query's single page's item ids, newest first, of the given
// type ("" for every type), read with a scan budget large enough to hold the
// whole history.
func (s *inboxStack) onePage(t *testing.T, query, typ string) []string {
	t.Helper()
	defer func(r, b int) { traceScanRows, traceScanBatches = r, b }(traceScanRows, traceScanBatches)
	traceScanRows, traceScanBatches = 1000, 8
	var out []string
	items := anyList(s.conversation(t, query)["items"])
	for i := len(items) - 1; i >= 0; i-- {
		if it := items[i].(map[string]any); typ == "" || it["type"] == typ {
			out = append(out, it["id"].(string))
		}
	}
	return out
}

// A filtered All page reads trace stages in short batches up to a budget
// (#1443): a page whose budget runs out among hidden stages ends at the scan
// frontier with a cursor rather than coming back empty with none, the budget
// holds, and walking the cursors reaches exactly the rows one large page
// shows, in order, with no gap or repeat, for every peer and for one peer
// among others' rows.
func TestAFilteredPageScansABoundedBatchAndKeepsACursor(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)
	ctx := context.Background()
	defer func(r, b int) { traceScanRows, traceScanBatches = r, b }(traceScanRows, traceScanBatches)
	traceScanRows, traceScanBatches = 3, 2
	record := func(peer *wsClient, trace, stage, status string) {
		t.Helper()
		if err := s.store.RecordTrace(ctx, trace, "notify", stage, status, "", string(peer.id), "prass", nil); err != nil {
			t.Fatal(err)
		}
	}
	for round := 0; round < 3; round++ {
		postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": fmt.Sprint("note ", round)}).Body.Close()
		record(alpha, fmt.Sprint("t-failed-", round), "send_failed", "fail")
		record(alpha, fmt.Sprint("t-drop-", round), "dropped", "fail")
		record(alpha, fmt.Sprint("t-nudge-", round), "nudged", "ok")
		record(beta, fmt.Sprint("t-beta-", round), "send_failed", "fail")
		for i := 0; i < 10; i++ { // hidden: an item's doubt, a plain delivery, a move
			trace := fmt.Sprint("t-noise-", round, "-", i)
			record(alpha, trace, "delivery_uncertain", "ok")
			record(beta, trace, "delivered", "ok")
			record(alpha, trace, "dropped", "ok")
		}
	}
	// Newest of all, rows of the other type: an ask_flow page must not
	// count them toward its fill.
	for i := 0; i < 4; i++ {
		record(alpha, fmt.Sprint("t-late-", i), "send_failed", "fail")
	}

	// The ask_flow page meets only hidden stages and delivery rows within its
	// budget (2 batches of 3 rows): it is empty, and its cursor is the scan
	// frontier, the 6th newest trace row.
	first := s.conversation(t, "peer=*&zoom=all&types=ask_flow&limit=2")
	if n := len(anyList(first["items"])); n != 0 {
		t.Fatalf("first page = %v, want it cut by the budget", itemIDs(first))
	}
	older, _ := first["older"].(string)
	if older == "" {
		t.Fatal("an empty page before the end has no cursor")
	}
	frontier, err := decodeCursor(older)
	if err != nil {
		t.Fatal(err)
	}
	newest, err := s.store.TracesAbout(ctx, "", nil, 6)
	if err != nil || len(newest) != 6 {
		t.Fatalf("traces = %v %v", newest, err)
	}
	if frontier.ID != "tr-"+newest[5].ID {
		t.Fatalf("frontier %v, want the 6th newest row %s: the budget was not held", frontier, newest[5].ID)
	}
	// One peer's page examines the same rows: the budget counts every row
	// read, not only the peer's, so a sparse peer cannot run a long scan.
	alphaFirst := s.conversation(t, "peer="+string(alpha.id)+"&zoom=all&types=ask_flow&limit=2")
	alphaOlder, _ := alphaFirst["older"].(string)
	if alphaFrontier, err := decodeCursor(alphaOlder); err != nil || alphaFrontier != frontier {
		t.Fatalf("alpha's frontier %v (%v), want the 6th newest row of all %v", alphaFrontier, err, frontier)
	}

	for _, peer := range []string{"*", string(alpha.id)} {
		whole := s.onePage(t, "peer="+peer+"&zoom=all&limit=200", "")
		if got := s.pageWalk(t, "peer="+peer+"&zoom=all&limit=2"); len(whole) < 12 || fmt.Sprint(got) != fmt.Sprint(whole) {
			t.Fatalf("%s: default walk = %v\nwant %v", peer, got, whole)
		}
		for _, typ := range []string{"delivery", "ask_flow"} {
			want := s.onePage(t, "peer="+peer+"&zoom=all&limit=200", typ)
			got := s.pageWalk(t, "peer="+peer+"&zoom=all&types="+typ+"&limit=2")
			count := map[string]int{"delivery": 10, "ask_flow": 3}[typ]
			if peer == "*" && typ == "delivery" {
				count += 3 // beta's failed sends
			}
			if len(want) != count || fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("%s %s walk = %v\nwant %v", peer, typ, got, want)
			}
		}
	}
}

// A page cut at the scan frontier still anchors its activity to a Direct
// item older than the frontier, as the same page without the cut does
// (#1482 review).
func TestACutPageKeepsItsAnchors(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	ctx := context.Background()
	defer func(r, b int) { traceScanRows, traceScanBatches = r, b }(traceScanRows, traceScanBatches)
	// Each row a few milliseconds after the last: times are kept to the
	// millisecond, and a tie would order by random id, moving the failed
	// send across the frontier.
	record := func(trace, stage, status string) {
		t.Helper()
		time.Sleep(3 * time.Millisecond)
		if err := s.store.RecordTrace(ctx, trace, "notify", stage, status, "", string(alpha.id), "prass", nil); err != nil {
			t.Fatal(err)
		}
	}
	postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "the anchor"}).Body.Close()
	for i := 0; i < 6; i++ {
		record(fmt.Sprint("t-old-", i), "delivered", "ok")
	}
	record("t-failed", "send_failed", "fail")
	record("t-new-0", "delivered", "ok")
	record("t-new-1", "delivered", "ok")
	page := func() (map[string]any, map[string]any) {
		got := s.conversation(t, "peer=*&zoom=all&types=message,delivery&limit=2")
		var failed map[string]any
		for _, raw := range anyList(got["items"]) {
			if it := raw.(map[string]any); it["type"] == "delivery" {
				failed = it
			}
		}
		return got, failed
	}
	traceScanRows, traceScanBatches = 1000, 8
	_, whole := page()
	traceScanRows, traceScanBatches = 3, 2
	cut, failed := page()
	if cut["older"] == nil || whole == nil || failed == nil {
		t.Fatalf("setup: cut page %v, uncut row %v", itemIDs(cut), whole)
	}
	if failed["direct_anchor"] == nil || failed["direct_anchor"] != whole["direct_anchor"] {
		t.Fatalf("cut page anchors the failed send to %v, uncut to %v", failed["direct_anchor"], whole["direct_anchor"])
	}
	for _, raw := range anyList(cut["items"]) {
		if raw.(map[string]any)["type"] == "message" {
			t.Fatalf("the cut page shows the Direct item older than its frontier: %v", itemIDs(cut))
		}
	}
}

// A page ends no lower than every source has been read (#1482 review): here
// hidden events fill the events batch above a visible rename while the trace
// scan is cut far below it. Ending at the trace frontier would skip the
// rename; the walk must reach it, exactly as one large page shows it.
func TestAPageEndsWhereEverySourceWasRead(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	ctx := context.Background()
	defer func(r, b int) { traceScanRows, traceScanBatches = r, b }(traceScanRows, traceScanBatches)
	traceScanRows, traceScanBatches = 3, 2
	for i := 0; i < 20; i++ {
		if err := s.store.RecordTrace(ctx, fmt.Sprint("t-", i), "notify", "delivered", "ok", "", string(alpha.id), "prass", nil); err != nil {
			t.Fatal(err)
		}
	}
	later := time.Now().Add(time.Hour).UTC()
	event := func(typ string, at time.Time) {
		t.Helper()
		if err := s.store.AppendEvent(ctx, peer.Event{Type: typ, Timestamp: at, PeerID: alpha.id, PeerName: "alpha", SessionID: alpha.id}); err != nil {
			t.Fatal(err)
		}
	}
	event("peer_renamed", later)
	for i := 1; i <= 5; i++ {
		event("peer_contradiction", later.Add(time.Duration(i)*time.Second)) // hidden
	}
	want := s.onePage(t, "peer=*&zoom=all&types=peer,delivery&limit=200", "")
	got := s.pageWalk(t, "peer=*&zoom=all&types=peer,delivery&limit=2")
	if len(want) != 1 || !strings.HasPrefix(want[0], "ev-") || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("walk = %v, want %v (the rename)", got, want)
	}
}
