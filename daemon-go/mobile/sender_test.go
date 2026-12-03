package mobile

import "testing"

// An agent on another machine with no name recorded reads "an agent on
// <machine>" in every bridge line, from the daemon's remote parts.
func TestSenderOfANamelessRemoteAgent(t *testing.T) {
	remote := map[string]any{"machine": "build-box", "peer_id": "p-9", "address": "p-9@build-box"}
	item := map[string]any{"kind": "ask", "from": "", "from_remote": remote, "text": "ship?", "created_at": "2026-12-02T22:00:00Z"}
	if got := inboxHeader(item); got != "❓ an agent on build-box" {
		t.Fatalf("telegram header = %q", got)
	}
	if got := slackInboxHeader(item); got != ":question: *an agent on build-box*" {
		t.Fatalf("slack header = %q", got)
	}
	if got := inboxLine(item); got[:len("• an agent on build-box (")] != "• an agent on build-box (" {
		t.Fatalf("inbox line = %q", got)
	}
	named := map[string]any{"kind": "ask", "from": "bob@build-box", "from_remote": remote}
	if got := inboxHeader(named); got != "❓ @bob@build-box" {
		t.Fatalf("named header = %q", got)
	}
	if got := senderLabel("", "", nil); got != "an agent" {
		t.Fatalf("unknown = %q", got)
	}
}

// A label, when the daemon gives one, is how lists and titles name the
// sender (#832).
func TestSenderLabelPrefersTheLabel(t *testing.T) {
	item := map[string]any{"kind": "ask", "from": "repowire-3-claude-code", "from_label": "Repowire 3"}
	if got := inboxHeader(item); got != "❓ Repowire 3" {
		t.Fatalf("telegram header = %q", got)
	}
	if got := slackInboxHeader(item); got != ":question: *Repowire 3*" {
		t.Fatalf("slack header = %q", got)
	}
	if got := senderLabel("", "bob", nil); got != "@bob" {
		t.Fatalf("no label = %q", got)
	}
}
