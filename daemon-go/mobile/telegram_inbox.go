package mobile

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Telegram as a surface of the human inbox (#466). The daemon pushes each
// inbox item as an inbox_item frame; the bridge renders it, threads it under
// the earlier message on the same ask when the daemon names one, and answers
// with a delivery_ack receipt: pushed (with the Telegram message_id) or failed
// (with an error class, never the error text).
//
// It renders the way a Telegram bot natively does. A plain item is just a
// message. A choice question shows its options as buttons; any other ask is
// answered with Telegram's own Reply. Read state is implicit: whenever the
// human writes or taps in the chat, every item pushed here is marked read.
// All of it goes back through the daemon's /inbox routes, so whatever the
// human does here is visible on every other surface.

// inboxHoldCapability matches proto.CapInboxHold: this bridge answers
// surface_hold (DaemonPeer arms its release), so quiet hours may hold it.
const inboxHoldCapability = "inbox_hold"

// inboxSurfaceCapability matches proto.CapInboxSurface.
const inboxSurfaceCapability = "inbox_surface"

// telegramMessageLimit leaves headroom under Telegram's 4096-character cap
// for the sender header.
const telegramMessageLimit = 3900

// pushAttempts bounds retries of one Telegram call within a push.
const pushAttempts = 3

// telegramError is a Telegram failure with its class, for receipts. Its text
// never contains the bot token.
type telegramError struct {
	class      string // network | rate_limited | too_long | bad_entities | rejected | other
	msg        string
	retryAfter time.Duration
}

func (e *telegramError) Error() string { return "telegram: " + e.msg }

func classifyTelegramError(code int, description string, retryAfter int) error {
	class := "other"
	switch {
	case code == http.StatusTooManyRequests:
		class = "rate_limited"
	case strings.Contains(strings.ToLower(description), "too long"):
		class = "too_long"
	case strings.Contains(strings.ToLower(description), "can't parse entities"):
		// The HTML a body rendered to was refused: the caller resends it
		// as plain text, so the message is never lost to its formatting.
		class = "bad_entities"
	case code == http.StatusBadRequest || code == http.StatusForbidden:
		class = "rejected"
	}
	return &telegramError{class: class, msg: description, retryAfter: time.Duration(retryAfter) * time.Second}
}

func errorClass(err error) string {
	var te *telegramError
	if errors.As(err, &te) {
		return te.class
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "network"
	}
	return "other"
}

// redact removes the bot token, which Go's HTTP errors carry inside the URL.
func (b *Telegram) redact(text string) string {
	if b.token == "" {
		return text
	}
	return strings.ReplaceAll(text, b.token, "<redacted>")
}

func (b *Telegram) enqueueInboxItem(ctx context.Context, frame map[string]any) error {
	select {
	case b.inbox <- frame:
		return nil
	default:
		// Never block the read loop. A full queue is a failed push the sender
		// can see, not a silent drop.
		return b.writeReceipt(ctx, textField(frame, "delivery_id"), nil, errors.New("queue full"), "overloaded")
	}
}

func (b *Telegram) inboxWorker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case frame := <-b.inbox:
			if textField(frame, "type") == "inbox_resolved" {
				markCtx, cancel := context.WithTimeout(ctx, b.pushTimeout)
				if err := b.onInboxResolved(markCtx, frame); err != nil {
					fmt.Printf("telegram: mark %s %s: %v\n", textField(frame, "item_id"), textField(frame, "resolution"), err)
				}
				cancel()
				continue
			}
			b.handleInboxItem(ctx, frame)
		}
	}
}

// handleInboxItem renders one item and reports the receipt.
func (b *Telegram) handleInboxItem(ctx context.Context, frame map[string]any) {
	pushCtx, cancel := context.WithTimeout(ctx, b.pushTimeout)
	defer cancel()
	item, _ := frame["item"].(map[string]any)
	deliveryID := textField(frame, "delivery_id")
	if item == nil || deliveryID == "" {
		return
	}
	refs, err := b.pushInboxItem(pushCtx, item, textField(frame, "reply_to_ref"))
	class := ""
	if err != nil {
		class = errorClass(err)
		fmt.Printf("telegram: inbox push %s failed (%s): %s\n", deliveryID, class, b.redact(err.Error()))
	}
	if werr := b.writeReceipt(ctx, deliveryID, refs, err, class); werr != nil {
		fmt.Printf("telegram: inbox receipt %s not sent: %v\n", deliveryID, werr)
	}
}

// writeReceipt acks a push. surface_ref is the first message (the thread
// anchor); surface_refs lists every message rendered, even on a partial
// failure, so a reply to any chunk reaches the item.
func (b *Telegram) writeReceipt(ctx context.Context, deliveryID string, refs []string, err error, class string) error {
	receipt := map[string]any{"type": "delivery_ack", "delivery_id": deliveryID, "message_type": "inbox_item", "status": "pushed"}
	if err != nil {
		receipt["status"], receipt["error_class"] = "failed", class
	}
	if len(refs) > 0 {
		receipt["surface_ref"], receipt["surface_refs"] = refs[0], refs
	}
	return b.writeFrame(ctx, receipt)
}

// pushInboxItem sends the item (split when long) and returns the id of every
// message it rendered, in order.
func (b *Telegram) pushInboxItem(ctx context.Context, item map[string]any, replyToRef string) ([]string, error) {
	id := textField(item, "id")
	header := inboxHeader(item)
	chunks := mdChunks(telegramStyle, htmlEscape(header), header, textField(item, "text"), telegramMessageLimit)
	var refs []string
	for index, chunk := range chunks {
		payload := map[string]any{"chat_id": b.chatID, "text": chunk.rich, "parse_mode": "HTML"}
		if index == 0 && replyToRef != "" {
			if refID, err := strconv.ParseInt(replyToRef, 10, 64); err == nil {
				payload["reply_parameters"] = map[string]any{"message_id": refID, "allow_sending_without_reply": true}
			}
		}
		if index == len(chunks)-1 {
			if markup := b.inboxMarkup(id, item); markup != nil {
				payload["reply_markup"] = markup
			}
		}
		b.owedKeyboard(payload)
		var sent struct {
			MessageID int64 `json:"message_id"`
		}
		if err := b.sendFormatted(ctx, payload, chunk, &sent); err != nil {
			return refs, err
		}
		refs = append(refs, strconv.FormatInt(sent.MessageID, 10))
		b.noteShown(sent.MessageID)
	}
	if attachments, ok := item["attachments"].([]any); ok {
		for _, raw := range attachments {
			attachment, _ := raw.(map[string]any)
			if err := b.sendAttachment(ctx, attachment); err != nil {
				// The message itself landed; a failed attachment is told to
				// the human in-line rather than failing the whole item.
				_ = b.send(ctx, "📎 attachment delivery failed: "+errorClass(err), nil)
			}
		}
	}
	return refs, nil
}

// callWithRetry retries network failures and rate limits a bounded number of
// times; anything Telegram rejects outright fails at once.
func (b *Telegram) callWithRetry(ctx context.Context, method string, payload, output any) error {
	var err error
	for attempt := 1; attempt <= pushAttempts; attempt++ {
		if err = b.call(ctx, method, payload, output); err == nil {
			return nil
		}
		var te *telegramError
		if !errors.As(err, &te) || (te.class != "network" && te.class != "rate_limited") || attempt == pushAttempts {
			return err
		}
		wait := b.retryDelay * time.Duration(attempt)
		if te.retryAfter > wait {
			wait = te.retryAfter
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return err
		case <-timer.C:
		}
	}
	return err
}

func inboxHeader(item map[string]any) string {
	prefix := map[string]string{"ask": "❓ ", "answer": "↩ ", "broadcast": "📢 "}[textField(item, "kind")]
	return prefix + senderLabel(textField(item, "from_label"), textField(item, "from"), item["from_remote"])
}

// inboxMarkup is the buttons an item carries: the options of a choice
// question, and Done on any other question, which closes it without words;
// nothing on anything else (a reply is Telegram's Reply). Callback data stays well under Telegram's 64
// bytes ("ix:o:inb-xxxxxxxx:N").
func (b *Telegram) inboxMarkup(id string, item map[string]any) any {
	question, _ := item["question"].(map[string]any)
	switch {
	case textField(item, "kind") != "ask":
		return nil
	case question["kind"] != "choice":
		return map[string]any{"inline_keyboard": []any{[]any{map[string]string{"text": "✓ Done", "callback_data": "ix:a:" + id}}}}
	}
	rows := []any{}
	options, _ := question["options"].([]any)
	ids := []string{}
	for _, raw := range options {
		option, _ := raw.(map[string]any)
		optionID := textField(option, "id")
		if optionID == "" {
			continue
		}
		title := firstText(textField(option, "title"), optionID)
		rows = append(rows, []any{map[string]string{"text": title, "callback_data": fmt.Sprintf("ix:o:%s:%d", id, len(ids))}})
		ids = append(ids, optionID)
	}
	b.rememberOptions(id, ids)
	if textField(question, "scope") == "tool_permission" {
		rows = append(rows, []any{map[string]string{"text": "✗ Deny", "callback_data": "deny:" + textField(item, "correlation_id")}})
	}
	if len(rows) == 0 {
		return nil
	}
	return map[string]any{"inline_keyboard": rows}
}

func (b *Telegram) rememberOptions(key string, ids []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.options) >= 100 {
		for stale := range b.options {
			delete(b.options, stale)
			break
		}
	}
	b.options[key] = ids
}

// onInboxCallback handles "o:<id>:<n>" (choice) and "a:<id>" (Done).
// "s:<id>" (seen) is no longer rendered but still works on messages already
// in a chat.
func (b *Telegram) onInboxCallback(ctx context.Context, data string, messageID int64) error {
	parts := strings.Split(data, ":")
	if len(parts) < 2 {
		return nil
	}
	action, id := parts[0], parts[1]
	switch action {
	case "s":
		var result map[string]any
		resp, err := b.daemon.JSON(ctx, http.MethodPost, "/inbox/"+id+"/read", map[string]any{"surface": "telegram"}, &result)
		if err != nil || resp.StatusCode >= 300 {
			return b.send(ctx, "✗ Couldn't mark read: "+daemonDetail(result, resp, err), nil)
		}
		return nil
	case "a":
		return b.replyInbox(ctx, id, messageID, map[string]any{"surface": "telegram", "text": ""}, "✓ Done")
	case "o":
		if len(parts) != 3 {
			return nil
		}
		index, _ := strconv.Atoi(parts[2])
		b.mu.Lock()
		ids := b.options[id]
		b.mu.Unlock()
		if index < 0 || index >= len(ids) {
			return b.send(ctx, "That choice is no longer available.", nil)
		}
		return b.replyInbox(ctx, id, messageID, map[string]any{"surface": "telegram", "option_id": ids[index]}, "✓ Answered")
	}
	return nil
}

// replyInbox replies on item id from a tap on messageID: once it lands, the
// message's buttons go (there is nothing left to tap) and done says so.
func (b *Telegram) replyInbox(ctx context.Context, id string, messageID int64, payload map[string]any, done string) error {
	var result map[string]any
	resp, err := b.daemon.JSON(ctx, http.MethodPost, "/inbox/"+id+"/reply", payload, &result)
	if err != nil || resp.StatusCode >= 300 {
		return b.send(ctx, "✗ Reply failed: "+daemonDetail(result, resp, err), nil)
	}
	b.clearKeyboard(ctx, messageID)
	return b.send(ctx, done, nil)
}

// clearKeyboard takes the buttons off messageID. A message without buttons
// answers "not modified"; that is fine.
func (b *Telegram) clearKeyboard(ctx context.Context, messageID int64) {
	if messageID == 0 {
		return
	}
	_ = b.call(ctx, "editMessageReplyMarkup", map[string]any{"chat_id": b.chatID, "message_id": messageID,
		"reply_markup": map[string]any{"inline_keyboard": []any{}}}, nil)
}

// onReply sends a Telegram reply-to as a reply on the inbox item that message
// rendered. handled is false when the message is not an inbox item (or the
// daemon has no inbox), so the caller treats the text as an ordinary message.
func (b *Telegram) onReply(ctx context.Context, replyTo int64, text string, messageID int64) (handled bool, err error) {
	return b.replyOn(ctx, replyTo, text, messageID, false, nil)
}

// onPlainAnswer answers the ask the human just read: plain text answers an
// open ask only when that ask is the newest message in the chat, the one right
// before the human's own (message ids in a private chat count both sides).
// Anything else between them, a later push or the human's own message, means
// the text is new, so it is a new message to the orchestrator.
func (b *Telegram) onPlainAnswer(ctx context.Context, text string, messageID int64) (handled bool, err error) {
	if messageID <= 1 {
		return false, nil
	}
	return b.replyOn(ctx, messageID-1, text, messageID, true, nil)
}

func (b *Telegram) replyOn(ctx context.Context, replyTo int64, text string, messageID int64, answerOnly bool, attachments []map[string]any) (handled bool, err error) {
	if replyTo == 0 {
		return false, nil
	}
	payload := map[string]any{
		"surface": "telegram", "surface_ref": strconv.FormatInt(replyTo, 10),
		"ref": strconv.FormatInt(messageID, 10), "text": text,
	}
	if len(attachments) > 0 {
		payload["attachments"] = attachments
	}
	if messageID != 0 {
		// A redelivered update (after a timeout here) gets the first outcome
		// back rather than answering twice or opening a new ask (#725).
		payload["message_ref"] = strconv.FormatInt(messageID, 10)
	}
	if answerOnly {
		payload["answer_only"] = true
	}
	var result map[string]any
	resp, err := b.daemon.JSON(ctx, http.MethodPost, "/inbox/reply", payload, &result)
	if err != nil {
		return true, err
	}
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusServiceUnavailable || answerOnly && resp.StatusCode >= 300 {
		// A guessed answer that did not land must not lose the message: it
		// goes on as ordinary text.
		return false, nil
	}
	if resp.StatusCode >= 300 {
		return true, b.send(ctx, "✗ Reply failed: "+daemonDetail(result, resp, nil), nil)
	}
	if messageID != 0 {
		_ = b.react(ctx, messageID, reactionSent)
		b.noteSent(ctx, textField(result, "sent_item"), messageID)
		if answerOnly {
			b.confirmEarlierAnswer(ctx, result, replyTo, messageID)
		}
	}
	return true, nil
}

// confirmEarlierAnswer consumes only the successful operation's snapshot, never
// a later lookup/cache. Confirmation is one best-effort attempt, not part of the
// reply transaction: a failed/ambiguous Bot API call must not replay the reply.
func (b *Telegram) confirmEarlierAnswer(ctx context.Context, result map[string]any, adjacentRef, messageID int64) {
	if messageID <= 1 || adjacentRef <= 0 || adjacentRef >= messageID || result["ok"] != true {
		return
	}
	action := textField(result, "action")
	if action != "acked" && action != "answered" {
		return
	}
	if raw, exists := result["duplicate"]; exists {
		duplicate, valid := raw.(bool)
		if !valid || duplicate {
			return
		}
	}
	snapshot, ok := result["answered_earlier"].(map[string]any)
	if !ok {
		return
	}
	id, cid := textField(snapshot, "item_id"), textField(snapshot, "correlation_id")
	safeID := func(s string, max int) bool {
		return s != "" && len(s) <= max && utf8.ValidString(s) && strings.IndexFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) < 0
	}
	if !safeID(id, 128) || !strings.HasPrefix(id, "inb-") || !safeID(cid, 256) || id != textField(result, "item_id") || cid != textField(result, "correlation_id") {
		return
	}
	excerpt, ok := snapshot["excerpt"].(string)
	if !ok || len(excerpt) > 800 || !utf8.ValidString(excerpt) || utf8.RuneCountInString(excerpt) > 200 {
		return
	}
	preview := []rune(strings.Join(strings.Fields(excerpt), " "))
	if len(preview) > 80 {
		preview = append(preview[:79], '…')
	}
	text := "✓ Answered #" + cid
	if len(preview) > 0 {
		text += ": " + string(preview)
	}
	anchor := messageID
	if ref, err := strconv.ParseInt(textField(snapshot, "surface_ref"), 10, 64); err == nil && ref > 0 && ref < adjacentRef {
		anchor = ref
	}
	payload := map[string]any{"chat_id": b.chatID, "text": text, "reply_parameters": map[string]any{"message_id": anchor, "allow_sending_without_reply": true}}
	if err := b.call(ctx, "sendMessage", payload, nil); err != nil {
		class := "unknown"
		var te *telegramError
		if errors.As(err, &te) {
			class = te.class
		}
		log.Printf("telegram: earlier-answer confirmation failed (%s)", class)
	}
}

func (b *Telegram) noteShown(id int64) {
	b.mu.Lock()
	if id > b.lastShown {
		b.lastShown = id
	}
	b.mu.Unlock()
}

// tapHorizon is how far a button tap reads. A tap means everything already
// in the chat was seen, and the tapped message is usually older than that,
// so the horizon is the newest message the bridge had pushed when the tap
// arrived (at least the tapped one). After a restart it is learned once,
// lazily, as the highest Telegram message id the daemon has receipted (a
// surface-filtered list is in delivery order, not creation order).
// Callbacks carry no timestamp, so a tap handled after a later push reads
// that push too; Telegram expires callbacks quickly, and that small
// over-read is accepted.
func (b *Telegram) tapHorizon(ctx context.Context, tapped int64) int64 {
	b.mu.Lock()
	known := b.lastShown
	b.mu.Unlock()
	if known == 0 {
		var list struct {
			Items []struct {
				Pushes []struct {
					Surface    string `json:"surface"`
					SurfaceRef string `json:"surface_ref"`
				} `json:"pushes"`
			} `json:"items"`
		}
		if resp, err := b.daemon.JSON(ctx, http.MethodGet, "/inbox?surface=telegram&limit=1", nil, &list); err == nil && resp.StatusCode < 300 {
			for _, item := range list.Items {
				for _, push := range item.Pushes {
					if ref, err := strconv.ParseInt(push.SurfaceRef, 10, 64); err == nil && push.Surface == "telegram" {
						b.noteShown(ref)
					}
				}
			}
		}
		b.mu.Lock()
		known = b.lastShown
		b.mu.Unlock()
	}
	return max(known, tapped)
}

// markShownRead marks read every unread item this chat showed at or before
// horizon, a Telegram message id. Telegram has no read state for a bot's
// messages; the human writing or tapping in the chat is the native sign they
// have seen it. Message ids grow with every message in the chat. A message
// reads up to its own id, so an item pushed after it stays unread and a
// message replayed after an outage reads only what preceded it. A tap reads
// up to tapHorizon. It runs before the update is acted on, so an agent's
// answer to this very update stays unread. Best effort: a failure leaves
// items unread, which only means another surface still shows them as new.
func (b *Telegram) markShownRead(ctx context.Context, horizon int64) {
	if horizon <= 0 {
		return
	}
	const page = 100
	query := fmt.Sprintf("/inbox?unread=1&surface=telegram&through_ref=%d&limit=%d", horizon, page)
	for {
		var list struct {
			Items []struct {
				ID     string `json:"id"`
				Pushes []struct {
					Surface    string `json:"surface"`
					Status     string `json:"status"`
					SurfaceRef string `json:"surface_ref"`
				} `json:"pushes"`
			} `json:"items"`
		}
		resp, err := b.daemon.JSON(ctx, http.MethodGet, query, nil, &list)
		if err != nil || resp.StatusCode >= 300 {
			return
		}
		marked := 0
		for _, item := range list.Items {
			shown := false
			for _, push := range item.Pushes {
				ref, err := strconv.ParseInt(push.SurfaceRef, 10, 64)
				if push.Surface == "telegram" && push.Status == "pushed" && (push.SurfaceRef == "" || err == nil && ref <= horizon) {
					shown = true
				}
			}
			if !shown {
				continue
			}
			if resp, err := b.daemon.JSON(ctx, http.MethodPost, "/inbox/"+item.ID+"/read", map[string]any{"surface": "telegram"}, nil); err != nil || resp.StatusCode >= 300 {
				fmt.Printf("telegram: mark %s read failed\n", item.ID)
				continue
			}
			marked++
		}
		// Every item on a full page was read, so the next page holds the
		// rest; anything less means the sweep is done (or stuck).
		if len(list.Items) < page || marked < len(list.Items) {
			return
		}
	}
}

func daemonDetail(result map[string]any, resp *http.Response, err error) string {
	if err != nil {
		return err.Error()
	}
	if detail := textField(result, "detail"); detail != "" {
		return detail
	}
	if resp != nil {
		return resp.Status
	}
	return "unknown error"
}

// splitMessage cuts text into chunks of at most limit runes, preferring a
// newline boundary in the second half of each chunk.
func splitMessage(text string, limit int) []string {
	var chunks []string
	for utf8.RuneCountInString(text) > limit {
		runes := []rune(text)
		cut := limit
		for i := limit; i > limit/2; i-- {
			if runes[i-1] == '\n' {
				cut = i
				break
			}
		}
		chunks = append(chunks, string(runes[:cut]))
		text = string(runes[cut:])
	}
	return append(chunks, text)
}

// onInboxResolved marks the messages that rendered an item its sender closed
// (#732): their buttons go, and one reply under the first says who closed it
// and why. A bot can only replace a message's text with all of it, so the
// note is a reply rather than an edit of the original.
func (b *Telegram) onInboxResolved(ctx context.Context, message map[string]any) error {
	var refs []int64
	rawRefs, _ := message["refs"].([]any)
	for _, raw := range rawRefs {
		if ref, err := strconv.ParseInt(fmt.Sprint(raw), 10, 64); err == nil {
			refs = append(refs, ref)
		}
	}
	if len(refs) == 0 {
		return nil
	}
	for _, ref := range refs {
		b.clearKeyboard(ctx, ref)
	}
	note := resolvedNote(message)
	return b.call(ctx, "sendMessage", map[string]any{"chat_id": b.chatID, "text": note,
		"reply_parameters": map[string]any{"message_id": refs[0], "allow_sending_without_reply": true}}, nil)
}

// sendFormatted sends a chunk as HTML, and once more as the plain text the
// agent wrote if Telegram refuses the HTML ("can't parse entities").
func (b *Telegram) sendFormatted(ctx context.Context, payload map[string]any, chunk mdChunk, output any) error {
	return b.callFormatted(ctx, "sendMessage", payload, chunk, output)
}

// callFormatted sends or edits (method) a chunk as Telegram HTML, and once
// more as the plain text the agent wrote when Telegram refuses the HTML.
func (b *Telegram) callFormatted(ctx context.Context, method string, payload map[string]any, chunk mdChunk, output any) error {
	err := b.callWithRetry(ctx, method, payload, output)
	if errorClass(err) != "bad_entities" {
		return err
	}
	delete(payload, "parse_mode")
	payload["text"] = chunk.plain
	return b.callWithRetry(ctx, method, payload, output)
}
