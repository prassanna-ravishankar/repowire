package hub

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// pushedSurfaces is where an inbox item was pushed, once its pushes settle.
func (s *inboxStack) pushedSurfaces(t *testing.T, cid string, want int) []string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	var got []string
	for time.Now().Before(deadline) {
		got = nil
		items, _ := s.store.ListInbox(context.Background(), state.InboxFilter{})
		for _, it := range items {
			if it.CorrelationID == cid && it.Kind == "answer" {
				for _, p := range it.Pushes {
					got = append(got, p.Surface)
				}
			}
		}
		if len(got) >= want {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
	return got
}

// One human (#740 step 1c): the web sends as "dashboard" and that is the
// human. Its ask is the human's own item (with its surface), agents read it
// as @human, the bridge is unlisted, and the answer pushes only to the
// surface the ask came from while that surface is live, else everywhere.
func TestOneHumanThroughTheDashboard(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	s.connect(t, map[string]any{"display_name": "telegram", "circle": "default", "backend": "claude-code",
		"role": "service", "path": "/telegram", "capabilities": []string{proto.CapInboxSurface}}, telegramSurface)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	web := s.openStream(t, "?surface=dashboard")
	s.dashboardLive(t, true)

	asked := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": "dashboard", "to_peer": string(alpha.id), "text": "ship it?"}))
	cid := asked["correlation_id"].(string)
	frame := alpha.waitFrame(func(f map[string]any) bool { return f["correlation_id"] == cid })
	if from := fmt.Sprint(frame["from_peer"], frame["from_role"]); frame["from_role"] != "human" {
		t.Fatalf("the dashboard's ask reached alpha as %s: %+v", from, frame)
	}
	items := anyList(s.conversation(t, "peer="+string(alpha.id))["items"])
	if len(items) != 1 {
		t.Fatalf("the human's web ask is not in the conversation: %+v", items)
	}
	if it := items[0].(map[string]any); it["from"].(map[string]any)["role"] != "human" || it["surface"] != "web" {
		t.Fatalf("the human's web ask = %+v", it)
	}
	if row := s.waitStage(t, cid, "created"); row.FromPeerID != string(s.human) {
		t.Fatalf("the ask's trace records %q as its sender, want the human", row.FromPeerID)
	}
	if bridge, _ := s.h.ask.reg.GetPeerByName("telegram", nil); bridge == nil || bridge.PeerID == s.human || s.h.listedByDefault(bridge) {
		t.Fatalf("the Telegram bridge must stay registered and unlisted: %+v", bridge)
	}

	decodeBody(t, postJSON(t, s.srv.URL+"/ack", map[string]any{"correlation_id": cid, "from_peer": string(alpha.id), "message": "shipped"}))
	if got := s.pushedSurfaces(t, cid, 1); fmt.Sprint(got) != "[dashboard]" {
		t.Fatalf("the answer to a web ask pushed to %v, want only the dashboard", got)
	}

	// With the web gone, the next answer fans out rather than stranding.
	web.cancel()
	s.dashboardLive(t, false)
	again := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": "dashboard", "to_peer": string(alpha.id), "text": "and now?"}))
	cid2 := again["correlation_id"].(string)
	alpha.waitFrame(func(f map[string]any) bool { return f["correlation_id"] == cid2 })
	decodeBody(t, postJSON(t, s.srv.URL+"/ack", map[string]any{"correlation_id": cid2, "from_peer": string(alpha.id), "message": "done"}))
	if got := s.pushedSurfaces(t, cid2, 1); fmt.Sprint(got) != "[telegram]" {
		t.Fatalf("with the web gone the answer pushed to %v, want the fan-out", got)
	}
}
