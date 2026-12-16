package mobile

import (
	"context"
	"log"
	"strconv"
	"strings"
	"time"
)

// echo shows one of the human's sends from another surface in the chat
// (echo.go): a new one as a muted message recorded as the item's rendering
// here, so a swipe-reply to it continues the send's thread; a known one by
// editing that message's state line when the state changed. A delivery
// caveat (#1435) is a note under the echo, posted once when it appears, so
// the echo's own text, and its split into messages, never moves. Every
// message the echo and its note took is recorded as the item's, so a reply
// to any of them continues the send's thread (#1444).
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
	header := echoHeader(send)
	chunks := mdChunks(telegramStyle, htmlEscape(header), header, send.Text, telegramMessageLimit)
	var first int64
	var rest []string // the echo's other messages, so a reply to one finds the send
	if ref := b.daemon.RenderedRef(ctx, id, "telegram"); ref != "" {
		messageID, err := strconv.ParseInt(ref, 10, 64)
		if err != nil {
			return
		}
		first = messageID
		if prev.state != send.State || !prev.known {
			payload := map[string]any{"chat_id": b.chatID, "message_id": messageID, "text": chunks[0].rich, "parse_mode": "HTML"}
			if err := b.callFormatted(ctx, "editMessageText", payload, chunks[0], nil); err != nil && !strings.Contains(err.Error(), "message is not modified") {
				log.Printf("telegram: echo %s: edit failed: %v", id, err)
				return
			}
		}
	} else {
		for i, chunk := range chunks {
			payload := map[string]any{"chat_id": b.chatID, "text": chunk.rich, "parse_mode": "HTML", "disable_notification": true}
			b.owedKeyboard(payload)
			var sent struct {
				MessageID int64 `json:"message_id"`
			}
			if err := b.callFormatted(ctx, "sendMessage", payload, chunk, &sent); err != nil {
				log.Printf("telegram: echo %s: send failed: %v", id, err)
				// The parts already shown are the item's: a reply to one
				// continues the thread, as for an inbox push (#1444).
				if first != 0 {
					if err := b.daemon.RecordRendered(ctx, id, "telegram", strconv.FormatInt(first, 10), rest...); err != nil {
						log.Printf("telegram: echo %s: %v", id, err)
					}
				}
				return
			}
			if i == 0 {
				first = sent.MessageID
			} else {
				rest = append(rest, strconv.FormatInt(sent.MessageID, 10))
			}
			b.noteShown(sent.MessageID)
		}
		if err := b.daemon.RecordRendered(ctx, id, "telegram", strconv.FormatInt(first, 10), rest...); err != nil {
			log.Printf("telegram: echo %s: %v", id, err)
		}
	}
	// A note posted earlier whose record failed is recorded now, not
	// posted again.
	pending := prev.note
	if pending != "" {
		if err := b.daemon.RecordRendered(ctx, id, "telegram", strconv.FormatInt(first, 10), pending); err != nil {
			log.Printf("telegram: echo %s: record caveat note: %v", id, err)
		} else {
			pending = ""
		}
	}
	if send.Warning != "" && send.Warning != prev.warning {
		note := map[string]any{"chat_id": b.chatID, "text": "⚠️ " + send.Warning, "disable_notification": true,
			"reply_parameters": map[string]any{"message_id": first, "allow_sending_without_reply": true}}
		var sent struct {
			MessageID int64 `json:"message_id"`
		}
		if err := b.call(ctx, "sendMessage", note, &sent); err != nil {
			log.Printf("telegram: echo %s: caveat note failed: %v", id, err)
			send.Warning = prev.warning // tried again on the next event
		} else if sent.MessageID != 0 {
			// A reply to the note continues the send's thread, as one to the
			// echo does, rather than starting a new message (#1444).
			note := strconv.FormatInt(sent.MessageID, 10)
			if err := b.daemon.RecordRendered(ctx, id, "telegram", strconv.FormatInt(first, 10), note); err != nil {
				log.Printf("telegram: echo %s: record caveat note: %v", id, err)
				pending = note // recorded on the next event
			}
		}
	}
	b.noteEcho(id, echoState{known: true, state: send.State, warning: send.Warning, note: pending})
}

// echoState is what an echo last showed: its state line and the caveat
// noted under it. known is false for a new echo, or one from before a
// restart, which is then edited once.
type echoState struct {
	known          bool
	state, warning string
	note           string // a caveat note posted but not yet recorded as the item's
}

// echoShown is what an echo last showed.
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
