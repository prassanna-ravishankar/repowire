package cli

import (
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/repowire/repowire/daemon-go/proto"
	"golang.org/x/term"
)

func printPeers(result map[string]any) {
	width := 0
	if term.IsTerminal(int(os.Stdout.Fd())) {
		width, _, _ = term.GetSize(int(os.Stdout.Fd()))
	}
	renderPeers(os.Stdout, result, width)
}

// renderPeers keeps redirected output stable TSV while making interactive
// output fit the current terminal instead of emitting one enormous row.
func renderPeers(w io.Writer, result map[string]any, width int) {
	peers := anySlice(result["peers"])
	if width <= 0 {
		fmt.Fprintln(w, "peer_id\tname\tproject\tcircle\trole\tstatus\tpath\tbackend\tturn_state\tmodel\tsource\tinitiator\taddressable\tparent_peer_id\thandover_pending_since\tlabel")
		for _, raw := range peers {
			p, _ := raw.(map[string]any)
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%t\t%s\t%s\t%s\n", peerField(p, "peer_id"), peerName(p), peerProject(p), peerField(p, "circle"), peerField(p, "role"), peerField(p, "status"), peerField(p, "path"), peerField(p, "backend"), peerField(p, "turn_state"), peerField(p, "model"), peerField(p, "source"), peerField(p, "initiator"), peerAddressable(p), peerField(p, "parent_peer_id"), peerField(p, "handover_pending_since"), peerField(p, "label"))
		}
		return
	}
	if len(peers) == 0 {
		fmt.Fprintln(w, "No peers.")
		return
	}

	if width < 96 {
		for i, raw := range peers {
			p, _ := raw.(map[string]any)
			if i > 0 {
				fmt.Fprintln(w)
			}
			fmt.Fprintln(w, truncate(peerName(p)+"  "+peerField(p, "status")+peerOriginTag(p), width))
			writePeerLabel(w, p, width)
			fmt.Fprintln(w, truncate("  "+strings.Join(nonempty(peerRole(p), peerField(p, "backend"), peerField(p, "circle"), peerProject(p)), " · "), width))
			fmt.Fprintln(w, truncate("  "+peerField(p, "peer_id")+"  "+peerField(p, "path"), width))
		}
		return
	}

	columns := []int{24, 9, 12, 13, 16, 18}
	if width < 120 {
		columns = []int{22, 9, 12, 12, width - 63}
		writePeerRow(w, columns, "NAME", "STATUS", "ROLE", "BACKEND", "CIRCLE")
		for _, raw := range peers {
			p, _ := raw.(map[string]any)
			writePeerRow(w, columns, peerName(p), peerField(p, "status"), peerRole(p), peerField(p, "backend"), peerField(p, "circle")+peerOriginTag(p))
			writePeerLabel(w, p, width)
		}
		return
	}
	columns[5] += width - 102
	writePeerRow(w, columns, "NAME", "STATUS", "ROLE", "BACKEND", "CIRCLE", "PROJECT / PATH")
	for _, raw := range peers {
		p, _ := raw.(map[string]any)
		location := strings.TrimSpace(peerProject(p) + "  " + peerField(p, "path") + peerOriginTag(p))
		writePeerRow(w, columns, peerName(p), peerField(p, "status"), peerRole(p), peerField(p, "backend"), peerField(p, "circle"), location)
		writePeerLabel(w, p, width)
	}
}

// writePeerLabel prints, under a peer's row, the name a person reads for it
// (the daemon's label) when that is a session title rather than the address
// made friendly: the NAME column stays the address used to reach the peer.
func writePeerLabel(w io.Writer, p map[string]any, width int) {
	label := peerField(p, "label")
	if label == "" || label == peerName(p) || label == proto.FriendlyName(peerName(p), peerField(p, "role") == "orchestrator") {
		return
	}
	fmt.Fprintln(w, truncate("  └ "+label, width))
}

// peerRole defaults to agent: the daemon fills the role on registration, so
// an empty value only appears for pre-role records.
func peerRole(p map[string]any) string { return first(peerField(p, "role"), "agent") }

// peerAddressable reads the flattened provenance field; a peer that never
// declared one is addressable.
func peerAddressable(p map[string]any) bool {
	if value, ok := p["addressable"].(bool); ok {
		return value
	}
	return true
}

// peerOriginTag marks rows a reader would otherwise mistake for a normal
// agent: a thread that cannot take input, a runtime-internal thread, or a
// sub-agent, with its nickname when the runtime gave it one; and a peer whose
// new ws-hook has not taken over from the old one (#1399).
func peerOriginTag(p map[string]any) string {
	var parts []string
	if peerField(p, "handover_pending_since") != "" {
		parts = append(parts, "hook-handover-stalled")
	}
	if !peerAddressable(p) {
		parts = append(parts, "no-input")
	}
	switch peerField(p, "initiator") {
	case "system":
		parts = append(parts, "system")
	case "agent":
		parts = append(parts, "sub-agent")
	}
	if meta, _ := p["metadata"].(map[string]any); meta != nil {
		if nickname, _ := meta["agent_nickname"].(string); nickname != "" {
			parts = append(parts, nickname)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return " [" + strings.Join(parts, " ") + "]"
}

func writePeerRow(w io.Writer, widths []int, values ...string) {
	for i, value := range values {
		if i > 0 {
			fmt.Fprint(w, "  ")
		}
		value = truncate(value, widths[i])
		if i < len(values)-1 {
			fmt.Fprintf(w, "%-*s", widths[i], value)
		} else {
			fmt.Fprint(w, value)
		}
	}
	fmt.Fprintln(w)
}

func truncate(value string, width int) string {
	if width <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= width {
		return value
	}
	if width == 1 {
		return "…"
	}
	return string(runes[:width-1]) + "…"
}

func nonempty(values ...string) []string {
	out := values[:0]
	for _, value := range values {
		if value != "" {
			out = append(out, value)
		}
	}
	return out
}

func peerName(p map[string]any) string {
	return first(peerField(p, "display_name"), peerField(p, "name"))
}
func peerField(p map[string]any, key string) string { return stringValue(p, key) }
func peerProject(p map[string]any) string {
	if meta, ok := p["metadata"].(map[string]any); ok {
		return stringValue(meta, "project")
	}
	return ""
}

// renderMachinePeers is `peer list --all-machines`: every machine's agents,
// MACHINE first with the ids `repowire machines` prints, and another
// machine's agents by name@machine (their display_name). Machines that could not be read are
// named after the rows, in the web's words.
func renderMachinePeers(w io.Writer, result map[string]any) {
	peers := anySlice(result["peers"])
	if len(peers) == 0 {
		fmt.Fprintln(w, "No peers.")
	} else {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "MACHINE\tNAME\tSTATUS\tROLE\tBACKEND\tCIRCLE\tPEER_ID")
		for _, raw := range peers {
			p, _ := raw.(map[string]any)
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", peerField(p, "machine"), peerName(p), peerField(p, "status"), peerRole(p), peerField(p, "backend"), peerField(p, "circle")+peerOriginTag(p), peerField(p, "peer_id"))
		}
		_ = tw.Flush()
	}
	if partial := stringList(result["partial"]); len(partial) > 0 {
		// The CLI keeps no last read, so it says they are missing; the
		// clients, which keep one, say "they show as last read".
		fmt.Fprintf(w, "\nCould not read the agents on %s just now; they're not listed.\n", joinAnd(partial))
	}
	if stringValue(result, "relay_error") != "" {
		fmt.Fprintln(w, "\n"+relayNotAnswering)
	}
}

// joinAnd lists names as every surface does: "a", "a and b", "a, b and c"
// (no Oxford comma).
func joinAnd(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}
