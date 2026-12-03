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
	if got["a"] != "api-claude-code" || got["b"] != "api-codex" || got["c"] != "Web" {
		t.Fatalf("labels = %v", got)
	}
	if _, ok := got["d"]; ok {
		t.Fatalf("a nameless peer has a label: %v", got)
	}
	two := Labels([]LabelPeer{{ID: "a", Name: "orchestrator-claude-code", Orchestrator: true}, {ID: "b", Name: "review-standby", Orchestrator: true}})
	if two["a"] != "orchestrator-claude-code" || two["b"] != "review-standby" {
		t.Fatalf("two orchestrators = %v", two)
	}
}

// An agent on another machine reads "Bob on desk"; on a collision it keeps
// name@machine. Its machine never makes it an orchestrator label.
func TestRemoteLabels(t *testing.T) {
	got := Labels([]LabelPeer{{ID: "r1", Name: "bob-claude-code", Machine: "desk"}, {ID: "r2", Name: "bob-codex", Machine: "desk"}, {ID: "r3", Name: "api-pi", Machine: "vm"}, {ID: "l", Name: "api-claude-code"}})
	if got["r1"] != "bob-claude-code@desk" || got["r2"] != "bob-codex@desk" || got["r3"] != "Api on vm" || got["l"] != "Api" {
		t.Fatalf("labels = %v", got)
	}
}
