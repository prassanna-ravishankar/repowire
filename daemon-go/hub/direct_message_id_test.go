package hub

import (
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/service"
)

// The human's sends name the msg- id each became (#876), the id the agent's
// frame (and transcript turn) carries, so a client ties a send to its turn
// exactly: "ok" sent twice is two sends with two ids, not one by text.
func TestDirectSendsCarryTheirMessageID(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	carol := s.connect(t, map[string]any{"display_name": "carol", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/carol"}, nil)
	var got []string
	for i, key := range []string{"ok-1", "ok-2"} {
		sent := decodeBody(t, postJSON(t, s.srv.URL+"/conversation", map[string]any{"to": string(carol.id), "text": "ok", "idempotency_key": key, "surface": "ios"}))
		if sent["ok"] != true {
			t.Fatalf("send %d = %v", i, sent)
		}
		seen := map[string]bool{}
		for _, id := range got {
			seen[id] = true
		}
		f := carol.waitFrame(func(f map[string]any) bool {
			return strings.HasPrefix(fmt.Sprint(f["text"]), "ok") && f["message_id"] != nil && !seen[fmt.Sprint(f["message_id"])]
		})
		if f["message_id"] == nil {
			t.Fatalf("send %d: frame without message_id: %v", i, f)
		}
		got = append(got, fmt.Sprint(f["message_id"]))
		// The agent answers before the next send, as a real one would.
		postJSON(t, s.srv.URL+"/ack", map[string]any{"correlation_id": f["correlation_id"], "from_peer": string(carol.id), "message": "done"}).Body.Close()
	}
	if got[0] == got[1] {
		t.Fatalf("two sends, one message id: %v", got)
	}
	conv := decodeBody(t, httpGet(t, s.srv.URL+"/conversation?peer="+url.QueryEscape(string(carol.id))))
	var ids []string
	for _, raw := range anyList(conv["items"]) {
		it := raw.(map[string]any)
		if from, _ := it["from"].(map[string]any); from["role"] == "human" && it["text"] == "ok" {
			ids = append(ids, fmt.Sprint(it["message_id"]))
		}
	}
	if len(ids) != 2 || !(ids[0] == got[0] && ids[1] == got[1] || ids[0] == got[1] && ids[1] == got[0]) {
		t.Fatalf("Direct sends' message_id = %v, frames carried %v", ids, got)
	}
}
