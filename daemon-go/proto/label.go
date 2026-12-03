package proto

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// A peer's label is the name a person reads for it, the same on every
// surface (#832; the rules iOS had as PeerName.friendly since #607). Display
// names are made for routing (orchestrator-claude-code,
// repowire-feat-mobile-5c): the coordinating agent reads "Orchestrator" and
// the rest drop their runtime suffix and separators. A label two agents would
// share is not used for either (Labels), so a label never points at the
// wrong agent. Handles and addresses keep the display name.

// runtimeSuffixes are the suffixes the mesh appends to a display name.
var runtimeSuffixes = []string{"-claude-code", "-claude", "-codex", "-opencode", "-pi"}

// FriendlyName is one peer's label, ignoring the rest of the roster: an
// orchestrator reads "Orchestrator"; anyone else has its runtime suffix
// dropped, -, _ and spaces read as spaces, and its first letter upper-cased.
// An empty name stays empty.
func FriendlyName(name string, orchestrator bool) string {
	if orchestrator {
		return "Orchestrator"
	}
	base := name
	lower := strings.ToLower(base)
	for _, suffix := range runtimeSuffixes {
		if strings.HasSuffix(lower, suffix) && len(base) > len(suffix) {
			base = base[:len(base)-len(suffix)]
			break
		}
	}
	words := strings.FieldsFunc(base, func(r rune) bool { return r == '-' || r == '_' || r == ' ' })
	if len(words) == 0 {
		return name
	}
	text := strings.Join(words, " ")
	r, size := utf8.DecodeRuneInString(text)
	return string(unicode.ToUpper(r)) + text[size:]
}

// LabelPeer is one roster entry: the peer's id, its display name, and
// whether it is an orchestrator. A roster is one machine's agents: each
// machine labels only its own, and a viewer on another machine reads them
// through RemoteLabel, whose " on <machine>" keeps them apart from its own.
type LabelPeer struct {
	ID, Name     string
	Orchestrator bool
}

// Label is one peer's label: its text, and whether it fell back to the
// display name because two peers on its machine would have shared it. The
// flag, never a comparison with the name, says so: an agent named "Alice"
// reads "Alice" without having fallen back.
type Label struct {
	Text     string
	FellBack bool
}

// Labels are the roster's labels by peer id. A label two peers would share
// (case-insensitively) falls back to each one's display name; a peer with no
// name has no label.
func Labels(roster []LabelPeer) map[string]Label {
	friendly := make([]string, len(roster))
	counts := map[string]int{}
	for i, p := range roster {
		if p.Name == "" {
			continue
		}
		friendly[i] = FriendlyName(p.Name, p.Orchestrator)
		counts[strings.ToLower(friendly[i])]++
	}
	out := make(map[string]Label, len(roster))
	for i, p := range roster {
		switch {
		case p.Name == "":
		case counts[strings.ToLower(friendly[i])] > 1:
			out[p.ID] = Label{Text: p.Name, FellBack: true}
		default:
			out[p.ID] = Label{Text: friendly[i]}
		}
	}
	return out
}

// RemoteLabel is how a viewer on another machine reads an agent's label:
// "Bob on desk", or name@machine when the label fell back to the name on a
// collision on its own machine. No label, none.
func RemoteLabel(label Label, name, machine string) string {
	switch {
	case label.Text == "" || machine == "":
		return ""
	case label.FellBack:
		return RemoteName(name, machine)
	}
	return label.Text + " on " + machine
}

// RemoteName is an agent's handle as a viewer on another machine reads it:
// name@machine.
func RemoteName(name, machine string) string {
	if name == "" || machine == "" {
		return name
	}
	return name + "@" + machine
}
