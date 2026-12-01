package service

// text_limit.go is rule 1 of rfcs/text-limits.md: a message, everything its
// sender wrote taken together, is at most MessageTextLimit bytes of UTF-8. It
// is checked where a message is accepted, before anything is recorded,
// claimed or sent, so a frame built from accepted messages stays small.

import "fmt"

// MessageTextLimit is the most text one message carries: the limit relay MCP
// already enforces for the phone and connected apps.
const MessageTextLimit = 64000

// TextTooLongError refuses a message over MessageTextLimit.
type TextTooLongError struct {
	Size  int
	Limit int
}

func (e *TextTooLongError) Error() string {
	return fmt.Sprintf("message text is %d bytes; the limit is %d. Split it, or attach the rest as a file.", e.Size, e.Limit)
}

// CheckMessage refuses a message whose text parts, taken together, exceed
// MessageTextLimit. A part is a string, a *string, or a structured value (an
// ask's question: maps and lists), whose strings all count.
func CheckMessage(parts ...any) error {
	size := 0
	for _, p := range parts {
		size += textBytes(p)
	}
	if size > MessageTextLimit {
		return &TextTooLongError{Size: size, Limit: MessageTextLimit}
	}
	return nil
}

func textBytes(v any) int {
	switch t := v.(type) {
	case string:
		return len(t)
	case *string:
		if t == nil {
			return 0
		}
		return len(*t)
	case []string:
		n := 0
		for _, s := range t {
			n += len(s)
		}
		return n
	case map[string]any:
		n := 0
		for _, x := range t {
			n += textBytes(x)
		}
		return n
	case []any:
		n := 0
		for _, x := range t {
			n += textBytes(x)
		}
		return n
	}
	return 0
}

// InReplyToLimit bounds an in_reply_to reference: an id, never text.
const InReplyToLimit = 128

// CheckInReplyTo refuses an in_reply_to that cannot be an id: longer than
// InReplyToLimit bytes, or holding whitespace or control characters. The
// daemon stores the reference as given and never resolves it.
func CheckInReplyTo(ref string) error {
	if len(ref) > InReplyToLimit {
		return fmt.Errorf("in_reply_to is %d bytes; it names a message by id, at most %d", len(ref), InReplyToLimit)
	}
	for _, r := range ref {
		if r <= ' ' || r == 0x7f {
			return fmt.Errorf("in_reply_to names a message by id and cannot hold spaces or control characters")
		}
	}
	return nil
}
