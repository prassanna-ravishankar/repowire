package proto

import "testing"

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
