package proto

import (
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strings"
)

// inbound.go is the one renderer for a message delivered into a runtime's
// session, and its parser (rfcs/transcript-provenance.md). The hooks, the
// codex bridge and read_message render through FormatInbound; the daemon
// reads transcripts back with ParseInbound. A human's message is a plain
// line; anything else is a <peer-message> whose body is escaped, so a peer
// cannot write an envelope inside one.

// IsHumanSender reports whether a frame from from (with the frame's from_role)
// is the human's: the daemon's human peer, or a surface it speaks through.
func IsHumanSender(from, fromRole string) bool {
	if fromRole == "human" {
		return true
	}
	switch strings.TrimPrefix(strings.ToLower(from), "@") {
	case "dashboard", "telegram", "slack", "human":
		return true
	default:
		return false
	}
}

// FormatInbound renders one delivered message. text is the wire body: the
// message, its ask hint and its attachment lines (see AskHint,
// FormatAttachments). The human is @human whichever surface they wrote
// from (#740); ParseInbound still reads the older surface-named heads.
func FormatInbound(from, fromRole, to, typ, correlationID, messageID, text string) string {
	from = strings.TrimPrefix(from, "@")
	to = strings.TrimPrefix(to, "@")
	if IsHumanSender(from, fromRole) {
		head := "@human"
		if to != "" {
			head += " → @" + to
		}
		if messageID != "" {
			head += " [" + messageID + "]"
		}
		return head + ": " + EscapeRecallTags(text)
	}
	attrs := ` from="@` + html.EscapeString(from) + `"`
	if to != "" {
		attrs += ` to="@` + html.EscapeString(to) + `"`
	}
	attrs += ` type="` + html.EscapeString(typ) + `"`
	if correlationID != "" {
		attrs += ` correlation-id="` + html.EscapeString(correlationID) + `"`
	}
	if messageID != "" {
		attrs += ` message-id="` + html.EscapeString(messageID) + `"`
	}
	return "<peer-message" + attrs + ">\n" + html.EscapeString(text) + "\n</peer-message>"
}

// BriefKey is the frame (and queued delivery) field marking a spawn's opening
// message: the task the runtime was started for. Only the daemon sets it,
// from the held spawn seed; no request a peer sends carries it.
const BriefKey = "brief"

// InboundType is the type a delivered message renders with: a notify marked
// as a brief renders as "brief", anything else as its frame type.
func InboundType(typ string, brief any) string {
	if b, _ := brief.(bool); b && typ == string(FrameNotify) {
		return "brief"
	}
	return typ
}

// AskHint is the line the router appends to an ask's text: how to reply.
// id is the recipient's message id (msg-...), or the correlation id when the
// message was not recorded; reply takes either.
func AskHint(id string, question bool) string {
	if question {
		return fmt.Sprintf(`↳ reply("%s", option_id=...) or reply("%s", "...")`, id, id)
	}
	return fmt.Sprintf(`↳ reply("%s", "...") if a reply is useful`, id)
}

// LegacyAskHint is the hint asks carried before the mail verbs (ack, answer,
// decline by correlation id). It is still read in transcripts written then.
func LegacyAskHint(correlationID string, question bool) string {
	if question {
		return fmt.Sprintf(`↳ answer("%s", option_id=...) or answer("%s", text="...")`, correlationID, correlationID)
	}
	return fmt.Sprintf(`↳ ack("%s"), ack("%s", "reply"), or decline("%s", "reason")`, correlationID, correlationID, correlationID)
}

// askHintRE matches a last line that is exactly AskHint's or LegacyAskHint's
// output, in any form, and captures its id (the same id at every place).
var askHintRE = regexp.MustCompile(`\n↳ (?:` +
	`reply\("([^"\n]+)", "\.\.\."\) if a reply is useful|` +
	`reply\("([^"\n]+)", option_id=\.\.\.\) or reply\("([^"\n]+)", "\.\.\."\)|` +
	`ack\("([^"\n]+)"\), ack\("([^"\n]+)", "reply"\), or decline\("([^"\n]+)", "reason"\)|` +
	`answer\("([^"\n]+)", option_id=\.\.\.\) or answer\("([^"\n]+)", text="\.\.\."\))\z`)

// SplitAskHint removes the router's ask hint from the end of text, when the
// last line is exactly one, and returns the id it names: a message id or
// correlation id (AskHint), or a correlation id (LegacyAskHint).
func SplitAskHint(text string) (body, id string, ok bool) {
	m := askHintRE.FindStringSubmatchIndex(text)
	if m == nil {
		return text, "", false
	}
	var ids []string
	for _, sub := range askHintRE.FindStringSubmatch(text)[1:] {
		if sub != "" {
			ids = append(ids, sub)
		}
	}
	for _, other := range ids[1:] {
		if other != ids[0] {
			return text, "", false
		}
	}
	return text[:m[0]], ids[0], true
}

// WithAskHint appends hint to text as the router does.
func WithAskHint(text, hint string) string {
	return strings.TrimRight(text, " \t\r\n") + "\n" + hint
}

// FormatAttachments renders a frame's attachments as the lines a session
// sees after the message, or "" when there are none.
func FormatAttachments(value any) string {
	var items []map[string]any
	switch v := value.(type) {
	case []any:
		for _, raw := range v {
			item, _ := raw.(map[string]any)
			items = append(items, item)
		}
	case []map[string]any:
		items = v
	}
	if len(items) == 0 {
		return ""
	}
	lines := []string{"", "Attachments:"}
	for _, item := range items {
		id, path := attachmentField(item, "id"), attachmentField(item, "path")
		label := firstOf(attachmentField(item, "filename"), path, id, "attachment")
		target := path
		if target == "" && id != "" {
			target = "/attachments/" + url.PathEscape(id)
		}
		if target != "" {
			lines = append(lines, "- "+label+": "+target)
		} else {
			lines = append(lines, "- "+label)
		}
	}
	return strings.Join(lines, "\n")
}

func attachmentField(item map[string]any, key string) string {
	value, _ := item[key].(string)
	return value
}

func firstOf(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// Inbound is a delivered message read back from a session's transcript.
type Inbound struct {
	Human         bool   // the plain human line, not a <peer-message>
	From, To      string // names, without "@"
	Type          string // the envelope's type (peer form only)
	CorrelationID string
	MessageID     string
	// Body is the wire body. The peer form's HTML escaping is undone; the
	// human form's EscapeRecallTags is not invertible, so its body stays as
	// rendered: compare it with EscapeRecallTags of the expected text.
	Body string
}

// Claude Code wraps each message its inbox delivers: a first line, the
// message, and a closing notice paragraph.
const (
	claudeInboxHead   = "Another Claude session sent a message:\n"
	claudeInboxNotice = "\n\nThis came from another Claude session"
)

var (
	peerEnvelopeRE  = regexp.MustCompile(`(?s)\A<peer-message((?: [a-z-]+="[^"]*")*)>\n(.*)\n</peer-message>\z`)
	peerAttrRE      = regexp.MustCompile(`([a-z-]+)="([^"]*)"`)
	humanEnvelopeRE = regexp.MustCompile(`(?s)\A@(\S+?)(?: → @(\S+?))?(?: \[(msg-[0-9a-f]+)\])?: (.*)\z`)
)

// UnwrapClaudeInbox returns the message Claude Code's inbox wrapper carries,
// with any daemon recall block after it removed; ok is false when text is not
// in that wrapper.
func UnwrapClaudeInbox(text string) (string, bool) {
	rest, ok := strings.CutPrefix(text, claudeInboxHead)
	if !ok {
		return "", false
	}
	if i := strings.LastIndex(rest, claudeInboxNotice); i >= 0 {
		rest = rest[:i]
	}
	return StripRecall(rest), true
}

// Claude Code records a channel message (an MCP server's notification, which
// is how the experimental channel transport delivers) as
// <channel source="server" key="value"...>\n{content}\n</channel>, with
// origin.kind "channel".
var claudeChannelRE = regexp.MustCompile(`(?s)\A<channel source="[^"]*"[^>]*>\n(.*)\n</channel>\z`)

// UnwrapClaudeChannel returns the content of a Claude Code channel turn, with
// the daemon's recall block removed. ok is false when text is not one channel
// message.
func UnwrapClaudeChannel(text string) (string, bool) {
	m := claudeChannelRE.FindStringSubmatch(text)
	if m == nil {
		return "", false
	}
	return StripRecall(m[1]), true
}

// ParseInbound reads one rendered message (FormatInbound's output, with any
// runtime wrapper already removed). ok is false when text is not exactly one
// message in either form.
func ParseInbound(text string) (Inbound, bool) {
	if m := peerEnvelopeRE.FindStringSubmatch(text); m != nil {
		in := Inbound{Body: html.UnescapeString(m[2])}
		for _, attr := range peerAttrRE.FindAllStringSubmatch(m[1], -1) {
			value := html.UnescapeString(attr[2])
			switch attr[1] {
			case "from":
				in.From = strings.TrimPrefix(value, "@")
			case "to":
				in.To = strings.TrimPrefix(value, "@")
			case "type":
				in.Type = value
			case "correlation-id":
				in.CorrelationID = value
			case "message-id":
				in.MessageID = value
			}
		}
		return in, in.From != ""
	}
	if strings.HasPrefix(text, "<peer-message") {
		return Inbound{}, false
	}
	if m := humanEnvelopeRE.FindStringSubmatch(text); m != nil {
		return Inbound{Human: true, From: m[1], To: m[2], MessageID: m[3], Body: m[4]}, true
	}
	return Inbound{}, false
}

// replyFrameRE matches the frame a reply to an ask starts with on the wire:
// "[ack #cid from @x] ", "[declined #cid from @x via @y] ", or
// "[closed #cid @x: reason] ".
var replyFrameRE = regexp.MustCompile(`^\[(ack|declined|closed) #(\S+?) [^\]\n]*\] `)

// SplitReplyFrame removes a reply's wire frame and returns the stored form of
// the reply (a decline reads "Declined: <reason>", as the asker's message
// keeps it) and the ask's correlation id.
func SplitReplyFrame(text string) (stored, correlationID string, ok bool) {
	m := replyFrameRE.FindStringSubmatch(text)
	if m == nil {
		return text, "", false
	}
	rest := text[len(m[0]):]
	if m[1] == "declined" {
		rest = "Declined: " + rest
	}
	return rest, m[2], true
}
