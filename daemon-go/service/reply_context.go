package service

import (
	"context"
	"strings"

	"github.com/repowire/repowire/daemon-go/proto"
)

// ReplyContext is the line that tells a recipient what a message replies to
// (in_reply_to), so a reply to a note or a closed ask does not arrive as a
// context-free new message: `(replying to your note: "Torale cleanup
// done…")`. The reference may name a message (msg-), an inbox item (inb-),
// a notify's delivery id or an ask's correlation id. "" when it names
// nothing this daemon knows. reader is the recipient: what it wrote reads as
// "your".
func (d *PeerDelivery) ReplyContext(ctx context.Context, ref string, reader proto.PeerID) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	r, ok := d.resolveReplyRef(ctx, ref)
	// Only what the recipient took part in (wrote, or was sent): in_reply_to
	// is set by any sender, and must not read out other conversations
	// (the wire view carries ids, never text).
	if !ok || (proto.PeerID(r.authorID) != reader && proto.PeerID(r.recipientID) != reader) {
		return ""
	}
	owner := "the human's"
	switch {
	case r.authorID != "" && proto.PeerID(r.authorID) == reader:
		owner = "your"
	case !r.byHuman && r.authorName != "":
		owner = "@" + strings.TrimPrefix(r.authorName, "@") + "'s"
	}
	noun := map[string]string{"notify": "note", "ask": "ask", "reply": "answer", "answer": "answer"}[r.kind]
	if noun == "" {
		noun = "message"
	}
	head := "(replying to " + owner + " " + noun
	if r.kind == "ask" && r.cid != "" {
		head += " #" + r.cid
		if r.closed {
			head += ", now closed"
		}
	}
	if excerpt := replyExcerpt(r.text); excerpt != "" {
		head += `: "` + excerpt + `"`
	}
	return head + ")\n"
}

type replyRef struct {
	kind, cid, text      string
	authorID, authorName string
	recipientID          string
	byHuman, closed      bool
}

func (d *PeerDelivery) resolveReplyRef(ctx context.Context, ref string) (replyRef, bool) {
	human := proto.PeerID("")
	if d.inbox != nil {
		human, _ = d.inbox.Human()
	}
	var r replyRef
	found := false
	if d.messages != nil && strings.HasPrefix(ref, "msg-") {
		if m, err := d.messages.Get(ctx, ref); err == nil && m != nil {
			r = replyRef{kind: m.Kind, cid: m.CorrelationID, text: m.Text, authorID: m.FromPeerID, authorName: m.FromName, recipientID: m.PeerID}
			found = true
		}
	}
	if !found && d.inbox != nil {
		item, err := d.inbox.Get(ctx, ref)
		if err == nil && item == nil {
			item, err = d.inbox.ItemByDelivery(ctx, ref)
		}
		if err == nil && item != nil {
			r = replyRef{kind: item.Kind, cid: item.CorrelationID, text: item.Text, authorID: item.FromPeerID, authorName: item.FromName, recipientID: item.ToPeerID}
			found = true
		}
	}
	if !found && d.asks != nil {
		if ask, ok := d.asks.Get(ref); ok {
			r = replyRef{kind: "ask", cid: ask.CorrelationID, text: ask.Text, authorID: string(ask.FromPeerID), authorName: string(ask.FromPeerName), recipientID: string(ask.ToPeerID)}
			found = true
		}
	}
	if !found {
		return r, false
	}
	r.byHuman = human != "" && proto.PeerID(r.authorID) == human
	if r.kind == "ask" && r.cid != "" && d.asks != nil {
		if ask, ok := d.asks.Get(r.cid); !ok || ask.Closed {
			r.closed = true
		}
	}
	return r, true
}

// replyExcerpt is the start of the replied-to text on one line.
func replyExcerpt(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if r := []rune(text); len(r) > 80 {
		return string(r[:79]) + "…"
	}
	return text
}
