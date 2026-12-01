package hub

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/repowire/repowire/daemon-go/service"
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

	a1 := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "first"}))
	ask := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "ship it?"}))
	decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(beta.id), "to_peer": "prass", "text": "beta's own"}))

	body := s.conversation(t, "peer="+string(alpha.id))
	ids := itemIDs(body)
	if len(ids) != 2 || ids[0] != a1["inbox_item_id"] {
		t.Fatalf("alpha's conversation = %v", ids)
	}
	last := anyList(body["items"])[1].(map[string]any)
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
	var sawAsk, sawReply, sawClose bool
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
		case it["type"] == "ask_flow" && it["excerpt"] == "ask closed":
			sawClose = true
		}
	}
	if !sawAsk || !sawReply || !sawClose {
		t.Fatalf("chatter missed the sub-ask (%v), its reply (%v) or its close (%v): %+v", sawAsk, sawReply, sawClose, chatter["items"])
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
	if !types["message"] || !types["ask_flow"] || !types["delivery"] {
		t.Fatalf("all types = %v", types)
	}
	for _, raw := range anyList(s.conversation(t, "peer="+string(alpha.id)+"&zoom=all&types=ask_flow")["items"]) {
		if raw.(map[string]any)["type"] != "ask_flow" {
			t.Fatalf("types filter let through %+v", raw)
		}
	}
	page := s.conversation(t, "peer="+string(alpha.id)+"&zoom=all&limit=3")
	if len(itemIDs(page)) != 3 || page["older"] == nil {
		t.Fatalf("all page = %+v", page)
	}
	if around := s.conversation(t, "peer="+string(alpha.id)+"&zoom=all&around="+anchor); itemIDs(around)[len(itemIDs(around))-1] != anchor {
		t.Fatalf("around at all should end at the item: %v", itemIDs(around))
	}
	if resp := httpGet(t, s.srv.URL+"/conversation?peer=*&zoom=all&around=tr-x"); resp.StatusCode != 404 {
		t.Fatalf("around an activity item = %d, want 404 (use its direct_anchor)", resp.StatusCode)
	}
}
