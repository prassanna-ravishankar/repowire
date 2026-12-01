package hub

import (
	"context"
	"net/http"
	"testing"
	"time"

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

// The sender of an ask to the human withdraws it: the ask closes on its
// authority (a thread to the human is protected from the wire's cancel, never
// from its own asker), and the human's item reads withdrawn, read and out of
// needs_reply on every surface. The human gets no extra "stop work" notice.
func TestSenderWithdrawsItsAskToTheHuman(t *testing.T) {
	s := newInboxStack(t)
	var refs = []string{"700"}
	surface := s.connect(t, map[string]any{"display_name": "telegram", "circle": "default", "backend": "claude-code",
		"role": "service", "path": "/telegram", "capabilities": []string{proto.CapInboxSurface}},
		func(map[string]any, int) map[string]any {
			return map[string]any{"status": "pushed", "surface_ref": refs[0], "surface_refs": refs}
		})
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	cid := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "build it?"}))["correlation_id"].(string)
	s.waitStage(t, cid, "surface_pushed")

	got := decodeBody(t, postJSON(t, s.srv.URL+"/withdraw", map[string]any{"from_peer": string(alpha.id), "id": cid, "reason": "found it myself"}))
	if got["withdrawn"] != "ask" || got["correlation_id"] != cid {
		t.Fatalf("withdraw = %+v", got)
	}
	if ask, _ := s.asks.Get(cid); !ask.Closed {
		t.Fatalf("ask still open: %+v", ask)
	}
	item := s.itemFor(t, cid)
	if item.Resolution != "withdrawn" || item.ResolvedBy != string(alpha.id) || item.ResolutionReason != "found it myself" || item.ReadAt == "" || item.ReadSurface != "sender" {
		t.Fatalf("item = %+v", item)
	}
	view := decodeBody(t, httpGet(t, s.srv.URL+"/inbox/"+item.ID))
	if view["resolution"] != "withdrawn" || view["read"] != true || view["answerable"] != false {
		t.Fatalf("item view = %+v", view)
	}
	if open := decodeBody(t, httpGet(t, s.srv.URL+"/inbox?needs_reply=1")); len(anyList(open["items"])) != 0 {
		t.Fatalf("needs_reply still lists it: %+v", open)
	}
	if unread := decodeBody(t, httpGet(t, s.srv.URL+"/inbox?unread=1")); len(anyList(unread["items"])) != 0 {
		t.Fatalf("unread still lists it: %+v", unread)
	}
	frame := surface.waitFrame(func(f map[string]any) bool { return f["type"] == "inbox_resolved" })
	if frame["item_id"] != item.ID || frame["resolution"] != "withdrawn" || frame["by"] != "@alpha-claude-code" || len(anyList(frame["refs"])) != 1 {
		t.Fatalf("surface frame = %+v", frame)
	}
	time.Sleep(50 * time.Millisecond)
	items, _ := s.store.ListInbox(context.Background(), state.InboxFilter{})
	if len(items) != 1 {
		t.Fatalf("the human got more than the withdrawn item: %+v", items)
	}
}

// A notice to the human is resolved by its sender, by the delivery id
// notify_peer returned; a second withdraw is a conflict.
func TestSenderResolvesItsNoticeByDeliveryID(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	sent := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "CI is red"}))
	delivery := sent["delivery_id"].(string)

	got := decodeBody(t, postJSON(t, s.srv.URL+"/withdraw", map[string]any{"from_peer": string(alpha.id), "id": delivery}))
	if got["withdrawn"] != "notice" || got["item_id"] != sent["inbox_item_id"] {
		t.Fatalf("withdraw = %+v (sent %+v)", got, sent)
	}
	item, _ := s.store.InboxItem(context.Background(), got["item_id"].(string))
	if item.Resolution != "resolved" || item.ReadAt == "" {
		t.Fatalf("item = %+v", item)
	}
	if resp := postJSON(t, s.srv.URL+"/withdraw", map[string]any{"from_peer": string(alpha.id), "id": item.ID}); resp.StatusCode != http.StatusConflict {
		t.Fatalf("second withdraw = %d, want 409", resp.StatusCode)
	}
}

// Only the sender may withdraw; an id naming nothing is a 404.
func TestWithdrawIsTheSendersAlone(t *testing.T) {
	s := newInboxStack(t)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)
	cid := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "q"}))["correlation_id"].(string)
	note := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "fyi"}))

	for _, id := range []string{cid, note["delivery_id"].(string), note["inbox_item_id"].(string)} {
		if resp := postJSON(t, s.srv.URL+"/withdraw", map[string]any{"from_peer": string(beta.id), "id": id}); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("beta withdrawing %s = %d, want 403", id, resp.StatusCode)
		}
	}
	if resp := postJSON(t, s.srv.URL+"/withdraw", map[string]any{"from_peer": string(alpha.id), "id": "notif-delivery-00000000"}); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown id = %d, want 404", resp.StatusCode)
	}
	if ask, _ := s.asks.Get(cid); ask.Closed {
		t.Fatal("a refused withdraw closed the ask")
	}
}
