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

// LabelPeer is one roster entry: the peer's id, its display name, whether it
// is an orchestrator, and its machine when it runs on another machine.
type LabelPeer struct {
	ID, Name, Machine string
	Orchestrator      bool
}

// label is the entry's friendly label, and fallback the name it keeps on a
// collision: an agent on another machine reads "Bob on desk", else
// bob-claude-code@desk.
func (p LabelPeer) label() (label, fallback string) {
	if p.Machine == "" {
		return FriendlyName(p.Name, p.Orchestrator), p.Name
	}
	return FriendlyName(p.Name, false) + " on " + p.Machine, p.Name + "@" + p.Machine
}

// Labels are the roster's labels by peer id. A label two peers would share
// (case-insensitively) falls back to each one's display name; a peer with no
// name has no label.
func Labels(roster []LabelPeer) map[string]string {
	friendly, fallback := make([]string, len(roster)), make([]string, len(roster))
	counts := map[string]int{}
	for i, p := range roster {
		if p.Name == "" {
			continue
		}
		friendly[i], fallback[i] = p.label()
		counts[strings.ToLower(friendly[i])]++
	}
	out := make(map[string]string, len(roster))
	for i, p := range roster {
		switch {
		case p.Name == "":
		case counts[strings.ToLower(friendly[i])] > 1:
			out[p.ID] = fallback[i]
		default:
			out[p.ID] = friendly[i]
		}
	}
	return out
}
