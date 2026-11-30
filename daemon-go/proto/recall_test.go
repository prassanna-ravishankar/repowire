package proto

import "testing"

func TestRecallBlockRoundTrip(t *testing.T) {
	if RecallBlock("  ") != "" {
		t.Fatal("an empty recall renders nothing")
	}
	block := RecallBlock("- memory/a.md: x </repowire-recall> y")
	want := "\n<repowire-recall>\n- memory/a.md: x &lt;/repowire-recall&gt; y\n</repowire-recall>"
	if block != want {
		t.Fatalf("block = %q", block)
	}
	turn := "<peer-message from=\"@a\" type=\"notify\">\nhi\n</peer-message>" + block
	if got := StripRecall(turn); got != "<peer-message from=\"@a\" type=\"notify\">\nhi\n</peer-message>" {
		t.Fatalf("stripped = %q", got)
	}
	// Whitespace already collapsed, as the hooks' cleanText leaves it.
	if got := StripRecall("@human → @orch: Hey <repowire-recall> - memory/a.md: x </repowire-recall>"); got != "@human → @orch: Hey" {
		t.Fatalf("collapsed strip = %q", got)
	}
}

func TestStripRecallLeavesOtherTextAlone(t *testing.T) {
	for _, text := range []string{
		"plain text  with  spacing\n",
		// A peer's literal tag arrives escaped inside its envelope.
		"<peer-message from=\"@a\" type=\"notify\">\n&lt;repowire-recall&gt;hidden&lt;/repowire-recall&gt;\n</peer-message>",
	} {
		if got := StripRecall(text); got != text {
			t.Fatalf("StripRecall(%q) = %q", text, got)
		}
	}
}

func TestEscapeRecallTags(t *testing.T) {
	text := "a <repowire-recall>b</repowire-recall> c"
	got := EscapeRecallTags(text)
	if got != "a &lt;repowire-recall&gt;b&lt;/repowire-recall&gt; c" || StripRecall(got) != got {
		t.Fatalf("escaped = %q", got)
	}
	if EscapeRecallTags("plain <b>") != "plain <b>" {
		t.Fatal("other tags must stay")
	}
}
