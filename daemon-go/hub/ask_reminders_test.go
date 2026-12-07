package hub

import (
	"context"
	"strings"
	"testing"
	"time"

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
