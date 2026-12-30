package mobile

import (
	"context"
	"log"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// echo shows one of the human's sends from another surface in the chat
// (echo.go): a new one as a muted message recorded as the item's rendering
// here, so a swipe-reply to any of its messages continues the send's thread
// (#1444); a known one by editing its first message's state line when the
// state or the delivery caveat changed. The body is split as if the state
// line always took echoStateBudget, so that edit never moves a boundary
// between messages (#1440).
func (b *Telegram) echo(ctx context.Context, event map[string]any) {
	if !echoNeeded(event, "telegram") {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	id, peer := textField(event, "item_id"), textField(event, "peer")
	send, ok := b.daemon.EchoSend(ctx, peer, id)
	if !ok {
		return
	}
	prev := b.echoShown(id)
	chunks := echoChunks(send)
	ref := b.daemon.RenderedRef(ctx, id, "telegram")
	if ref == "" && len(prev.unrecorded) > 0 {
		// Shown here but not recorded: record it now rather than post it again.
		if err := b.daemon.RecordRendered(ctx, id, "telegram", prev.unrecorded[0], prev.unrecorded[1:]...); err != nil {
			log.Printf("telegram: echo %s: %v", id, err)
			return
		}
		ref = prev.unrecorded[0]
	}
	if ref != "" {
		messageID, err := strconv.ParseInt(ref, 10, 64)
		if err != nil {
			return
		}
		if prev.state != send.State || prev.warning != send.Warning || !prev.known {
			payload := map[string]any{"chat_id": b.chatID, "message_id": messageID, "text": chunks[0].rich, "parse_mode": "HTML"}
			if err := b.callFormatted(ctx, "editMessageText", payload, chunks[0], nil); err != nil && !strings.Contains(err.Error(), "message is not modified") {
				log.Printf("telegram: echo %s: edit failed: %v", id, err)
				return
			}
		}
	} else {
		var first int64
		var rest []string // the echo's other messages, so a reply to one finds the send
		for i, chunk := range chunks {
			payload := map[string]any{"chat_id": b.chatID, "text": chunk.rich, "parse_mode": "HTML", "disable_notification": true}
			if i > 0 {
				// Never the first message: Telegram will not let a bot edit a
				// message sent with a reply keyboard, and its state line is
				// edited.
				b.owedKeyboard(payload)
			}
			var sent struct {
				MessageID int64 `json:"message_id"`
			}
			if err := b.callFormatted(ctx, "sendMessage", payload, chunk, &sent); err != nil {
				log.Printf("telegram: echo %s: send failed: %v", id, err)
				return
			}
			if i == 0 {
				first = sent.MessageID
			} else {
				rest = append(rest, strconv.FormatInt(sent.MessageID, 10))
			}
			b.noteShown(sent.MessageID)
		}
		err := b.daemon.RecordRendered(ctx, id, "telegram", strconv.FormatInt(first, 10), rest...)
		if err != nil { // once more now: the next event for this send may never come
			err = b.daemon.RecordRendered(ctx, id, "telegram", strconv.FormatInt(first, 10), rest...)
		}
		if err != nil {
			log.Printf("telegram: echo %s: %v", id, err)
			b.noteEcho(id, echoState{known: true, state: send.State, warning: send.Warning, unrecorded: append([]string{strconv.FormatInt(first, 10)}, rest...)})
			return
		}
	}
	b.noteEcho(id, echoState{known: true, state: send.State, warning: send.Warning})
}

// echoState is what an echo last showed in its state line: the state and
// the caveat. known is false for a new echo, or one from before a
// restart, which is then edited once. unrecorded holds the messages of an
// echo whose record failed, first message first, so the next event records
// them instead of posting the echo again.
type echoState struct {
	known          bool
	state, warning string
	unrecorded     []string
}

// echoShown is what an echo last showed.
// echoStateBudget is the room, in rendered runes, an echo's first message
// keeps for its state line. Every state line fits it, so the body splits the
// same whatever the state (#1440).
const echoStateBudget = 96

// echoChunks is an echo's messages: the header, then the body, split as if
// the state line took echoStateBudget. A state line longer than that (a
// state the bridge does not know) splits with the header as it is.
func echoChunks(send echoSend) []mdChunk {
	address, line := echoAddress(send), echoStateLine(send)
	if utf8.RuneCountInString(htmlEscape(line)) > echoStateBudget {
		header := address + line
		return mdChunks(telegramStyle, htmlEscape(header), header, send.Text, telegramMessageLimit)
	}
	room := strings.Repeat("x", echoStateBudget)
	rich, plain := htmlEscape(address)+room, address+room
	chunks := mdChunks(telegramStyle, rich, plain, send.Text, telegramMessageLimit)
	chunks[0].rich = htmlEscape(address+line) + strings.TrimPrefix(chunks[0].rich, rich)
	chunks[0].plain = address + line + strings.TrimPrefix(chunks[0].plain, plain)
	return chunks
}

func (b *Telegram) echoShown(id string) echoState {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.echoes[id]
}

func (b *Telegram) noteEcho(id string, state echoState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.echoes == nil || len(b.echoes) > 512 {
		b.echoes = map[string]echoState{}
	}
	b.echoes[id] = state
}

// owedKeyboard gives the first message after a start that carries no
// buttons of its own the chat's reply keyboard as it should be: the current
// one, or none when it is off. Telegram keeps the last keyboard it was sent
// until one replaces it, and inbox pushes never carry one, so an old
// keyboard (from the /select commands) would otherwise stay.
func (b *Telegram) owedKeyboard(payload map[string]any) {
	if _, has := payload["reply_markup"]; has {
		return
	}
	b.mu.Lock()
	owed := !b.keyboardSet
	b.keyboardSet = true
	enabled := b.keyboard
	b.mu.Unlock()
	if !owed {
		return
	}
	if enabled {
		payload["reply_markup"] = b.replyKeyboard()
	} else {
		payload["reply_markup"] = map[string]bool{"remove_keyboard": true}
	}
}
