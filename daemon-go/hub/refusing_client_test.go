package hub

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

// A hooks-only session (its ws-hook reports receipts but has no native inbox:
// Claude Code before 2.1.224, Codex without App Server) refuses every frame.
// Its mail is never handed to that socket, live or replayed at a turn end,
// where the row would be deleted and the refusal would lose it: it waits in
// the queue for the session's Stop drain. A client that takes frames without
// receipts (OpenCode, Pi) still gets its queue replayed at the turn end.
func TestRefusingClientMailWaitsForItsStop(t *testing.T) {
	s := newInboxStack(t)
	ctx := context.Background()
	hook := s.connect(t, map[string]any{"display_name": "hookonly", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/hookonly", "capabilities": []string{proto.CapDeliveryReceipts}}, nil)
	hook.mu.Lock()
	hook.ack = func(map[string]any) string { return "failed" } // as the real ws-hook without an inbox
	hook.mu.Unlock()
	plugin := s.connect(t, map[string]any{"display_name": "plugin", "circle": "1", "backend": "opencode", "role": "agent", "path": "/work/plugin"}, nil)
	sender := s.connect(t, map[string]any{"display_name": "sender", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/sender"}, nil)
	name := func(peer *wsClient) proto.DisplayName {
		p, _ := s.h.reg.GetPeer(peer.id)
		return p.DisplayName
	}
	update := func(peer *wsClient, status, turn string) {
		t.Helper()
		decodeBody(t, postJSON(t, s.srv.URL+"/session/update", map[string]any{"peer_name": string(name(peer)), "status": status, "turn_state": turn}))
	}
	notify := func(to *wsClient, text string) {
		t.Helper()
		decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(sender.id), "to_peer": string(to.id), "text": text}))
	}
	queued := func(peer *wsClient) int {
		t.Helper()
		rows, err := s.store.ListDeliveries(ctx, string(peer.id), 100, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}
	handed := func(peer *wsClient, text string) int {
		return len(peer.framesWhere(func(f map[string]any) bool { s, _ := f["text"].(string); return strings.Contains(s, text) }))
	}

	// Idle, and between turns (finding 2): both wait in the queue.
	notify(hook, "while idle")
	update(hook, "busy", "working")
	notify(hook, "while busy")
	update(hook, "online", "idle") // the turn-end replay
	time.Sleep(200 * time.Millisecond)
	if n := handed(hook, "while"); n != 0 {
		t.Fatalf("a refusing client was handed %d frames", n)
	}
	if n := queued(hook); n != 2 {
		t.Fatalf("queued for the hook-only session = %d, want 2", n)
	}
	// The sender is told the mail waits for the session's turn end.
	sent, err := s.h.sendMail(ctx, s.mcpDel, SendRequest{FromPeer: string(sender.id), To: string(hook.id), Message: "while away"})
	if err != nil {
		t.Fatal(err)
	}
	line := sendToolResult(sent)
	if !strings.Contains(line, " queued: @"+string(name(hook))+" receives it at its next turn end (no native inbox; upgrade Claude Code to 2.1.224 or newer)") {
		t.Fatalf("send result = %q", line)
	}
	if plain := mailLine(MailDelivery{To: "plugin", MessageID: "msg-1", State: "queued"}); plain != "msg-1 to @plugin (queued)" {
		t.Fatalf("other recipients keep the plain line: %q", plain)
	}
	if refused := mailLine(MailDelivery{To: "plugin", MessageID: "msg-2", State: "not_delivered", Note: "prompt refused; it stays unread in their inbox"}); refused != "msg-2 to @plugin not delivered: prompt refused; it stays unread in their inbox" {
		t.Fatalf("a refused send reads as not delivered: %q", refused)
	}
	// Its Stop drain takes them.
	resp, err := http.Get(s.srv.URL + "/deliveries/pending?peer_id=" + url.QueryEscape(string(hook.id)))
	if err != nil {
		t.Fatal(err)
	}
	drained := decodeBody(t, resp)
	if got, _ := drained["deliveries"].([]any); len(got) != 3 {
		t.Fatalf("Stop drain = %v", drained)
	}
	if n := queued(hook); n != 0 {
		t.Fatalf("left after the Stop drain = %d", n)
	}

	// A client that takes frames gets its busy-time mail at the turn end.
	update(plugin, "busy", "working")
	notify(plugin, "plugin mail")
	if n := queued(plugin); n != 1 {
		t.Fatalf("queued for the busy plugin = %d", n)
	}
	update(plugin, "online", "idle")
	plugin.waitFrame(func(f map[string]any) bool { s, _ := f["text"].(string); return strings.Contains(s, "plugin mail") })
	if n := queued(plugin); n != 0 {
		t.Fatalf("left after the plugin's replay = %d", n)
	}
}

// A reminder the session refused is not recorded as sent: it goes again at
// the next turn end, and once accepted, never again (finding 4).
func TestRefusedReminderRetriedAtTheNextTurnEnd(t *testing.T) {
	s := newInboxStack(t)
	ctx := context.Background()
	holder := s.connect(t, map[string]any{"display_name": "holder", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/holder", "capabilities": []string{proto.CapDeliveryReceipts, proto.CapRuntimeInbox}}, nil)
	var refusals atomic.Int32
	holder.mu.Lock()
	holder.ack = func(f map[string]any) string {
		if f["from_peer"] == reminderSender && refusals.Add(1) == 1 {
			return "failed"
		}
		return "accepted"
	}
	holder.mu.Unlock()
	asker := s.connect(t, map[string]any{"display_name": "asker", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/asker"}, nil)
	body := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(asker.id), "to_peer": string(holder.id), "text": "which region?",
		"question": map[string]any{"kind": "choice", "options": []any{map[string]any{"id": "eu", "title": "EU"}}}}))
	cid, _ := body["correlation_id"].(string)
	reminders := func() int {
		return len(holder.framesWhere(func(f map[string]any) bool { return f["from_peer"] == reminderSender }))
	}
	turn := func(want int) {
		t.Helper()
		time.Sleep(5 * time.Millisecond)
		status := func(st proto.PeerStatus, ts proto.TurnState) {
			if err := s.h.reg.ReportStatus(ctx, holder.id, &st, &ts); err != nil {
				t.Fatal(err)
			}
		}
		status(proto.StatusBusy, proto.TurnWorking)
		status(proto.StatusOnline, proto.TurnIdle)
		deadline := time.Now().Add(3 * time.Second)
		for reminders() < want && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(200 * time.Millisecond)
		if n := reminders(); n != want {
			t.Fatalf("reminders = %d, want %d", n, want)
		}
	}
	turn(1) // refused
	if s.h.reminded(ctx, cid) {
		t.Fatal("a refused reminder was recorded as sent")
	}
	turn(2) // retried, accepted
	if !s.h.reminded(ctx, cid) {
		t.Fatal("the accepted reminder was not recorded")
	}
	turn(2) // never a third
}
