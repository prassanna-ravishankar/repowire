package proto

import (
	"strings"
	"testing"
)

// The iOS PeerNameTests, case for case.
func TestFriendlyName(t *testing.T) {
	for _, c := range []struct {
		name         string
		orchestrator bool
		want         string
	}{
		{"orchestrator-claude-code", true, "Orchestrator"},
		{"repowire-3-claude-code", false, "Repowire 3"},
		{"torale-landing-20", false, "Torale landing 20"},
		{"design-repowire-app-icon", false, "Design repowire app icon"},
		{"backend", false, "Backend"},
		{"codex", false, "Codex"},
		{"pim_setup-codex", false, "Pim setup"},
		{"", false, ""},
	} {
		if got := FriendlyName(c.name, c.orchestrator); got != c.want {
			t.Errorf("FriendlyName(%q, %v) = %q, want %q", c.name, c.orchestrator, got, c.want)
		}
	}
}

func TestLabelsFallBackOnACollision(t *testing.T) {
	got := Labels([]LabelPeer{{ID: "a", Name: "api-claude-code"}, {ID: "b", Name: "api-codex"}, {ID: "c", Name: "web-claude-code"}, {ID: "d"}})
	if got["a"] != (Label{"api-claude-code", true}) || got["b"] != (Label{"api-codex", true}) || got["c"] != (Label{Text: "Web"}) {
		t.Fatalf("labels = %v", got)
	}
	if _, ok := got["d"]; ok {
		t.Fatalf("a nameless peer has a label: %v", got)
	}
	two := Labels([]LabelPeer{{ID: "a", Name: "orchestrator-claude-code", Orchestrator: true}, {ID: "b", Name: "review-standby", Orchestrator: true}})
	if two["a"].Text != "orchestrator-claude-code" || two["b"].Text != "review-standby" || !two["a"].FellBack {
		t.Fatalf("two orchestrators = %v", two)
	}
}

// An agent on another machine reads "Bob on desk"; one whose label fell back
// on a collision there keeps name@machine; no label, none.
func TestRemoteLabel(t *testing.T) {
	desk := Labels([]LabelPeer{{ID: "b1", Name: "bob-claude-code"}, {ID: "b2", Name: "bob-codex"}, {ID: "t", Name: "trainer-codex"}, {ID: "o", Name: "orchestrator-claude-code", Orchestrator: true}})
	for id, want := range map[string]string{"b1": "bob-claude-code@desk", "t": "Trainer on desk", "o": "Orchestrator on desk"} {
		name := map[string]string{"b1": "bob-claude-code", "t": "trainer-codex", "o": "orchestrator-claude-code"}[id]
		if got := RemoteLabel(desk[id], name, "desk"); got != want {
			t.Errorf("%s: RemoteLabel = %q, want %q", id, got, want)
		}
	}
	if RemoteLabel(Label{}, "human", "desk") != "" || RemoteLabel(Label{Text: "Bob"}, "bob", "") != "" || RemoteName("bob", "desk") != "bob@desk" {
		t.Fatal("no label, no machine, or the handle")
	}
}

// A display name that already reads as its label has not fallen back: it
// reads "Alice on desk" elsewhere, not Alice@desk.
func TestANameThatIsItsLabelIsNotAFallback(t *testing.T) {
	desk := Labels([]LabelPeer{{ID: "a", Name: "Alice"}, {ID: "w", Name: "web"}})
	if desk["a"] != (Label{Text: "Alice"}) {
		t.Fatalf("Alice = %+v", desk["a"])
	}
	if got := RemoteLabel(desk["a"], "Alice", "desk"); got != "Alice on desk" {
		t.Fatalf("Alice elsewhere = %q", got)
	}
}

func TestTitleLabel(t *testing.T) {
	for _, c := range []struct{ title, want string }{
		{"Отчёт: экспорт в PDF", "Отчёт: экспорт в PDF"},
		{"  Fix   the\tlogin\nflow ", "Fix the login flow"},
		{"zero\u200bwidth\u202e override", "zerowidth override"},
		{"repowire-5c", ""},   // a runtime's default name is an address
		{"backend", ""},       // so is a one-word name
		{"Orchestrator", ""},  // never reads as the coordinating agent
		{"HUMAN", ""},         // nor as the human
		{"Orchestrator.", ""}, // punctuation and spacing do not get past that
		{"( human )", ""},
		{"You!", ""},
		{"Telegram:", ""},
		{"Telegram: approve the plan", "Telegram: approve the plan"}, // a title that only starts so is a title
		{"@telegram says", ""}, // nor as a handle
		{"build@desk", ""},     // nor as another machine's address
		{"repowire-5c@laptop.local", ""},
		{"build@desk@home", "build@desk@home"},                       // two @ are no address
		{"Ping @bob about the deploy", "Ping @bob about the deploy"}, // an @ in a sentence stays
		{"Отчёт@desk", "Отчёт@desk"},                                 // nor are letters outside an address's
		{"", ""},
		{" \n ", ""},
	} {
		if got := TitleLabel(c.title); got != c.want {
			t.Errorf("TitleLabel(%q) = %q, want %q", c.title, got, c.want)
		}
	}
	long := TitleLabel(strings.Repeat("я", 200))
	if n := len([]rune(long)); n != titleLabelMax || !strings.HasSuffix(long, "…") {
		t.Errorf("long title label has %d runes (%q), want %d ending in an ellipsis", n, long, titleLabelMax)
	}
}

func TestLabelsReadTheSessionTitle(t *testing.T) {
	got := Labels([]LabelPeer{
		{ID: "a", Name: "pdf", Title: "Отчёт: экспорт в PDF"},
		{ID: "b", Name: "repowire-5c", Title: "repowire-5c"},
		{ID: "o", Name: "plan-the-week", Title: "Plan the week", Orchestrator: true},
		{ID: "x", Name: "same-title", Title: "Same title"},
		{ID: "y", Name: "same-title-2", Title: "same TITLE"},
	})
	want := map[string]Label{
		"a": {Text: "Отчёт: экспорт в PDF"},
		"b": {Text: "Repowire 5c"},
		"o": {Text: "Orchestrator"},
		"x": {Text: "same-title", FellBack: true},
		"y": {Text: "same-title-2", FellBack: true},
	}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("label of %s = %+v, want %+v", id, got[id], w)
		}
	}
}

func TestLabelKey(t *testing.T) {
	for in, want := range map[string]string{"Orchestrator.": "orchestrator", " Human (me) ": "humanme", "Отчёт № 5": "отчёт5", "…": ""} {
		if got := LabelKey(in); got != want {
			t.Errorf("LabelKey(%q) = %q, want %q", in, got, want)
		}
	}
}
