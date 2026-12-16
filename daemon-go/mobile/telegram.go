package mobile

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Telegram struct {
	token   string
	chatID  string
	apiBase string
	daemon  *DaemonPeer
	http    *http.Client

	agents telegramAgents

	mu       sync.Mutex
	offset   int64
	options  map[string][]string
	keyboard bool
	// keyboardSet is whether this run has sent the chat its reply keyboard
	// (or removed it), so an old one never lingers (owedKeyboard).
	keyboardSet bool
	// echoes is the state each echo of the human's sends last showed
	// (telegram_echo.go), so an echo is edited only when its state changes.
	echoes map[string]echoState
	// receipts pairs the human's sends here with their messages, for 👀
	// once an agent reads them (receipts.go).
	receipts readReceipts

	// inbox carries inbox_item frames from the daemon read loop to one
	// worker, so a slow Telegram push never stalls the socket (pings) and
	// items render in arrival order.
	inbox chan map[string]any
	// pushTimeout bounds one item's push, retries included; it stays inside
	// the daemon's receipt window.
	pushTimeout time.Duration
	retryDelay  time.Duration
	// lastShown is the highest Telegram message id this bridge has pushed,
	// the horizon a tap reads up to (see tapHorizon). 0 until known.
	lastShown int64
	// writeFrame sends a frame (a receipt) to the daemon; tests replace it.
	writeFrame func(context.Context, any) error
}

func NewTelegram(token, chatID string, daemon *DaemonPeer) *Telegram {
	daemon.capabilities = append(daemon.capabilities, inboxSurfaceCapability, inboxHoldCapability)
	return &Telegram{
		token: token, chatID: chatID, apiBase: "https://api.telegram.org", daemon: daemon,
		http: &http.Client{Timeout: 40 * time.Second}, options: map[string][]string{}, keyboard: true,
		inbox: make(chan map[string]any, 64), pushTimeout: 45 * time.Second, retryDelay: time.Second,
		writeFrame: daemon.Write,
	}
}

// WithAPIBase points the bridge at another Bot API server: a self-hosted
// one, or a test's.
func (b *Telegram) WithAPIBase(url string) *Telegram {
	b.apiBase = url
	return b
}

func (b *Telegram) Run(ctx context.Context) error {
	if b.token == "" || b.chatID == "" {
		return fmt.Errorf("TELEGRAM_BOT_TOKEN and TELEGRAM_CHAT_ID are required")
	}
	return runTogether(ctx, func(ctx context.Context) error {
		go b.inboxWorker(ctx)
		// The human's sends from other surfaces, echoed here (echo.go), and
		// the read receipts of the ones written here (receipts.go).
		go func() {
			_ = b.daemon.Events(ctx, func(event map[string]any) {
				b.markRead(ctx, event)
				b.echo(ctx, event)
			})
		}()
		return b.daemon.Run(ctx, b.onDaemon)
	}, b.poll)
}

func (b *Telegram) endpoint(method string) string {
	return strings.TrimRight(b.apiBase, "/") + "/bot" + b.token + "/" + method
}

func (b *Telegram) call(ctx context.Context, method string, input any, output any) error {
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.endpoint(method), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.http.Do(req)
	if err != nil {
		return &telegramError{class: "network", msg: b.redact(err.Error())}
	}
	defer resp.Body.Close()
	var envelope struct {
		OK          bool            `json:"ok"`
		ErrorCode   int             `json:"error_code"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return &telegramError{class: "network", msg: b.redact(err.Error())}
	}
	if !envelope.OK {
		return classifyTelegramError(envelope.ErrorCode, envelope.Description, envelope.Parameters.RetryAfter)
	}
	if output != nil && len(envelope.Result) > 0 {
		return json.Unmarshal(envelope.Result, output)
	}
	return nil
}

func (b *Telegram) send(ctx context.Context, text string, markup any) error {
	_, err := b.sendRef(ctx, text, markup)
	return err
}

// sendRef is send, returning the message's id.
func (b *Telegram) sendRef(ctx context.Context, text string, markup any) (int64, error) {
	payload := map[string]any{"chat_id": b.chatID, "text": text}
	if markup != nil {
		payload["reply_markup"] = markup
	} else if b.keyboardEnabled() {
		payload["reply_markup"] = b.replyKeyboard()
		b.noteKeyboardSet()
	} else {
		b.owedKeyboard(payload)
	}
	var sent struct {
		MessageID int64 `json:"message_id"`
	}
	err := b.call(ctx, "sendMessage", payload, &sent)
	return sent.MessageID, err
}

// sendMarkdown sends an agent's body under a plain header, rendered for
// Telegram and split when long; markup goes on the last message.
func (b *Telegram) sendMarkdown(ctx context.Context, header, body string, markup any) error {
	chunks := mdChunks(telegramStyle, htmlEscape(header), header, body, telegramMessageLimit)
	for i, chunk := range chunks {
		payload := map[string]any{"chat_id": b.chatID, "text": chunk.rich, "parse_mode": "HTML"}
		switch {
		case i == len(chunks)-1 && markup != nil:
			payload["reply_markup"] = markup
		case b.keyboardEnabled():
			payload["reply_markup"] = b.replyKeyboard()
			b.noteKeyboardSet()
		default:
			b.owedKeyboard(payload)
		}
		if err := b.sendFormatted(ctx, payload, chunk, nil); err != nil {
			return err
		}
	}
	return nil
}

func (b *Telegram) onDaemon(ctx context.Context, message map[string]any) error {
	if textField(message, "type") == "inbox_item" {
		return b.enqueueInboxItem(ctx, message)
	}
	if textField(message, "type") == "inbox_resolved" {
		// Bot API calls never run on the read loop: the worker marks it,
		// after any render of the item still queued.
		select {
		case b.inbox <- message:
		default:
			fmt.Printf("telegram: queue full; %s keeps its buttons\n", textField(message, "item_id"))
		}
		return nil
	}
	typ, from, text := textField(message, "type"), textField(message, "from_peer"), textField(message, "text")
	prefix := map[string]string{"notify": "", "query": "❓ ", "ask": "❓ ", "broadcast": "📢 "}[typ]
	if _, supported := map[string]bool{"notify": true, "query": true, "ask": true, "broadcast": true}[typ]; !supported {
		return nil
	}
	var markup any
	if typ == "ask" {
		markup = b.askMarkup(textField(message, "correlation_id"), message["question"])
	}
	if err := b.sendMarkdown(ctx, prefix+"@"+from, text, markup); err != nil {
		return err
	}
	if attachments, ok := message["attachments"].([]any); ok {
		for _, raw := range attachments {
			attachment, _ := raw.(map[string]any)
			if err := b.sendAttachment(ctx, attachment); err != nil {
				name := firstText(textField(attachment, "filename"), filepath.Base(textField(attachment, "path")), "attachment")
				_ = b.send(ctx, "📎 "+name+" (delivery failed: "+err.Error()+")", nil)
			}
		}
	}
	return nil
}

func (b *Telegram) askMarkup(cid string, raw any) any {
	if cid == "" {
		return nil
	}
	rows := []any{}
	question, _ := raw.(map[string]any)
	if question["kind"] == "choice" {
		options, _ := question["options"].([]any)
		ids := make([]string, 0, len(options))
		for index, rawOption := range options {
			option, _ := rawOption.(map[string]any)
			id := textField(option, "id")
			if id == "" {
				continue
			}
			ids = append(ids, id)
			title := textField(option, "title")
			if title == "" {
				title = id
			}
			rows = append(rows, []any{map[string]string{"text": title, "callback_data": fmt.Sprintf("answer:%s:%d", cid, index)}})
		}
		b.mu.Lock()
		if len(b.options) >= 100 {
			for stale := range b.options {
				delete(b.options, stale)
				break
			}
		}
		b.options[cid] = ids
		b.mu.Unlock()
		if textField(question, "scope") == "tool_permission" {
			rows = append(rows, []any{map[string]string{"text": "✗ Deny", "callback_data": "deny:" + cid}})
		}
	}
	if len(rows) == 0 {
		rows = append(rows, []any{map[string]string{"text": "✓ Done", "callback_data": "ack:" + cid}})
	}
	return map[string]any{"inline_keyboard": rows}
}

func (b *Telegram) poll(ctx context.Context) error {
	for ctx.Err() == nil {
		b.mu.Lock()
		offset := b.offset
		b.mu.Unlock()
		var updates []map[string]any
		if err := b.call(ctx, "getUpdates", map[string]any{"offset": offset, "timeout": 30}, &updates); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			fmt.Printf("telegram: getUpdates: %v\n", err)
			timer := time.NewTimer(5 * time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil
			case <-timer.C:
			}
			continue
		}
		failed := false
		for _, update := range updates {
			if err := b.handleUpdate(ctx, update); err != nil {
				fmt.Printf("telegram: update failed: %v\n", err)
				// Do not acknowledge a failed update. Telegram will return it
				// again, which makes transient daemon/API failures recoverable.
				failed = true
				break
			}
		}
		if failed {
			timer := time.NewTimer(2 * time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil
			case <-timer.C:
			}
		}
	}
	return nil
}

func (b *Telegram) handleUpdate(ctx context.Context, update map[string]any) error {
	if err := b.onUpdate(ctx, update); err != nil {
		return err
	}
	if id, ok := number(update["update_id"]); ok {
		b.mu.Lock()
		b.offset = int64(id) + 1
		b.mu.Unlock()
	}
	return nil
}

func (b *Telegram) onUpdate(ctx context.Context, update map[string]any) error {
	if callback, ok := update["callback_query"].(map[string]any); ok {
		message, _ := callback["message"].(map[string]any)
		if !b.matchesChat(message) {
			return nil
		}
		b.markShownRead(ctx, b.tapHorizon(ctx, int64(numberOrZero(message["message_id"]))))
		_ = b.call(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": textField(callback, "id")}, nil)
		if strings.HasPrefix(textField(callback, "data"), "ag:") {
			return b.agentCallback(ctx, callback, message)
		}
		return b.onCallback(ctx, textField(callback, "data"), int64(numberOrZero(message["message_id"])))
	}
	message, _ := update["message"].(map[string]any)
	if !b.matchesChat(message) {
		return nil
	}
	b.markShownRead(ctx, int64(numberOrZero(message["message_id"])))
	if handled, err := b.agentMessage(ctx, update, message); handled {
		return err
	}
	if photos, ok := message["photo"].([]any); ok && len(photos) > 0 {
		photo, _ := photos[len(photos)-1].(map[string]any)
		var replyTo int64
		if parent, ok := message["reply_to_message"].(map[string]any); ok {
			replyTo = int64(numberOrZero(parent["message_id"]))
		}
		return b.onPhoto(ctx, textField(photo, "file_id"), textField(message, "caption"), int64(numberOrZero(message["message_id"])), replyTo)
	}
	text := strings.TrimSpace(textField(message, "text"))
	if text == "" {
		return nil
	}
	messageID := int64(numberOrZero(message["message_id"]))
	if replyTo, ok := message["reply_to_message"].(map[string]any); ok {
		if forward, ok := forwardCommand(text); ok {
			return b.onForward(ctx, int64(numberOrZero(replyTo["message_id"])), forward, messageID)
		}
		if isForwardCommand(text) {
			// A /fwd that does not parse is never sent on as an answer.
			return b.send(ctx, "Usage: swipe-reply with /fwd @name and an optional note.", nil)
		}
		if handled, err := b.onReply(ctx, int64(numberOrZero(replyTo["message_id"])), text, messageID); handled || err != nil {
			return err
		}
	} else if plainText(text) {
		return b.sendPlain(ctx, text, messageID)
	}
	return b.onText(ctx, text, messageID)
}

func (b *Telegram) matchesChat(message map[string]any) bool {
	chat, _ := message["chat"].(map[string]any)
	if id, ok := number(chat["id"]); ok {
		return strconv.FormatInt(int64(id), 10) == b.chatID
	}
	return fmt.Sprint(chat["id"]) == b.chatID
}

// onCallback handles a button tap on messageID (0 when unknown).
func (b *Telegram) onCallback(ctx context.Context, data string, messageID int64) error {
	switch {
	case strings.HasPrefix(data, "ix:"):
		return b.onInboxCallback(ctx, strings.TrimPrefix(data, "ix:"), messageID)
	case strings.HasPrefix(data, "ack:"):
		cid := strings.TrimPrefix(data, "ack:")
		var result map[string]any
		resp, err := b.daemon.JSON(ctx, http.MethodPost, "/ack", map[string]any{"correlation_id": cid, "from_peer": b.daemon.Name()}, &result)
		if err != nil || resp.StatusCode >= 300 {
			return fmt.Errorf("ack %s failed", shortID(cid))
		}
		b.clearKeyboard(ctx, messageID)
		return b.send(ctx, "✓ Done", nil)
	case strings.HasPrefix(data, "deny:"):
		return b.answer(ctx, strings.TrimPrefix(data, "deny:"), "", "denied")
	case strings.HasPrefix(data, "answer:"):
		parts := strings.Split(data, ":")
		if len(parts) != 3 {
			return nil
		}
		index, _ := strconv.Atoi(parts[2])
		b.mu.Lock()
		ids := b.options[parts[1]]
		b.mu.Unlock()
		if index < 0 || index >= len(ids) {
			return b.send(ctx, "That choice is no longer available.", nil)
		}
		return b.answer(ctx, parts[1], ids[index], "answered")
	}
	return nil
}

func (b *Telegram) answer(ctx context.Context, cid, option, outcome string) error {
	payload := map[string]any{"correlation_id": cid, "outcome": outcome}
	if option != "" {
		payload["option_id"] = option
	}
	var result map[string]any
	resp, err := b.daemon.JSON(ctx, http.MethodPost, "/answer", payload, &result)
	if err != nil || resp.StatusCode >= 300 {
		return fmt.Errorf("answer %s failed", shortID(cid))
	}
	b.mu.Lock()
	delete(b.options, cid)
	b.mu.Unlock()
	if outcome == "denied" {
		return b.send(ctx, "✗ Denied", nil)
	}
	return b.send(ctx, "✓ Answered", nil)
}

// telegramHelp is what /start and /help say: how this chat talks to the mesh.
const telegramHelp = `Write here to talk to your agents.
• A message goes to the orchestrator. Start it with @name to send it to that agent.
• Swipe-reply to a message to answer it; ✓ Done closes a question without words.
• Swipe-reply with /fwd @name [note] to pass it on to another agent.
• /inbox lists what needs you. /all [n] shows the last n messages. /agents lists the agents.`

// retiredCommand is the old commands' answer: there is no sticky target and
// no ask/notify choice any more (#762 items 3 and 4).
const retiredCommand = "That command is gone. A message goes to the orchestrator, and @name message goes to that agent. 👀 on your message means its agent has read it. /help for more."

func (b *Telegram) onText(ctx context.Context, text string, messageIDs ...int64) error {
	var messageID int64
	if len(messageIDs) > 0 {
		messageID = messageIDs[0]
	}
	command := strings.ToLower(strings.Fields(text + " ")[0])
	switch {
	case command == "/start" || command == "/help":
		return b.send(ctx, telegramHelp, nil)
	case command == "/agents" || command == "/peers" || command == "/list" || text == keyPeers || text == legacyKeyPeers:
		return b.sendPeers(ctx)
	case command == "/inbox" || text == keyInbox:
		return b.sendInbox(ctx)
	case command == "/all":
		return b.sendAll(ctx, strings.TrimSpace(text[len(command):]))
	case command == "/fwd" || command == "/forward":
		return b.send(ctx, "Swipe-reply to the message you want to pass on, with /fwd @name and an optional note.", nil)
	case text == "/keyboard off":
		b.setKeyboard(false)
		return b.call(ctx, "sendMessage", map[string]any{"chat_id": b.chatID, "text": "Keyboard hidden. Use /keyboard on to restore.", "reply_markup": map[string]bool{"remove_keyboard": true}}, nil)
	case text == "/keyboard on":
		b.setKeyboard(true)
		return b.send(ctx, "Keyboard restored.", nil)
	case retiredCommands[command] || text == "❌ clear":
		return b.send(ctx, retiredCommand, nil)
	case strings.HasPrefix(command, "/"):
		return b.send(ctx, "Unknown command. /help lists what this chat does.", nil)
	}
	to, body := chatMessage(text)
	if body == "" {
		return b.send(ctx, "Message text is required.", nil)
	}
	return b.sendConversation(ctx, map[string]any{"text": body, "to": to}, messageID)
}

// retiredCommands are the sticky-target and notify commands (#762).
var retiredCommands = map[string]bool{"/select": true, "/switch": true, "/clear": true, "/to": true, "/notify": true, "/fyi": true}

// sendConversation sends the human's message (chatSend) and gives it a 👍
// once it is in. An unknown outcome is returned, so Telegram redelivers the
// update and the idempotency key sends it at most once.
func (b *Telegram) sendConversation(ctx context.Context, payload map[string]any, messageID int64) error {
	_, err := b.sendConversationSent(ctx, payload, messageID)
	return err
}

// sendConversationSent is sendConversation that also says whether the
// message went in.
func (b *Telegram) sendConversationSent(ctx context.Context, payload map[string]any, messageID int64) (sent bool, err error) {
	ref := ""
	if messageID != 0 {
		ref = strconv.FormatInt(messageID, 10)
	}
	failure, item, warning, err := chatSend(ctx, b.daemon, "telegram", ref, ref, payload)
	if err != nil {
		return false, err
	}
	if failure != "" {
		return false, b.send(ctx, "✗ "+failure, nil)
	}
	if messageID != 0 {
		_ = b.react(ctx, messageID, reactionSent)
		b.noteSent(ctx, item, messageID)
	}
	if warning != "" {
		// The send is in: a caveat that fails to post is logged, never
		// returned, so the update is still marked handled.
		if err := b.send(ctx, "⚠️ "+warning, nil); err != nil {
			log.Printf("telegram: post a send's warning: %v", err)
		}
	}
	return true, nil
}

// onForward passes the item the human swipe-replied to on to another agent
// (#762 item 1): an open ask they hold is delegated, anything else is sent on
// quoted, as on every other surface.
func (b *Telegram) onForward(ctx context.Context, replyTo int64, fwd struct{ to, note string }, messageID int64) error {
	return b.sendConversation(ctx, map[string]any{
		"forward_ref": strconv.FormatInt(replyTo, 10), "to": fwd.to, "text": fwd.note,
	}, messageID)
}

func (b *Telegram) sendPeers(ctx context.Context) error {
	return b.send(ctx, "Tap Agents in this chat to choose a destination, then reply to its compose prompt.", nil)
}

// onPhoto sends a photo the human posted: as a reply on the item it
// swipe-replies to (answering an open ask there), else as a new message.
func (b *Telegram) onPhoto(ctx context.Context, fileID, caption string, messageID, replyTo int64) error {
	var file struct {
		FilePath string `json:"file_path"`
	}
	if err := b.call(ctx, "getFile", map[string]string{"file_id": fileID}, &file); err != nil {
		return err
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(b.apiBase, "/")+"/file/bot"+b.token+"/"+file.FilePath, nil)
	resp, err := b.http.Do(req)
	if err != nil {
		return &telegramError{class: "network", msg: b.redact(err.Error())}
	}
	defer resp.Body.Close()
	content, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	attachment, err := b.daemon.UploadAttachment(ctx, filepath.Base(file.FilePath), "image/jpeg", content)
	if err != nil {
		return err
	}
	// A swipe-reply with a photo replies on that item, as text does; one the
	// bot did not render goes on as a new message.
	if handled, err := b.replyOn(ctx, replyTo, strings.TrimSpace(caption), messageID, []map[string]any{attachment}); handled || err != nil {
		return err
	}
	// A photo is a message like any other: to the orchestrator, or to @name
	// in its caption.
	to, body := "", strings.TrimSpace(caption)
	if _, target, message, targeted := parseTargeted(body, false); targeted {
		to, body = target, message
	} else if strings.HasPrefix(body, "@") && !strings.Contains(body, " ") {
		to, body = strings.TrimPrefix(body, "@"), ""
	}
	return b.sendConversation(ctx, map[string]any{"text": body, "to": to, "attachments": []map[string]any{attachment}}, messageID)
}

// The reactions on the human's own message: 👍 when it is sent, replaced by
// 👀 when its agent reads it (a bot sets one reaction per message).
const (
	reactionSent = "👍"
	reactionRead = "👀"
)

func (b *Telegram) react(ctx context.Context, messageID int64, emoji string) error {
	return b.call(ctx, "setMessageReaction", map[string]any{
		"chat_id": b.chatID, "message_id": messageID,
		"reaction": []any{map[string]string{"type": "emoji", "emoji": emoji}},
	}, nil)
}

func (b *Telegram) sendAttachment(ctx context.Context, attachment map[string]any) error {
	name := firstText(textField(attachment, "filename"), filepath.Base(textField(attachment, "path")), "attachment")
	contentType := textField(attachment, "content_type")
	var content []byte
	var err error
	if path := textField(attachment, "path"); path != "" {
		if stat, statErr := os.Stat(path); statErr == nil && stat.Size() <= 16<<20 {
			content, err = os.ReadFile(path)
		}
	}
	if len(content) == 0 && textField(attachment, "id") != "" {
		content, err = b.daemon.DownloadAttachment(ctx, textField(attachment, "id"))
	}
	if err != nil {
		return err
	}
	if len(content) == 0 {
		return fmt.Errorf("attachment content unavailable")
	}
	method, field := "sendDocument", "document"
	if strings.HasPrefix(contentType, "image/") {
		method, field = "sendPhoto", "photo"
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("chat_id", b.chatID); err != nil {
		return err
	}
	part, err := writer.CreateFormFile(field, name)
	if err != nil {
		return err
	}
	if _, err := part.Write(content); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.endpoint(method), &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp, err := b.http.Do(req)
	if err != nil {
		return &telegramError{class: "network", msg: b.redact(err.Error())}
	}
	defer resp.Body.Close()
	var result struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return err
	}
	if !result.OK {
		return fmt.Errorf("telegram: %s", result.Description)
	}
	return nil
}

func (b *Telegram) setKeyboard(enabled bool) {
	b.mu.Lock()
	b.keyboard = enabled
	b.mu.Unlock()
}

func (b *Telegram) noteKeyboardSet() {
	b.mu.Lock()
	b.keyboardSet = true
	b.mu.Unlock()
}

func (b *Telegram) keyboardEnabled() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.keyboard
}

// The persistent keyboard: what needs you and who is there. Addressing is in
// the message itself (@name), so the keyboard holds no targets.
const (
	keyInbox = "📥 inbox"
	keyPeers = "📋 agents"
	// legacyKeyPeers is the button on keyboards sent before it was renamed.
	legacyKeyPeers = "📋 peers"
)

func (b *Telegram) replyKeyboard() map[string]any {
	return map[string]any{
		"keyboard":        []any{[]any{map[string]string{"text": keyInbox}, map[string]string{"text": keyPeers}}},
		"resize_keyboard": true, "is_persistent": true,
	}
}

// plainText is text the human typed to the conversation: not a command, a
// keyboard key, or a message addressed with @name.
func plainText(text string) bool {
	if strings.HasPrefix(text, "/") || text == keyPeers || text == legacyKeyPeers || text == keyInbox || text == "❌ clear" {
		return false
	}
	_, _, _, targeted := parseTargeted(text, false)
	return !targeted
}

func number(value any) (float64, bool) {
	n, ok := value.(float64)
	return n, ok
}

func numberOrZero(value any) float64 {
	n, _ := number(value)
	return n
}

func firstText(values ...string) string {
	for _, value := range values {
		if value != "" && value != "." {
			return value
		}
	}
	return ""
}

func shortID(value string) string {
	if len(value) <= 12 {
		return value
	}
	return value[:12]
}
