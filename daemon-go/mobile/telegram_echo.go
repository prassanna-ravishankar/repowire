package mobile

import (
	"context"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"
)

// echo shows one of the human's sends from another surface in the chat
// (echo.go): a new one as muted messages recorded as the item's rendering
// here, so a swipe-reply to it continues the send's thread; a known one by
// editing its first message's state line when the state changed. A delivery
// caveat (#1435) is a note under the echo, posted once when it appears, so
// the echo's own text, and its split into messages, never moves. Every
// message the echo and its note took is recorded as the item's, so a reply
// to any of them continues the send's thread (#1444); a record that failed
// is retried on the next event, and nothing is posted twice.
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
	next := prev
	header := echoHeader(send)
	chunks := mdChunks(telegramStyle, htmlEscape(header), header, send.Text, telegramMessageLimit)
	recorded := false
	if ref := b.daemon.RenderedRef(ctx, id, "telegram"); ref != "" {
		messageID, err := strconv.ParseInt(ref, 10, 64)
		if err != nil {
			return
		}
		recorded, next.first = true, messageID
	}
	// record makes every message posted so far the item's: the first as its
	// rendering, the rest as refs a reply also finds. What fails stays
	// pending, noted with the echo, for the next event.
	record := func() {
		if next.first == 0 || recorded && len(next.unrecorded) == 0 {
			return
		}
		if err := b.daemon.RecordRendered(ctx, id, "telegram", strconv.FormatInt(next.first, 10), next.unrecorded...); err != nil {
			log.Printf("telegram: echo %s: %v", id, err)
			return
		}
		recorded, next.unrecorded = true, nil
		b.noteEcho(id, next)
	}
	record()
	if next.first != 0 {
		if prev.state != send.State || !prev.known {
			payload := map[string]any{"chat_id": b.chatID, "message_id": next.first, "text": chunks[0].rich, "parse_mode": "HTML"}
			if err := b.callFormatted(ctx, "editMessageText", payload, chunks[0], nil); err != nil && !strings.Contains(err.Error(), "message is not modified") {
				log.Printf("telegram: echo %s: edit failed: %v", id, err)
				return
			}
		}
	} else {
		var first int64
		var rest []string
		for i, chunk := range chunks {
			payload := map[string]any{"chat_id": b.chatID, "text": chunk.rich, "parse_mode": "HTML", "disable_notification": true}
			b.owedKeyboard(payload)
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
		next.first, next.unrecorded = first, append(next.unrecorded, rest...)
		record()
	}
	next.known, next.state = true, send.State
	if send.Warning != "" && send.Warning != prev.warning {
		note := map[string]any{"chat_id": b.chatID, "text": "⚠️ " + send.Warning, "disable_notification": true,
			"reply_parameters": map[string]any{"message_id": next.first, "allow_sending_without_reply": true}}
		var sent struct {
			MessageID int64 `json:"message_id"`
		}
		if err := b.call(ctx, "sendMessage", note, &sent); err != nil {
			log.Printf("telegram: echo %s: caveat note failed: %v", id, err)
		} else {
			next.warning = send.Warning
			if sent.MessageID != 0 {
				next.unrecorded = append(next.unrecorded, strconv.FormatInt(sent.MessageID, 10))
			}
		}
	}
	record()
	b.noteEcho(id, next)
}

// echoState is what an echo last showed: its state line and the caveat
// noted under it. known is false for a new echo, or one from before a
// restart, which is then edited once.
type echoState struct {
	known          bool
	state, warning string
	first          int64    // the echo's first message, once all of it was sent
	unrecorded     []string // its later parts and note, sent but not yet recorded as the item's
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

// recordPendingEcho records the echo that owns ref, one of its messages
// whose record is still pending, so a reply to it finds the send. linked is
// false when no echo here holds ref pending.
func (b *Telegram) recordPendingEcho(ctx context.Context, ref string) (linked bool, err error) {
	b.mu.Lock()
	var id string
	var st echoState
	for itemID, e := range b.echoes {
		if e.first != 0 && (strconv.FormatInt(e.first, 10) == ref || slices.Contains(e.unrecorded, ref)) {
			id, st = itemID, e
			break
		}
	}
	b.mu.Unlock()
	if id == "" {
		return false, nil
	}
	if err := b.daemon.RecordRendered(ctx, id, "telegram", strconv.FormatInt(st.first, 10), st.unrecorded...); err != nil {
		return false, err
	}
	b.mu.Lock()
	if e, ok := b.echoes[id]; ok && e.first == st.first {
		e.unrecorded = slices.DeleteFunc(e.unrecorded, func(r string) bool { return slices.Contains(st.unrecorded, r) })
		b.echoes[id] = e
	}
	b.mu.Unlock()
	return true, nil
}
