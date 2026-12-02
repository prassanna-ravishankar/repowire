package mobile

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Telegram's wording of the shared chat commands (commands.go).

// sendInbox lists what needs the human, then what is unread.
func (b *Telegram) sendInbox(ctx context.Context) error {
	lines, ok := inboxDigest(ctx, b.daemon)
	if !ok {
		return b.send(ctx, "✗ "+lines[0], nil)
	}
	if len(lines) > 1 {
		lines = append(lines, "", "Swipe-reply to a message above to answer it.")
	}
	return b.sendReply(ctx, strings.Join(lines, "\n"))
}

// sendAll is the last n items across every agent.
func (b *Telegram) sendAll(ctx context.Context, arg string) error {
	lines, ok := allDigest(ctx, b.daemon, arg, "/all")
	if !ok {
		if strings.HasPrefix(lines[0], "Usage") {
			return b.send(ctx, lines[0], nil)
		}
		return b.send(ctx, "✗ "+lines[0], nil)
	}
	return b.sendReply(ctx, strings.Join(lines, "\n"))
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
