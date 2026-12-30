package mobile

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The chat surfaces (Telegram, Slack) are the Direct view of every
// conversation (#740 step 4): pushes are asks, answers and notices for the
// human. The commands here are what they share: sending on POST
// /conversation, forwarding, and pulling the rest (inbox, all). Each surface
// adds only its own wording and markup.

const (
	allDefault = 10
	allMax     = 50
	// inboxLines caps the inbox list so one chat message holds it.
	inboxLines = 20
)

// chatSend posts the human's message through POST /conversation with the
// surface, an idempotency key from the surface's own message id (so a
// redelivered event sends once) and ref, where answers thread (the message
// itself on Telegram, its thread root on Slack). failure is what to tell the
// human when it was refused; item is the send's item once accepted (its read
// receipt follows it); err is an unknown outcome, which the surface may retry
// under the same key.
// warning is an accepted send's caveat (an uncertain delivery to another
// machine: do not send or forward it again), for the surface to show.
func chatSend(ctx context.Context, d *DaemonPeer, surface, messageID, ref string, payload map[string]any) (failure, item, warning string, err error) {
	payload["surface"] = surface
	key := surface + ":" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if messageID != "" {
		key = surface + ":" + messageID
	}
	payload["idempotency_key"] = key
	if ref != "" {
		payload["ref"] = ref
	}
	if to, _ := payload["to"].(string); to == "" {
		delete(payload, "to")
	}
	result, resp, err := d.Conversation(ctx, payload)
	if err != nil {
		return "", "", "", err
	}
	switch {
	case resp.StatusCode == http.StatusRequestEntityTooLarge:
		who := "the orchestrator"
		if to, _ := payload["to"].(string); to != "" {
			who = "@" + to
		}
		return "Too long to send to " + who + ": " + daemonDetail(result, resp, nil), "", "", nil
	case resp.StatusCode >= 300:
		// The code is flat (#871); an older daemon nests it under detail.
		detail, _ := result["detail"].(map[string]any)
		if textField(result, "code") == "no_orchestrator" || textField(result, "error") == "no_orchestrator" || textField(detail, "error") == "no_orchestrator" {
			return "No orchestrator is running. Start the message with @name to send it to an agent.", "", "", nil
		}
		return "Not sent: " + daemonDetail(result, resp, nil), "", "", nil
	}
	return "", textField(result, "id"), textField(result, "warning"), nil
}

// chatMessage splits a typed message into who it is for ("" is the
// orchestrator) and its text.
func chatMessage(text string) (to, body string) {
	if _, target, message, targeted := parseTargeted(text, false); targeted {
		return target, message
	}
	return "", text
}

// isForwardCommand is text meant as the forward command: /fwd or /forward
// in any form (a malformed one gets a usage hint, never sent as an
// answer), or the bare word followed by @name. Without the slash, "Forward
// port 8080 through the tunnel" is an ordinary message.
func isForwardCommand(text string) bool {
	fields := strings.Fields(strings.ToLower(text))
	if len(fields) == 0 {
		return false
	}
	switch fields[0] {
	case "/fwd", "/forward":
		return true
	case "fwd", "forward":
		return len(fields) > 1 && strings.HasPrefix(fields[1], "@")
	}
	return false
}

// forwardCommand parses "fwd @name [note]" (or forward, with or without a
// slash).
func forwardCommand(text string) (fwd struct{ to, note string }, ok bool) {
	fields := strings.SplitN(strings.TrimSpace(text), " ", 3)
	if len(fields) < 2 || !isForwardCommand(text) {
		return fwd, false
	}
	if !strings.HasPrefix(fields[1], "@") || len(fields[1]) < 2 {
		return fwd, false
	}
	fwd.to = strings.TrimPrefix(fields[1], "@")
	if len(fields) == 3 {
		fwd.note = strings.TrimSpace(fields[2])
	}
	return fwd, true
}

// inboxDigest lists what needs the human (every open ask, oldest first),
// then what is unread. ok is false when the inbox could not be read; lines
// is then the reason.
func inboxDigest(ctx context.Context, d *DaemonPeer) (lines []string, ok bool) {
	var open, unread struct {
		Items []map[string]any `json:"items"`
	}
	resp, err := d.JSON(ctx, http.MethodGet, "/inbox?needs_reply=1", nil, &open)
	if err != nil || resp.StatusCode >= 300 {
		return []string{"Couldn't read the inbox: " + daemonDetail(nil, resp, err)}, false
	}
	resp, err = d.JSON(ctx, http.MethodGet, "/inbox?unread=1&limit="+strconv.Itoa(inboxLines), nil, &unread)
	if err != nil || resp.StatusCode >= 300 {
		unread.Items = nil
	}
	if len(open.Items) == 0 && len(unread.Items) == 0 {
		return []string{"Nothing needs you, and nothing is unread."}, true
	}
	if n := len(open.Items); n > 0 {
		lines = append(lines, fmt.Sprintf("%d need you:", n))
		for i := n - 1; i >= 0 && n-1-i < inboxLines; i-- { // oldest first
			lines = append(lines, inboxLine(open.Items[i]))
		}
	}
	seen := map[string]bool{}
	for _, item := range open.Items {
		seen[textField(item, "id")] = true
	}
	var rest []string
	for _, item := range unread.Items {
		if !seen[textField(item, "id")] && len(rest) < inboxLines {
			rest = append(rest, inboxLine(item))
		}
	}
	if len(rest) > 0 {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, "Unread:")
		lines = append(lines, rest...)
	}
	return lines, true
}

func inboxLine(item map[string]any) string {
	return "• " + senderLabel(textField(item, "from_label"), textField(item, "from"), item["from_remote"]) + " (" + ageOf(textField(item, "created_at")) + "): " + excerptLine(textField(item, "text"))
}

// allDigest is the last n items across every agent at the All zoom: a
// digest, never pushed (#740 step 4). arg is n as typed ("" for the
// default). ok is false for a bad n or an unreadable conversation; lines is
// then the reason.
// allPages and allDeadline bound the pages one digest reads and the time it
// takes reading them.
const allPages = 8

var allDeadline = 20 * time.Second

func allDigest(ctx context.Context, d *DaemonPeer, arg, usage string) (lines []string, ok bool) {
	n := allDefault
	if arg != "" {
		parsed, err := strconv.Atoi(arg)
		if err != nil || parsed < 1 {
			return []string{"Usage: " + usage + " [n], with n from 1 to " + strconv.Itoa(allMax) + "."}, false
		}
		n = min(parsed, allMax)
	}
	// An All page can end early, at the daemon's activity scan budget, with a
	// cursor (#1443): follow it until there are n items or history ends.
	// One deadline for every page, so a slow daemon holds the chat's update
	// loop no longer than one read did.
	ctx, cancel := context.WithTimeout(ctx, allDeadline)
	defer cancel()
	var items []map[string]any // oldest first
	before, more := "", false
	for pages := 0; len(items) < n; pages++ {
		if pages == allPages || pages > 0 && ctx.Err() != nil {
			more = true // stopped early, not at the end of history
			break
		}
		var page struct {
			Items []map[string]any `json:"items"`
			Older *string          `json:"older"`
		}
		path := "/conversation?peer=" + url.QueryEscape("*") + "&zoom=all&limit=" + strconv.Itoa(n-len(items))
		if before != "" {
			path += "&before=" + url.QueryEscape(before)
		}
		resp, err := d.JSON(ctx, http.MethodGet, path, nil, &page)
		if err != nil && pages > 0 && ctx.Err() != nil {
			more = true // the deadline ended a later page: show what came
			break
		}
		if err != nil || resp.StatusCode >= 300 {
			return []string{"Couldn't read the conversation: " + daemonDetail(nil, resp, err)}, false
		}
		items = append(page.Items, items...)
		if page.Older == nil {
			break
		}
		before = *page.Older
	}
	// Never a short digest passed off as the whole history.
	const older = "Stopped early: older history goes on."
	if len(items) == 0 {
		if more {
			return []string{"Nothing recent to show. " + older}, true
		}
		return []string{"Nothing yet."}, true
	}
	lines = append(lines, fmt.Sprintf("Last %d, every agent:", len(items)))
	for _, item := range items { // oldest first
		from, _ := item["from"].(map[string]any)
		who := senderLabel(firstText(textField(from, "label"), textField(item, "peer_label")), firstText(textField(from, "name"), textField(item, "peer_name")), firstNonNil(from["remote"], item["remote"]))
		line := "• " + ageOf(textField(item, "created_at")) + " " + who + ": " + excerptLine(textField(item, "excerpt"))
		if textField(item, "delivery") == "uncertain" {
			line += "\n  ⚠️ " + textField(item, "delivery_warning") // never a retry (#1435)
		}
		lines = append(lines, line)
	}
	if more {
		lines = append(lines, older)
	}
	return lines, true
}

func excerptLine(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if r := []rune(text); len(r) > 120 {
		return string(r[:119]) + "…"
	}
	return text
}

// ageOf is how long ago an RFC 3339 time was, in a few characters.
func ageOf(ts string) string {
	at, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return "?"
	}
	d := time.Since(at)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m"
	case d < 24*time.Hour:
		return strconv.Itoa(int(d.Hours())) + "h"
	}
	return strconv.Itoa(int(d.Hours()/24)) + "d"
}

// resolvedNote is what a chat surface posts under an item that closed
// without the human (inbox_resolved): who withdrew it, or why it expired.
// For the human's own send that ended unanswered (sent_to), it says so, or
// that it never reached the agent (lost).
func resolvedNote(message map[string]any) string {
	reason := textField(message, "reason")
	if to := textField(message, "sent_to"); to != "" {
		note := "⚠️ No answer from @" + to
		if textField(message, "resolution") == "lost" {
			note = "⚠️ Not delivered to @" + to
		}
		if reason != "" {
			note += ": " + reason
		}
		return note + "."
	}
	verb := map[string]string{"resolved": "Resolved", "expired": "Expired", "closed": "Closed", "lost": "Lost"}[textField(message, "resolution")]
	if verb == "" {
		verb = "Withdrawn"
	}
	note := "↩︎ " + verb
	if by := textField(message, "by"); by != "" {
		note += " by " + by
	}
	if reason != "" {
		note += ": " + reason
	}
	return note + ". Nothing to answer."
}
