package proto

import "testing"

func TestUnwrapClaudeChannel(t *testing.T) {
	for _, c := range []struct {
		name, in, want string
		ok             bool
	}{
		{"with meta attributes", "<channel source=\"repowire\" chat_id=\"c1\">\n@human → @me: hi\n</channel>", "@human → @me: hi", true},
		{"a multi-line body and the recall block", "<channel source=\"repowire\">\nline one\nline two" + RecallBlock("- a") + "\n</channel>", "line one\nline two", true},
		{"a body that mentions </channel>", "<channel source=\"x\">\nsee </channel> here\n</channel>", "see </channel> here", true},
		{"not a channel turn", "plain text", "", false},
		{"text after the element", "<channel source=\"x\">\nhi\n</channel> trailing", "", false},
	} {
		got, ok := UnwrapClaudeChannel(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("%s: got %q, %v; want %q, %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestSplitAskHint(t *testing.T) {
	ack := WithAskHint("ship it", AskHint("ask-1", false))
	if body, cid, ok := SplitAskHint(ack); !ok || body != "ship it" || cid != "ask-1" {
		t.Fatalf("ack hint: %q %q %v", body, cid, ok)
	}
	answer := WithAskHint("pick", AskHint("ask-2", true))
	if body, cid, ok := SplitAskHint(answer); !ok || body != "pick" || cid != "ask-2" {
		t.Fatalf("answer hint: %q %q %v", body, cid, ok)
	}
	for _, text := range []string{
		"no hint here",
		"quoted ↳ ack(\"x\"), ack(\"x\", \"reply\"), or decline(\"x\", \"reason\") mid-line",
		"text\n↳ ack(\"a\"), ack(\"b\", \"reply\"), or decline(\"a\", \"reason\")",
		ack + "\nmore after",
	} {
		if body, _, ok := SplitAskHint(text); ok || body != text {
			t.Errorf("%q split as %q", text, body)
		}
	}
}
