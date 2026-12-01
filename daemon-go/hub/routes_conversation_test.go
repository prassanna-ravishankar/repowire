package hub

import (
	"net/http"
	"net/url"
	"testing"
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
	for query, want := range map[string]int{"": 400, "peer=nobody": 404, "peer=*&zoom=chatter": 501, "peer=*&zoom=loud": 400, "peer=*&before=x&around=y": 400} {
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
