package cli

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// runInbox reads and answers the human inbox from the terminal. Read and
// replied state is shared with every other surface (Telegram, dashboard).
func runInbox(argv []string) int {
	if len(argv) == 0 {
		argv = []string{"list"}
	}
	c, err := newClient()
	if err != nil {
		return fatal(err)
	}
	return inboxCommand(c, argv)
}

func inboxCommand(c *client, argv []string) int {
	a := parse(argv[1:], "all", "json", "needs")
	switch argv[0] {
	case "list":
		if a.bool("json") || a.bool("all") || a.string("cursor", "") != "" || a.string("limit", "") != "" {
			// One plain list, as before: everything with --all, else unread.
			q := url.Values{}
			if !a.bool("all") {
				q.Set("unread", "1")
			}
			if a.bool("needs") {
				q = url.Values{"needs_reply": {"1"}}
			}
			addQuery(q, "limit", a.string("limit", ""))
			addQuery(q, "cursor", a.string("cursor", ""))
			result, err := c.request(http.MethodGet, pathQuery("/inbox", q), nil)
			if err != nil {
				return fatal(err)
			}
			if a.bool("json") {
				printJSON(result)
				return 0
			}
			return printInbox(result, "", nil)
		}
		// The Inbox as every surface shows it: what needs you first (every
		// open ask, unpaged), then what is unread (#762 item 9).
		open, err := c.request(http.MethodGet, "/inbox?needs_reply=1", nil)
		if err != nil {
			return fatal(err)
		}
		for _, line := range quietLines(open["surfaces"]) {
			fmt.Println(line)
		}
		needs := anySlice(open["items"])
		shown := map[string]bool{}
		if len(needs) > 0 {
			fmt.Printf("%d need you:\n", len(needs))
			for _, raw := range needs {
				item, _ := raw.(map[string]any)
				shown[stringValue(item, "id")] = true
				fmt.Println(inboxLine(item))
			}
		}
		if a.bool("needs") {
			if len(needs) == 0 {
				fmt.Println("nothing needs you")
			}
			return 0
		}
		unread, err := c.request(http.MethodGet, "/inbox?unread=1&limit=50", nil)
		if err != nil {
			return fatal(err)
		}
		if len(needs) > 0 {
			fmt.Println()
		}
		return printInbox(unread, "unread:", shown)
	case "send":
		// A message to the orchestrator, or to @peer: tracked until it is
		// answered, like a send from any other surface.
		if len(a.pos) < 1 {
			return usage("inbox send [@PEER] TEXT")
		}
		body := map[string]any{"surface": "cli", "idempotency_key": cliKey()}
		words := a.pos
		if strings.HasPrefix(words[0], "@") {
			body["to"] = strings.TrimPrefix(words[0], "@")
			words = words[1:]
		}
		if len(words) == 0 {
			return usage("inbox send [@PEER] TEXT")
		}
		body["text"] = strings.Join(words, " ")
		result, err := c.request(http.MethodPost, "/conversation", body)
		if err != nil {
			return fatal(err)
		}
		fmt.Printf("sent %s (conversation %s)\n", stringValue(result, "correlation_id"), stringValue(result, "peer"))
		if w := stringValue(result, "warning"); w != "" {
			fmt.Printf("warning: %s\n", w)
		}
		return 0
	case "forward", "fwd":
		if len(a.pos) < 2 || !strings.HasPrefix(a.pos[1], "@") {
			return usage("inbox forward ITEM_ID @PEER [NOTE]")
		}
		body := map[string]any{"surface": "cli", "idempotency_key": cliKey(), "forward": a.pos[0], "to": strings.TrimPrefix(a.pos[1], "@")}
		if len(a.pos) > 2 {
			body["text"] = strings.Join(a.pos[2:], " ")
		}
		result, err := c.request(http.MethodPost, "/conversation", body)
		if err != nil {
			return fatal(err)
		}
		fmt.Printf("forwarded (%s) %s\n", stringValue(result, "forwarded"), stringValue(result, "correlation_id"))
		if w := stringValue(result, "warning"); w != "" {
			fmt.Printf("warning: %s\n", w) // uncertain delivery: do not forward again
		}
		return 0
	case "show":
		if len(a.pos) < 1 {
			return usage("inbox show ITEM_ID [--json]")
		}
		item, err := c.request(http.MethodGet, "/inbox/"+url.PathEscape(a.pos[0]), nil)
		if err != nil {
			return fatal(err)
		}
		if a.bool("json") {
			printJSON(item)
			return 0
		}
		fmt.Println(inboxLine(item))
		fmt.Println(stringValue(item, "text"))
		if w := stringValue(item, "delivery_warning"); w != "" {
			fmt.Printf("warning: %s\n", w)
		}
		for _, raw := range anySlice(item["pushes"]) {
			push, _ := raw.(map[string]any)
			fmt.Printf("  %s: %s %s\n", stringValue(push, "surface"), stringValue(push, "status"), stringValue(push, "error_class"))
		}
		return 0
	case "read":
		if len(a.pos) < 1 {
			return usage("inbox read ITEM_ID")
		}
		if _, err := c.request(http.MethodPost, "/inbox/"+url.PathEscape(a.pos[0])+"/read", map[string]any{"surface": "cli"}); err != nil {
			return fatal(err)
		}
		fmt.Println("read", a.pos[0])
		return 0
	case "reply":
		option := a.string("option", "")
		if len(a.pos) < 1 || (len(a.pos) < 2 && option == "") {
			return usage("reply ITEM_ID TEXT | reply ITEM_ID --option ID [TEXT]")
		}
		body := map[string]any{"surface": "cli", "text": strings.Join(a.pos[1:], " ")}
		if option != "" {
			body["option_id"] = option
		}
		result, err := c.request(http.MethodPost, "/inbox/"+url.PathEscape(a.pos[0])+"/reply", body)
		if err != nil {
			return fatal(err)
		}
		if a.bool("json") {
			printJSON(result)
			return 0
		}
		fmt.Printf("%s %s\n", replyOutcome(stringValue(result, "action")), stringValue(result, "correlation_id"))
		if w := stringValue(result, "warning"); w != "" {
			// Uncertain delivery: do not resend. The sent item is where
			// to check it again (inbox read --human --peek ID) (#1441).
			if item := stringValue(result, "sent_item"); item != "" {
				w += " (" + item + ")"
			}
			fmt.Printf("warning: %s\n", w)
		}
		return 0
	}
	return usage("inbox [list|show|read|reply|send|forward]")
}

// quietLines says which surfaces are in quiet hours and how many items wait
// for each (#476), one line per surface, sorted.
func quietLines(raw any) []string {
	surfaces, _ := raw.(map[string]any)
	var lines []string
	for name, v := range surfaces {
		s, _ := v.(map[string]any)
		if quiet, _ := s["quiet"].(bool); !quiet {
			continue
		}
		line := name + ": quiet hours"
		if until, err := time.Parse(time.RFC3339, stringValue(s, "quiet_until")); err == nil {
			line += " until " + until.Local().Format("15:04")
		}
		if held, ok := s["held"].(float64); ok {
			line += fmt.Sprintf(" (%d held)", int(held))
		}
		lines = append(lines, line)
	}
	sort.Strings(lines)
	return lines
}

// printInbox prints a list of items under title, skipping ids already shown.
func printInbox(result map[string]any, title string, shown map[string]bool) int {
	var lines []string
	for _, raw := range anySlice(result["items"]) {
		item, _ := raw.(map[string]any)
		if !shown[stringValue(item, "id")] {
			lines = append(lines, inboxLine(item))
		}
	}
	switch {
	case len(lines) == 0 && len(shown) == 0:
		fmt.Println("inbox empty")
	case len(lines) > 0:
		if title != "" {
			fmt.Println(title)
		}
		for _, line := range lines {
			fmt.Println(line)
		}
	}
	printOlderHint(result)
	return 0
}

// inboxLine is one item: a mark (• unread, ↩ answered), its id, kind and
// sender, its text, how it closed when it closed without the human
// ("withdrawn by @x", "expired", ...), as every surface labels it, and an
// uncertain delivery.
func inboxLine(item map[string]any) string {
	mark := "•"
	if item["replied"] == true {
		mark = "↩"
	} else if item["read"] == true {
		mark = " "
	}
	text := strings.ReplaceAll(stringValue(item, "text"), "\n", " ")
	if len([]rune(text)) > 80 {
		text = string([]rune(text)[:79]) + "…"
	}
	line := fmt.Sprintf("%s %s  %-9s @%s  %s", mark, stringValue(item, "id"), itemKind(stringValue(item, "kind")), stringValue(item, "from"), text)
	if closing := closingLabel(item); closing != "" {
		line += "  [" + closing + "]"
	}
	if stringValue(item, "delivery") == "uncertain" {
		// It may not have arrived: its own warning says which delivery and
		// what not to do again (#1441).
		line += "  [" + first(stringValue(item, "delivery_warning"), "uncertain: do not resend") + "]"
	}
	return line
}

// itemKind is an item's kind in the words the other surfaces use: a
// notify is a message and an answer a reply.
func itemKind(kind string) string {
	switch kind {
	case "notify":
		return "message"
	case "answer":
		return "reply"
	}
	return kind
}

// replyOutcome says what a reply did, in words: it answered the open ask,
// was sent as a new message, or (empty text) marked the item read.
func replyOutcome(action string) string {
	switch action {
	case "acked", "answered":
		return "answered"
	case "asked": // a daemon before #798 sent a reply elsewhere as an ask
		return "sent"
	}
	return action
}

// closingLabel names how an item closed without the human, in the words
// every surface uses (the web's resolutionLabel): "Withdrawn by @sender",
// "Closed by the operator", "Withdrawn by an orchestrator", or the bare verb
// for the daemon's own closes ("Expired", "Lost"); "" when it is open or the
// human answered it. The reason follows.
func closingLabel(item map[string]any) string {
	verbs := map[string]string{"withdrawn": "Withdrawn", "resolved": "Resolved", "expired": "Expired", "closed": "Closed", "lost": "Lost"}
	resolution := stringValue(item, "resolution")
	if resolution == "" {
		return ""
	}
	label := verbs[resolution]
	if label == "" {
		label = "Closed"
	}
	switch by := stringValue(item, "resolved_by"); {
	case by == "daemon":
	case by == "operator":
		label += " by the operator"
	case by == "" || by == stringValue(item, "from_peer_id"):
		label += " by @" + stringValue(item, "from")
	default:
		label += " by an orchestrator"
	}
	if why := stringValue(item, "resolution_reason"); why != "" {
		label += ": " + why
	}
	return label
}

// cliKey is a send's idempotency key; the CLI does not retry, so any unique
// value will do.
func cliKey() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "cli:" + hex.EncodeToString(b[:])
}
