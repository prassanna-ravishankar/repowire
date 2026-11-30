package proto

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// ChatPostLimit bounds one chat post (POST /events/chat or /events/chat_delta)
// as its sender encodes it (rfcs/text-limits.md rule 2). The transcript file
// keeps the full turn; the post is what the dashboard and job completion see.
const ChatPostLimit = 1 << 20

// chatPostSlack covers the marks BoundChatPost adds.
const chatPostSlack = 128

// chatPostFieldLimit bounds each other string field of a cut post (peer,
// role, ids): they are short in practice, and must not eat the room.
const chatPostFieldLimit = 1 << 10

// BoundChatPost returns post, or a copy cut to at most limit bytes of JSON
// when post is larger. It keeps the head of "text" and as many of
// "tool_calls" as fit, in order (a delta's single "tool_call" counts as a
// list of one), and marks what it cut: text_truncated and text_bytes (the
// original length) for the text, tool_calls_omitted for the calls. Neither
// part starves the other: each keeps what it needs up to half of the room
// when both are long. Any other string field is cut to chatPostFieldLimit
// bytes. Sizes are measured after JSON escaping, so text full of characters
// Go escapes (<, >, &) is cut by what it encodes to.
func BoundChatPost(post map[string]any, limit int) map[string]any {
	if encodedSize(post) <= limit {
		return post
	}
	out := make(map[string]any, len(post)+3)
	for key, value := range post {
		out[key] = value
	}
	text, _ := post["text"].(string)
	calls, single := toolCallList(post["tool_calls"]), false
	if call, ok := post["tool_call"]; ok && call != nil {
		calls, single = []any{call}, true
	}
	delete(out, "text")
	delete(out, "tool_calls")
	delete(out, "tool_call")
	for key, value := range out {
		if field, ok := value.(string); ok && encodedSize(field) > chatPostFieldLimit {
			out[key] = headWithin(field, chatPostFieldLimit)
		}
	}

	room := limit - encodedSize(out) - chatPostSlack
	if room < 0 {
		room = 0
	}
	textSize := encodedSize(text)
	callSizes := make([]int, len(calls))
	callsSize := 2 // []
	for i, call := range calls {
		callSizes[i] = encodedSize(call) + 1 // and its comma
		callsSize += callSizes[i]
	}
	textRoom := max(room-callsSize, room/2)
	if textSize < textRoom {
		textRoom = textSize
	}
	kept := text
	if textSize > textRoom {
		kept = headWithin(text, textRoom)
		out["text_truncated"] = true
		out["text_bytes"] = len(text)
	}
	out["text"] = kept

	callRoom := room - encodedSize(kept) - 2
	n := 0
	for n < len(calls) && callSizes[n] <= callRoom {
		callRoom -= callSizes[n]
		n++
	}
	switch {
	case n > 0 && single:
		out["tool_call"] = calls[0]
	case n > 0:
		out["tool_calls"] = calls[:n]
	}
	if omitted := len(calls) - n; omitted > 0 {
		out["tool_calls_omitted"] = omitted
	}
	return out
}

// toolCallList reads tool_calls as the hooks and the codex bridge build them.
func toolCallList(value any) []any {
	switch calls := value.(type) {
	case []any:
		return calls
	case []map[string]string:
		out := make([]any, len(calls))
		for i, call := range calls {
			out[i] = call
		}
		return out
	case []map[string]any:
		out := make([]any, len(calls))
		for i, call := range calls {
			out[i] = call
		}
		return out
	}
	return nil
}

// headWithin is the longest prefix of text, cut on a rune boundary, whose JSON
// string encoding is at most size bytes.
func headWithin(text string, size int) string {
	lo, hi := 0, len(text) // the answer is in [lo, hi]
	for lo < hi {
		mid := runeStart(text, (lo+hi+1)/2)
		if mid <= lo {
			// No rune boundary in (lo, mid]: try the next one up.
			next := lo + 1
			for next < len(text) && !utf8.RuneStart(text[next]) {
				next++
			}
			if next > hi || encodedSize(text[:next]) > size {
				break
			}
			lo = next
			continue
		}
		if encodedSize(text[:mid]) <= size {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return strings.Clone(text[:lo])
}

// runeStart moves i back to the start of the rune it falls in.
func runeStart(text string, i int) int {
	for i > 0 && i < len(text) && !utf8.RuneStart(text[i]) {
		i--
	}
	return i
}

func encodedSize(value any) int {
	raw, err := json.Marshal(value)
	if err != nil {
		return 0
	}
	return len(raw)
}
