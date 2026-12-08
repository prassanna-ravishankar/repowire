package hub

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket/wsjson"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// A peer that ends a whole turn still holding a structured question gets one
// reminder by mail, never a second; a plain ask is mail and is not reminded,
// and an idle report with no turn behind it reminds of nothing.
func TestOpenQuestionRemindedOnceAfterATurn(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	ctx := context.Background()
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)
	ask := func(body map[string]any) {
		t.Helper()
		body["from_peer"], body["to_peer"] = string(beta.id), string(alpha.id)
		decodeBody(t, postJSON(t, s.srv.URL+"/ask", body))
	}
	ask(map[string]any{"text": "which region?", "question": map[string]any{"kind": "choice", "options": []any{map[string]any{"id": "eu", "title": "EU"}}}})
	ask(map[string]any{"text": "plain mail ask"})
	reminders := func() []map[string]any {
		return alpha.framesWhere(func(f map[string]any) bool { return f["from_peer"] == reminderSender })
	}
	busy, online, working, idle := proto.StatusBusy, proto.StatusOnline, proto.TurnWorking, proto.TurnIdle
	report := func(status *proto.PeerStatus, turn *proto.TurnState) {
		t.Helper()
		if err := s.h.reg.ReportStatus(ctx, alpha.id, status, turn); err != nil {
			t.Fatal(err)
		}
	}
	settle := func() { time.Sleep(200 * time.Millisecond) }

	report(&online, &idle) // no turn behind it
	settle()
	if n := len(reminders()); n != 0 {
		t.Fatalf("reminded with no turn: %d", n)
	}

	time.Sleep(5 * time.Millisecond) // the turn starts after the asks
	report(&busy, &working)
	report(&online, &idle)
	frame := alpha.waitFrame(func(f map[string]any) bool { return f["from_peer"] == reminderSender })
	text, _ := frame["text"].(string)
	if !strings.Contains(text, "Still open, from @beta-claude-code: which region?") || !strings.Contains(text, `reply("msg-`) || strings.Contains(text, "plain mail") {
		t.Fatalf("reminder = %q", text)
	}

	report(&busy, &working)
	report(&online, &idle)
	settle()
	if n := len(reminders()); n != 1 {
		t.Fatalf("reminders = %d, want exactly one", n)
	}
}

// A daemon that restarts mid-turn loses its turn starts (#1019). The Codex
// bridge reconnects as the same peer and reports the turn in flight
// (codexbridge turnReport), so the new daemon reminds at that turn's end of a
// question held from before it.
func TestOpenQuestionRemindedAfterARestartMidTurn(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	ctx := context.Background()
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "codex", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)
	decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(beta.id), "to_peer": string(alpha.id), "text": "which region?",
		"question": map[string]any{"kind": "choice", "options": []any{map[string]any{"id": "eu", "title": "EU"}}}}))
	time.Sleep(5 * time.Millisecond) // the turn starts after the question
	busy, working := proto.StatusBusy, proto.TurnWorking
	if err := s.h.reg.ReportStatus(ctx, alpha.id, &busy, &working); err != nil {
		t.Fatal(err)
	}

	// The restart: the turn starts are gone and the bridge's socket drops.
	s.h.reminders.mu.Lock()
	s.h.reminders.turnStart = map[proto.PeerID]time.Time{}
	s.h.reminders.mu.Unlock()
	_ = alpha.conn.CloseNow()
	time.Sleep(100 * time.Millisecond)

	// The bridge reconnects as itself and reports its turn, then ends it.
	again := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "codex", "role": "agent", "path": "/work/alpha", "peer_id": string(alpha.id)}, nil)
	if again.id != alpha.id {
		t.Fatalf("reconnected as %s, want %s", again.id, alpha.id)
	}
	for _, frame := range []map[string]any{
		{"type": "status", "status": "busy", "turn_state": "working"},
		{"type": "status", "status": "online", "turn_state": "idle"},
	} {
		if err := wsjson.Write(ctx, again.conn, frame); err != nil {
			t.Fatal(err)
		}
	}
	frame := again.waitFrame(func(f map[string]any) bool { return f["from_peer"] == reminderSender })
	if text, _ := frame["text"].(string); !strings.Contains(text, "which region?") {
		t.Fatalf("reminder = %q", text)
	}
}
