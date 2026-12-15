package cli

import (
	"fmt"
	"net/http"
	"os"
	"strings"
)

// The mail verbs from the command line: `repowire send|reply|forward|wait`
// (inbox and read are `peer messages` and `peer read`). Without --from-peer
// the sender is this Codex thread's peer, or the peer registered for this
// tmux pane.

func mailSender(c *client, a args) (string, error) {
	if from := a.string("from-peer", ""); from != "" {
		return from, nil
	}
	return cliPeerIdentity(c)
}

func runPeerSend(c *client, a args) int {
	if len(a.pos) < 2 {
		return usage("send TO[,TO...] MESSAGE [--expect-reply] [--wait] [--cc NAME,...] [--in-reply-to ID] [--timeout SECONDS]")
	}
	from, err := mailSender(c, a)
	if err != nil {
		return fatal(err)
	}
	var to any = a.pos[0]
	if strings.Contains(a.pos[0], ",") {
		to = splitList(a.pos[0])
	}
	body := map[string]any{"from_peer": from, "to": to, "message": strings.Join(a.pos[1:], " "), "expect_reply": a.bool("expect-reply") || a.bool("wait")}
	if cc := a.string("cc", ""); cc != "" {
		body["cc"] = splitList(cc)
	}
	if id := a.string("in-reply-to", ""); id != "" {
		body["in_reply_to"] = id
	}
	if circle := a.string("circle", ""); circle != "" {
		body["circle"] = circle
	}
	result, err := c.request(http.MethodPost, "/send", body)
	if err != nil {
		return fatal(err)
	}
	thread := stringValue(result, "thread_id")
	if a.bool("wait") && thread != "" {
		// An uncertain delivery is said before the wait: if the wait times
		// out, the sender still knows to wait on the thread, not resend.
		for _, raw := range anySlice(result["recipients"]) {
			d, _ := raw.(map[string]any)
			if w := uncertainNote(d, "do not resend"); w != "" {
				// The thread is named, so an interrupted wait can resume.
				fmt.Fprintf(os.Stderr, "warning: %s (thread %s)\n", w, thread)
			}
		}
		return waitAndPrint(c, from, thread, a.integer("timeout", 60))
	}
	if a.bool("json") {
		printJSON(result)
		return 0
	}
	if line := stringValue(result, "broadcast"); line != "" {
		fmt.Println(line)
		return 0
	}
	for _, raw := range anySlice(result["recipients"]) {
		d, _ := raw.(map[string]any)
		line := first(stringValue(d, "message_id"), stringValue(d, "inbox_item"), stringValue(d, "delivery_id"), "?") + " to @" + stringValue(d, "to")
		if e := stringValue(d, "error"); e != "" {
			line += " failed: " + e
		} else if s := stringValue(d, "state"); s != "" {
			line += " (" + s + ")"
			if note := stringValue(d, "note"); note != "" {
				line += ": " + note // why it waits, or that it is uncertain: do not resend
			}
		}
		fmt.Println(line)
	}
	if thread != "" {
		fmt.Println("thread_id=" + thread)
	}
	return 0
}

func runPeerReply(c *client, a args) int {
	if len(a.pos) < 1 || (len(a.pos) < 2 && a.string("option", "") == "" && !a.bool("withdraw")) {
		return usage("reply MESSAGE_ID MESSAGE | reply MESSAGE_ID --option ID [MESSAGE] | reply MESSAGE_ID [REASON] --withdraw")
	}
	from, err := mailSender(c, a)
	if err != nil {
		return fatal(err)
	}
	body := map[string]any{"from_peer": from, "message_id": a.pos[0]}
	if len(a.pos) > 1 {
		body["message"] = strings.Join(a.pos[1:], " ")
	}
	if option := a.string("option", ""); option != "" {
		body["option_id"] = option
	}
	if a.bool("withdraw") {
		// Withdraw what you sent; MESSAGE is the reason (#1036).
		body["withdraw"] = true
	}
	result, err := c.request(http.MethodPost, "/reply", body)
	if err != nil {
		return fatal(err)
	}
	if a.bool("json") {
		printJSON(result)
		return 0
	}
	fmt.Println(stringValue(result, "outcome") + " " + first(stringValue(result, "thread_id"), a.pos[0]))
	if sent, ok := result["sent"].(map[string]any); ok {
		if w := uncertainNote(sent, "do not send it again"); w != "" {
			fmt.Printf("warning: %s\n", w)
		}
	}
	return 0
}

func runPeerForward(c *client, a args) int {
	if len(a.pos) < 2 {
		return usage("send --forward MESSAGE_ID TO [--note TEXT]")
	}
	from, err := mailSender(c, a)
	if err != nil {
		return fatal(err)
	}
	body := map[string]any{"from_peer": from, "message_id": a.pos[0], "to": a.pos[1]}
	if note := a.string("note", ""); note != "" {
		body["note"] = note
	}
	result, err := c.request(http.MethodPost, "/forward", body)
	if err != nil {
		return fatal(err)
	}
	if a.bool("json") {
		printJSON(result)
		return 0
	}
	fmt.Printf("%s %s to @%s\n", stringValue(result, "outcome"), a.pos[0], a.pos[1])
	if w := forwardWarning(result); w != "" {
		fmt.Printf("warning: %s\n", w) // uncertain delivery: do not forward again
	}
	return 0
}

// forwardWarning is a forward's uncertain delivery, whichever way it went:
// a moved ask's warning, or a quoted copy that reads uncertain. Running the
// forward again could duplicate what may already have landed.
func forwardWarning(result map[string]any) string {
	if delegated, ok := result["delegated"].(map[string]any); ok {
		return stringValue(delegated, "warning")
	}
	sent, _ := result["sent"].(map[string]any)
	if w := uncertainNote(sent, ""); w != "" {
		return w + "; do not forward it again"
	}
	return ""
}

// uncertainNote is a delivery's uncertainty in words, "" unless its state is
// uncertain: the daemon's note, else a plain one ending in fallback.
func uncertainNote(d map[string]any, fallback string) string {
	if stringValue(d, "state") != "uncertain" {
		return ""
	}
	if note := first(stringValue(d, "note"), stringValue(d, "error")); note != "" {
		return note
	}
	plain := "delivery to " + stringValue(d, "to") + " is uncertain"
	if fallback != "" {
		plain += "; " + fallback
	}
	return plain
}

func runPeerWait(c *client, a args) int {
	if len(a.pos) < 1 {
		return usage("inbox wait THREAD_ID|MESSAGE_ID [--timeout SECONDS]")
	}
	from, err := mailSender(c, a)
	if err != nil {
		return fatal(err)
	}
	return waitAndPrint(c, from, a.pos[0], a.integer("timeout", 60))
}

func waitAndPrint(c *client, from, id string, timeout int) int {
	result, err := c.request(http.MethodPost, "/wait", map[string]any{"from_peer": from, "id": id, "timeout_seconds": timeout})
	if err != nil {
		return fatal(err)
	}
	fmt.Println(first(stringValue(result, "reply"), stringValue(result, "message"), jsonText(result)))
	return 0
}

func splitList(value string) []string {
	var out []string
	for _, part := range strings.Split(value, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}
