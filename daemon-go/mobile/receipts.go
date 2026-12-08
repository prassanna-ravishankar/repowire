package mobile

import (
	"context"
	"errors"
	"log"
	"strconv"
	"sync"
)

// The read receipt (mail model): when an agent has the human's message, the
// message they wrote on this surface gets a reaction (👀 on Telegram, :eyes:
// on Slack) in place of a new message. The daemon says so on /events/stream:
// the send's conversation_item reads "read".

// readReceipts pairs each send the human wrote here with the surface's own
// message it was written in (a Telegram message id, a Slack ts), keyed by the
// send's item id, and with its read event. Either can come first: a live
// agent takes the message while the send's own response is still on its way.
// In memory and bounded: a send still unread when the bridge restarts gets no
// reaction.
type readReceipts struct {
	mu   sync.Mutex
	refs map[string]string // sent here, not read yet
	read map[string]bool   // read before its send was recorded
}

const readReceiptsCap = 512

// sent records that item was written here as ref. It returns ref when the
// item was read already, for the caller to mark now; "" otherwise.
func (r *readReceipts) sent(item, ref string) string {
	if item == "" || ref == "" {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.read[item] {
		delete(r.read, item)
		return ref
	}
	if r.refs == nil || len(r.refs) >= readReceiptsCap {
		r.refs = map[string]string{}
	}
	r.refs[item] = ref
	return ""
}

// readNow records that item was read. It returns the message to mark, once;
// "" when its send is not recorded (yet).
func (r *readReceipts) readNow(item string) string {
	if item == "" {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if ref, ok := r.refs[item]; ok {
		delete(r.refs, item)
		return ref
	}
	if r.read == nil || len(r.read) >= readReceiptsCap {
		r.read = map[string]bool{}
	}
	r.read[item] = true
	return ""
}

// readItem is the item an event says an agent has read, when it is the
// human's own send from surface self; "" otherwise.
func readItem(event map[string]any, self string) string {
	if textField(event, "type") != "conversation_item" || textField(event, "from_role") != "human" ||
		textField(event, "surface") != self || textField(event, "state") != "read" {
		return ""
	}
	return textField(event, "item_id")
}

// noteSent remembers that the human's message messageID was sent as item,
// for its read receipt; one read already gets it now.
func (b *Telegram) noteSent(ctx context.Context, item string, messageID int64) {
	if b.receipts.sent(item, strconv.FormatInt(messageID, 10)) != "" {
		_ = b.react(ctx, messageID, reactionRead)
	}
}

// markRead puts 👀 on the human's message here once an agent has read it.
func (b *Telegram) markRead(ctx context.Context, event map[string]any) {
	ref := b.receipts.readNow(readItem(event, "telegram"))
	if ref == "" {
		return
	}
	if messageID, err := strconv.ParseInt(ref, 10, 64); err == nil {
		_ = b.react(ctx, messageID, reactionRead)
	}
}

// noteSent remembers that the human's message ts was sent as item, for its
// read receipt; one read already gets it now.
func (b *Slack) noteSent(ctx context.Context, item, ts string) {
	if ref := b.receipts.sent(item, ts); ref != "" {
		b.reactRead(ctx, ref)
	}
}

// markRead puts :eyes: on the human's message here once an agent has read
// it. Without the reactions:write scope there is no receipt (words for every
// read would bury the thread), and the log says so once.
func (b *Slack) markRead(ctx context.Context, event map[string]any) {
	if ref := b.receipts.readNow(readItem(event, "slack")); ref != "" {
		b.reactRead(ctx, ref)
	}
}

func (b *Slack) reactRead(ctx context.Context, ts string) {
	err := b.botAPI(ctx, "reactions.add", map[string]any{"channel": b.channel, "timestamp": ts, "name": "eyes"}, nil)
	var slackErr *slackError
	if errors.As(err, &slackErr) && slackErr.msg == "missing_scope" {
		b.noReceipts.Do(func() {
			log.Printf("slack: no read receipts: the bot token lacks reactions:write; add it and reinstall the app")
		})
	}
}
