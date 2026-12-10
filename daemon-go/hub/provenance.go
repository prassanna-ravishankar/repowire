package hub

// provenance.go says who wrote each user turn of a runtime transcript
// (rfcs/transcript-provenance.md, the minimal version). The runtime's own
// structured fields classify a turn; a delivered message is read back from the
// daemon's envelope and verified against its peer_messages record. Nothing is
// stored.

import (
	"context"
	"strings"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// turnRuntime is how the runtime recorded a user turn.
type turnRuntime struct {
	backend    string // claude-code | codex
	raw        string // the entry's text, before recall stripping
	originKind string // Claude Code: origin.kind
	isMeta     bool   // Claude Code: isMeta
	compact    bool   // Claude Code: isCompactSummary
	reminder   bool   // ACP: the daemon's open-asks reminder prompt
}

// Provenance is who wrote a user turn.
type Provenance struct {
	Sender        ProvenanceSender `json:"sender"`
	SystemKind    string           `json:"system_kind,omitempty"`
	Verified      bool             `json:"verified"`
	MessageKind   string           `json:"message_kind,omitempty"`
	MessageID     string           `json:"message_id,omitempty"`
	CorrelationID string           `json:"correlation_id,omitempty"`
	// InReplyTo is what the message replied to, from its verified record.
	InReplyTo   string           `json:"in_reply_to,omitempty"`
	DeliveredAs string           `json:"delivered_as,omitempty"`
	Body        string           `json:"body"`
	Attachments []map[string]any `json:"attachments,omitempty"`
}

// ProvenanceSender is a turn's author. Kind is peer, human, terminal, system
// or unknown.
type ProvenanceSender struct {
	Kind    string `json:"kind"`
	Name    string `json:"name,omitempty"`
	PeerID  string `json:"peer_id,omitempty"`
	Surface string `json:"surface,omitempty"`
}

// unknownProvenance is for a turn there is nothing to read provenance from,
// such as a timeline user item that exists only as a live event.
func unknownProvenance(text string) *Provenance {
	return &Provenance{Sender: ProvenanceSender{Kind: "unknown"}, Body: text}
}

// classifyTurn reads a user turn's provenance from the runtime's structured
// fields. A delivery is returned as its parsed envelope, for verification.
func classifyTurn(turn historyTurn) (*Provenance, *proto.Inbound) {
	rt := turn.runtime
	system := func(kind string) *Provenance {
		return &Provenance{Sender: ProvenanceSender{Kind: "system"}, SystemKind: kind, Body: turn.Text}
	}
	terminal := &Provenance{Sender: ProvenanceSender{Kind: "terminal"}, Body: turn.Text}
	switch rt.backend {
	case "claude-code":
		switch {
		case rt.compact:
			return system("compaction"), nil
		case rt.originKind == "task-notification":
			return system("task_notification"), nil
		case rt.originKind == "channel":
			// The experimental channel transport (#692).
			inner, ok := proto.UnwrapClaudeChannel(rt.raw)
			if !ok {
				return unknownProvenance(turn.Text), nil
			}
			if in, ok := proto.ParseInbound(inner); ok {
				return nil, &in
			}
			return unknownProvenance(turn.Text), nil
		case rt.originKind == "peer":
			// The runtime inbox wraps the envelope. A prompt whose text is a
			// bare envelope (#692) is marked peer by Claude Code itself.
			inner, ok := proto.UnwrapClaudeInbox(rt.raw)
			if !ok {
				inner = proto.StripRecall(rt.raw)
			}
			in, ok := proto.ParseInbound(inner)
			if !ok {
				// The inbox carries other producers' messages too, such as
				// Claude Code's own session-to-session messages.
				return unknownProvenance(turn.Text), nil
			}
			return nil, &in
		case rt.originKind == "human", rt.originKind == "" && !rt.isMeta:
			return terminal, nil
		case rt.originKind == "" && rt.isMeta:
			return system("meta"), nil
		default:
			return unknownProvenance(turn.Text), nil
		}
	case acpHistoryBackend:
		// The plug writes every prompt: a delivery's envelope, or its own
		// open-asks reminder. Nobody types into an ACP agent directly.
		if rt.reminder {
			return system("open_asks_reminder"), nil
		}
		if in, ok := proto.ParseInbound(proto.StripRecall(rt.raw)); ok {
			return nil, &in
		}
		return unknownProvenance(turn.Text), nil
	case "codex":
		// No origin field; the bridge wraps every delivery in an envelope.
		if in, ok := proto.ParseInbound(proto.StripRecall(rt.raw)); ok {
			return nil, &in
		}
		return terminal, nil
	}
	return unknownProvenance(turn.Text), nil
}

// attachProvenance sets Provenance on every user turn in turns, reading the
// records of the deliveries among them with one query.
func (h *Hub) attachProvenance(ctx context.Context, turns []historyTurn) {
	inbound := make([]*proto.Inbound, len(turns))
	var ids []string
	for i := range turns {
		if turns[i].Role != "user" {
			continue
		}
		prov, in := classifyTurn(turns[i])
		turns[i].Provenance, inbound[i] = prov, in
		if in != nil && in.MessageID != "" {
			ids = append(ids, in.MessageID)
		}
	}
	records := map[string]*state.PeerMessage{}
	if h.messages != nil && len(ids) > 0 {
		if found, err := h.messages.GetMany(ctx, ids); err == nil {
			records = found
		}
	}
	senders := senderResolver{reg: h.reg}
	if h.inbox != nil {
		id, _ := h.inbox.Human()
		senders.humanID = string(id)
	}
	for i, in := range inbound {
		if in != nil {
			turns[i].Provenance = deliveredProvenance(*in, records[in.MessageID], senders)
		}
	}
}

// deliveredProvenance verifies one delivered envelope against its record.
func deliveredProvenance(in proto.Inbound, rec *state.PeerMessage, senders senderResolver) *Provenance {
	if rec != nil {
		if form, ok := matchWireBody(in, rec); ok {
			p := &Provenance{
				Verified: true, MessageKind: rec.Kind, MessageID: rec.ID, CorrelationID: rec.CorrelationID,
				InReplyTo: rec.InReplyTo, DeliveredAs: form, Body: rec.Text, Attachments: rec.Attachments,
				Sender: senders.of(in, rec),
			}
			if form == "nudge" {
				p.Body, p.Attachments = service.Nudge(rec), nil
			}
			return withoutLegacyRecall(p)
		}
	}
	// Unverified: the envelope's own claim. The router's ask hint is not the
	// message, so it is removed, but only on the envelope's own evidence: an
	// ask whose correlation id is the hint's. The same syntax ending a notify
	// is text someone wrote. The human form carries neither type nor
	// correlation id, so its body is left as delivered.
	kind, messageKind := "peer", in.Type
	if in.Human {
		kind, messageKind = "human", "message"
	}
	body := in.Body
	if !in.Human && in.Type == "ask" && in.CorrelationID != "" {
		if text, id, ok := proto.SplitAskHint(body); ok && (id == in.CorrelationID || (id == in.MessageID && id != "")) {
			body = text
		}
	}
	return withoutLegacyRecall(&Provenance{
		Sender:    ProvenanceSender{Kind: kind, Name: in.From},
		MessageID: in.MessageID, CorrelationID: in.CorrelationID, MessageKind: messageKind,
		Body: body,
	})
}

// matchWireBody reports whether in's body is exactly what the daemon sends for
// rec, and in which form: the message (push) or the pull pointer (nudge). The
// human form is compared as rendered (EscapeRecallTags is not invertible).
func matchWireBody(in proto.Inbound, rec *state.PeerMessage) (string, bool) {
	if form, ok := matchWireText(in, rec, in.Body); ok {
		return form, true
	}
	// A message with in_reply_to is delivered after one context line
	// (service.ReplyContext), which is not stored and can change (an ask
	// closes): it is matched without that line. The line is one line, since
	// its excerpt is whitespace-collapsed.
	if rec.InReplyTo != "" && strings.HasPrefix(in.Body, "(replying to ") {
		if _, rest, ok := strings.Cut(in.Body, "\n"); ok {
			return matchWireText(in, rec, rest)
		}
	}
	return "", false
}

func matchWireText(in proto.Inbound, rec *state.PeerMessage, body string) (string, bool) {
	encode := func(text string) string { return text }
	if in.Human {
		encode = proto.EscapeRecallTags
	}
	// An ask carries the reply hint naming its message, or, delivered before
	// the mail verbs, the ack hint naming its correlation id.
	hints := []string{""}
	if rec.Kind == state.MessageAsk {
		hints = []string{proto.AskHint(rec.ID, rec.Question != nil), proto.LegacyAskHint(rec.CorrelationID, rec.Question != nil)}
	}
	for _, hint := range hints {
		withHint := func(text string) string {
			if hint == "" {
				return text
			}
			return proto.WithAskHint(text, hint)
		}
		if body == encode(withHint(rec.Text)+proto.FormatAttachments(rec.Attachments)) {
			return "push", true
		}
		if body == encode(withHint(service.Nudge(rec))) || body == encode(withHint(service.LegacyNudge(rec))) {
			return "nudge", true
		}
	}
	// A reply is stored as its body; the wire adds the "[ack #cid from @x]"
	// frame, which must name this reply's ask.
	if rec.Kind == state.MessageReply {
		if stored, cid, ok := proto.SplitReplyFrame(body); ok && cid == rec.CorrelationID &&
			stored == encode(rec.Text+proto.FormatAttachments(rec.Attachments)) {
			return "push", true
		}
	}
	return "", false
}

// senderResolver names a verified message's author from the record's sender
// identity, resolved in the registry.
type senderResolver struct {
	reg interface {
		GetPeer(proto.PeerID) (*proto.Peer, bool)
	}
	humanID string
}

// of is rec's author. The registry maps a surface sender (telegram,
// dashboard) to the human before the message is recorded, so a surface is
// named only when the record holds a surviving surface peer. Only a sender
// the registry no longer knows falls back to the envelope's form, which the
// daemon chose from the sender's role when it rendered the message.
func (s senderResolver) of(in proto.Inbound, rec *state.PeerMessage) ProvenanceSender {
	human := ProvenanceSender{Kind: "human", Name: "human", PeerID: rec.FromPeerID}
	if rec.FromPeerID != "" && rec.FromPeerID == s.humanID {
		return human
	}
	if s.reg != nil && rec.FromPeerID != "" {
		if p, ok := s.reg.GetPeer(proto.PeerID(rec.FromPeerID)); ok {
			switch {
			case proto.IsInboxSurface(p):
				human.Surface = string(p.DisplayName)
				return human
			case p.Role == proto.RoleHuman:
				return human
			default:
				return ProvenanceSender{Kind: "peer", Name: rec.FromName, PeerID: rec.FromPeerID}
			}
		}
	}
	if in.Human {
		return human
	}
	return ProvenanceSender{Kind: "peer", Name: rec.FromName, PeerID: rec.FromPeerID}
}

// withoutLegacyRecall drops the recall block a daemon before #678 put at the
// head of an orchestrator's message; a turn that was only that is a system
// recall row.
func withoutLegacyRecall(p *Provenance) *Provenance {
	const open, close = "[repowire recall]", "[/repowire recall]"
	if !strings.HasPrefix(p.Body, open) {
		return p
	}
	end := strings.Index(p.Body, close)
	if end < 0 {
		return p
	}
	p.Body = strings.TrimLeft(p.Body[end+len(close):], "\n")
	if strings.TrimSpace(p.Body) == "" {
		return &Provenance{Sender: ProvenanceSender{Kind: "system"}, SystemKind: "recall", Body: ""}
	}
	return p
}
