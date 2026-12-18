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
//
// A session that has a title of its own reads by that title instead
// (TitleLabel): the display name is derived from the title and loses its
// case, spaces, punctuation and script on the way.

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
	// Title is the session's own name as its runtime reported it, before it
	// was normalized into the display name. A person reads it as written
	// (TitleLabel); the display name stays the address.
	Title string
}

// titleLabelMax bounds a label taken from a session title, in runes.
const titleLabelMax = 80

// reservedLabels are labels no session title may claim, as label keys
// (LabelKey): they read as the coordinating agent, or as the human and its
// surfaces ("You" is how every surface names the human). The human's own name
// is reserved by the caller, which knows it.
var reservedLabels = map[string]bool{"orchestrator": true, "human": true, "you": true, "dashboard": true, "telegram": true, "slack": true}

// LabelKey reduces a label to its lower-cased letters and digits, so two
// labels that differ only in case, spacing or punctuation ("Orchestrator.",
// "ORCHESTRATOR", " orchestrator ") compare equal.
func LabelKey(label string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, label)
}

// TitleLabel is the label a session title gives, or "" when the label should
// come from the display name instead. Whitespace runs collapse to one space,
// control and other non-printing runes are dropped, and the text is cut to
// titleLabelMax runes. A title that is already an address (only letters,
// digits, '.', '_' and '-' of ASCII, as a runtime's default session name is)
// keeps reading through FriendlyName. A title that starts like a handle, that
// reads as another machine's address (build@desk, the name@machine shape a
// person could copy as a destination), or whose letters and digits alone read
// as the orchestrator or the human ("Orchestrator.", "(human)"), gives no
// label.
func TitleLabel(title string) string {
	text := strings.Join(strings.FieldsFunc(title, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	text = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, text)
	text = strings.TrimSpace(text)
	if text == "" || strings.HasPrefix(text, "@") || reservedLabels[LabelKey(text)] {
		return ""
	}
	if isAddress(text) {
		return ""
	}
	if name, machine, ok := strings.Cut(text, "@"); ok && isAddress(name) && isAddress(machine) {
		return ""
	}
	if runes := []rune(text); len(runes) > titleLabelMax {
		text = strings.TrimSpace(string(runes[:titleLabelMax-1])) + "…"
	}
	return text
}

// isAddress says whether text is one word of the characters an address is
// made of: ASCII letters and digits, '.', '_' and '-'.
func isAddress(text string) bool {
	if text == "" {
		return false
	}
	for _, r := range text {
		if !(r == '.' || r == '_' || r == '-' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')) {
			return false
		}
	}
	return true
}

// friendlyLabel is one peer's label before collisions: its session title
// when that reads as a title, else its display name made friendly. An
// orchestrator always reads "Orchestrator".
func friendlyLabel(p LabelPeer) string {
	if !p.Orchestrator {
		if text := TitleLabel(p.Title); text != "" {
			return text
		}
	}
	return FriendlyName(p.Name, p.Orchestrator)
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
		friendly[i] = friendlyLabel(p)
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
