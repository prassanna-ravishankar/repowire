package mobile

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Telegram is the Direct view of every conversation (#740 step 4): pushes are
// asks, answers and notices for the human. These commands pull the rest.

const (
	allDefault = 10
	allMax     = 50
	// inboxLines caps /inbox so one Telegram message holds it.
	inboxLines = 20
)

// sendInbox lists what needs the human (every open ask, oldest first), then
// what is unread.
func (b *Telegram) sendInbox(ctx context.Context) error {
	var open, unread struct {
		Items []map[string]any `json:"items"`
	}
	resp, err := b.daemon.JSON(ctx, http.MethodGet, "/inbox?needs_reply=1", nil, &open)
	if err != nil || resp.StatusCode >= 300 {
		return b.send(ctx, "✗ Couldn't read the inbox: "+daemonDetail(nil, resp, err), nil)
	}
	resp, err = b.daemon.JSON(ctx, http.MethodGet, "/inbox?unread=1&limit="+strconv.Itoa(inboxLines), nil, &unread)
	if err != nil || resp.StatusCode >= 300 {
		unread.Items = nil
	}
	if len(open.Items) == 0 && len(unread.Items) == 0 {
		return b.send(ctx, "Nothing needs you, and nothing is unread.", nil)
	}
	var lines []string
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
	lines = append(lines, "", "Swipe-reply to a message above to answer it.")
	return b.sendReply(ctx, strings.Join(lines, "\n"))
}

func inboxLine(item map[string]any) string {
	return "• @" + firstText(textField(item, "from"), "?") + " (" + ageOf(textField(item, "created_at")) + "): " + excerptLine(textField(item, "text"))
}

// sendAll is the last n items across every agent at the All zoom: a digest,
// never pushed (#740 step 4).
func (b *Telegram) sendAll(ctx context.Context, arg string) error {
	n := allDefault
	if arg != "" {
		parsed, err := strconv.Atoi(arg)
		if err != nil || parsed < 1 {
			return b.send(ctx, "Usage: /all [n], with n from 1 to "+strconv.Itoa(allMax)+".", nil)
		}
		n = min(parsed, allMax)
	}
	var page struct {
		Items []map[string]any `json:"items"`
	}
	resp, err := b.daemon.JSON(ctx, http.MethodGet, "/conversation?peer="+url.QueryEscape("*")+"&zoom=all&limit="+strconv.Itoa(n), nil, &page)
	if err != nil || resp.StatusCode >= 300 {
		return b.send(ctx, "✗ Couldn't read the conversation: "+daemonDetail(nil, resp, err), nil)
	}
	if len(page.Items) == 0 {
		return b.send(ctx, "Nothing yet.", nil)
	}
	lines := make([]string, 0, len(page.Items)+1)
	lines = append(lines, fmt.Sprintf("Last %d, every agent:", len(page.Items)))
	for _, item := range page.Items { // oldest first
		from, _ := item["from"].(map[string]any)
		who := firstText(textField(from, "name"), textField(item, "peer_name"), "?")
		lines = append(lines, "• "+ageOf(textField(item, "created_at"))+" @"+who+": "+excerptLine(textField(item, "excerpt")))
	}
	return b.sendReply(ctx, strings.Join(lines, "\n"))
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

// sendReply sends a command's answer, split to Telegram's message limit. A
// part Telegram refuses (too long, rejected) is logged, not returned: the
// human's command was handled, and an error would hold its update for a
// retry that fails the same way, blocking every message after it.
func (b *Telegram) sendReply(ctx context.Context, text string) error {
	for _, part := range splitMessage(text, telegramMessageLimit) {
		err := b.send(ctx, part, nil)
		var te *telegramError
		if errors.As(err, &te) && (te.class == "too_long" || te.class == "rejected") {
			fmt.Printf("telegram: reply refused (%s): %s\n", te.class, te.msg)
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}
