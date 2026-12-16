package mobile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type Slack struct {
	botToken string
	appToken string
	channel  string
	apiBase  string
	daemon   *DaemonPeer
	// warnings decides when a redelivered reply posts its warning (#1445).
	warnings replyWarnings
	http     *http.Client

	mu      sync.Mutex
	options map[string][]string // inbox item id → its choice option ids, by button index
	// receipts pairs the human's sends here with their messages, for
	// :eyes: once an agent reads them (receipts.go).
	receipts readReceipts
	// noReceipts is set once Slack refused a receipt for want of the
	// reactions:write scope, so the log says so once.
	noReceipts sync.Once

	// inbox carries inbox_item frames from the daemon read loop to one
	// worker, so a slow Slack call never stalls the socket and items render
	// in arrival order (#468).
	inbox chan map[string]any
	// pushTimeout bounds one item's push, retries included; it stays inside
	// the daemon's receipt window.
	pushTimeout time.Duration
	retryDelay  time.Duration
	// writeFrame sends a frame (a receipt) to the daemon; tests replace it.
	writeFrame func(context.Context, any) error
}

// slackReadLimit is the largest Socket Mode envelope the bridge reads.
const slackReadLimit = 4 << 20

func NewSlack(botToken, appToken, channel string, daemon *DaemonPeer) *Slack {
	// An inbox surface (#468) that quiet hours may hold (#476).
	daemon.capabilities = append(daemon.capabilities, inboxSurfaceCapability, inboxHoldCapability)
	return &Slack{
		botToken: botToken, appToken: appToken, channel: channel,
		apiBase: "https://slack.com", daemon: daemon, http: &http.Client{Timeout: 20 * time.Second},
		options: map[string][]string{}, inbox: make(chan map[string]any, 64),
		pushTimeout: 45 * time.Second, retryDelay: time.Second, writeFrame: daemon.Write,
	}
}

// WithAPIBase points the bridge at another Web API host, such as a test's.
func (b *Slack) WithAPIBase(url string) *Slack {
	b.apiBase = url
	return b
}

func (b *Slack) Run(ctx context.Context) error {
	if b.botToken == "" || b.appToken == "" || b.channel == "" {
		return fmt.Errorf("SLACK_BOT_TOKEN, SLACK_APP_TOKEN, and SLACK_CHANNEL_ID are required")
	}
	return runTogether(ctx, func(ctx context.Context) error {
		go b.inboxWorker(ctx)
		// The read receipts of the human's sends here (receipts.go).
		go func() { _ = b.daemon.Events(ctx, func(event map[string]any) { b.markRead(ctx, event) }) }()
		return b.daemon.Run(ctx, b.onDaemon)
	}, b.socketLoop)
}

// api calls a Slack Web API method. Every failure is a *slackError with its
// class: network, rate_limited (HTTP 429, with Retry-After), or Slack's own
// error code. Tokens travel in a header, so no error text carries one.
func (b *Slack) api(ctx context.Context, method, token string, input any, output any) error {
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(b.apiBase, "/")+"/api/"+method, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.http.Do(req)
	if err != nil {
		return &slackError{class: "network", msg: b.redact(err.Error()), unsent: neverSent(err)}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		retry, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return classifySlackError(resp.StatusCode, "ratelimited", time.Duration(retry)*time.Second)
	}
	var envelope map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return &slackError{class: "network", msg: fmt.Sprintf("%s: unreadable response (HTTP %d)", method, resp.StatusCode)}
	}
	if ok, _ := envelope["ok"].(bool); !ok {
		return classifySlackError(resp.StatusCode, textField(envelope, "error"), 0)
	}
	if output != nil {
		encoded, _ := json.Marshal(envelope)
		return json.Unmarshal(encoded, output)
	}
	return nil
}

// neverSent reports a failure to reach Slack at all (DNS or connect), so the
// request cannot have been posted.
func neverSent(err error) bool {
	var dns *net.DNSError
	var op *net.OpError
	return errors.As(err, &dns) || errors.As(err, &op) && op.Op == "dial"
}

// botAPI calls method with the bot token.
func (b *Slack) botAPI(ctx context.Context, method string, input, output any) error {
	return b.api(ctx, method, b.botToken, input, output)
}

func (b *Slack) send(ctx context.Context, text string, blocks any) error {
	payload := map[string]any{"channel": b.channel, "text": text}
	if blocks != nil {
		payload["blocks"] = blocks
	}
	return b.api(ctx, "chat.postMessage", b.botToken, payload, nil)
}

func (b *Slack) onDaemon(ctx context.Context, message map[string]any) error {
	if textField(message, "type") == "inbox_item" {
		return b.enqueueInboxItem(ctx, message)
	}
	if textField(message, "type") == "inbox_resolved" {
		// Said in the item's thread (its first ref is the root).
		refs, _ := message["refs"].([]any)
		if len(refs) == 0 {
			return nil
		}
		return b.sendThread(ctx, fmt.Sprint(refs[0]), escapeSlack(resolvedNote(message)))
	}
	typ, from, text := textField(message, "type"), textField(message, "from_peer"), textField(message, "text")
	prefix, ok := map[string]string{"notify": "", "query": ":question: ", "ask": ":question: ", "broadcast": ":loudspeaker: "}[typ]
	if !ok {
		return nil
	}
	for _, c := range mdChunks(slackStyle, prefix+"*@"+escapeSlack(from)+"*", "", text, slackMessageLimit) {
		if err := b.send(ctx, c.rich, nil); err != nil {
			return err
		}
	}
	return nil
}

func (b *Slack) socketLoop(ctx context.Context) error {
	backoff := time.Second
	for ctx.Err() == nil {
		connected, err := b.socketOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if connected {
			backoff = time.Second
		}
		fmt.Printf("slack: socket lost: %v; reconnecting in %s\n", err, backoff)
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
	return nil
}

func (b *Slack) socketOnce(ctx context.Context) (bool, error) {
	var opened struct {
		URL string `json:"url"`
	}
	if err := b.api(ctx, "apps.connections.open", b.appToken, map[string]any{}, &opened); err != nil {
		return false, err
	}
	conn, _, err := websocket.Dial(ctx, opened.URL, nil)
	if err != nil {
		return false, err
	}
	defer conn.CloseNow()
	// A Slack message runs to about 40k characters, and its envelope adds
	// blocks and metadata: over the library's 32 KiB default, which would
	// close the socket and have Slack redeliver the same envelope (#673).
	conn.SetReadLimit(slackReadLimit)
	for {
		var envelope map[string]any
		if err := wsjson.Read(ctx, conn, &envelope); err != nil {
			return true, err
		}
		if id := textField(envelope, "envelope_id"); id != "" {
			if err := wsjson.Write(ctx, conn, map[string]string{"envelope_id": id}); err != nil {
				return true, err
			}
		}
		switch textField(envelope, "type") {
		case "events_api":
			payload, _ := envelope["payload"].(map[string]any)
			event, _ := payload["event"].(map[string]any)
			if err := b.onEvent(ctx, event); err != nil {
				fmt.Printf("slack: event failed: %v\n", err)
			}
		case "interactive":
			payload, _ := envelope["payload"].(map[string]any)
			if err := b.onInteraction(ctx, payload); err != nil {
				fmt.Printf("slack: interaction failed: %v\n", err)
			}
		case "disconnect":
			return true, fmt.Errorf("Slack requested reconnect")
		}
	}
}

func (b *Slack) onEvent(ctx context.Context, event map[string]any) error {
	// A thread reply also sent to the channel carries subtype
	// thread_broadcast; it is still the human's message. Every other subtype
	// (edits, joins, bot posts) is not.
	if textField(event, "type") != "message" || textField(event, "channel") != b.channel || textField(event, "bot_id") != "" ||
		event["subtype"] != nil && event["subtype"] != "thread_broadcast" {
		return nil
	}
	text := strings.TrimSpace(textField(event, "text"))
	if text == "" {
		return nil
	}
	thread, ts := textField(event, "thread_ts"), textField(event, "ts")
	if thread != "" && thread != ts {
		// fwd in an item's thread passes that item on; one that does not
		// parse is never sent on as an answer.
		if forward, ok := forwardCommand(text); ok {
			return b.onForward(ctx, thread, ts, forward)
		}
		if isForwardCommand(text) {
			return b.sendThread(ctx, thread, "Usage: in a message's thread, `fwd @name` and an optional note.")
		}
	}
	// A reply in an inbox item's thread answers that item.
	if handled, err := b.onThreadReply(ctx, thread, ts, text); handled || err != nil {
		return err
	}
	// Anything else is a new message. Its origin is the Slack thread root it
	// belongs to (its own ts at top level), so the agent's answer is posted
	// in that thread: thread_ts must name a root, never a reply.
	return b.onText(ctx, text, firstText(thread, ts), ts)
}

func (b *Slack) onInteraction(ctx context.Context, payload map[string]any) error {
	actions, _ := payload["actions"].([]any)
	if len(actions) == 0 {
		return nil
	}
	action, _ := actions[0].(map[string]any)
	value := textField(action, "value")
	message, _ := payload["message"].(map[string]any)
	thread := firstText(textField(message, "thread_ts"), textField(message, "ts"))
	if handled, err := b.onInboxAction(ctx, value, thread); handled || err != nil {
		return err
	}
	if strings.HasPrefix(value, "target:") || value == "clear" {
		// A peer button from before #762: there is no sticky target now.
		return b.sendThread(ctx, thread, slackRetired)
	}
	if value == "peers" {
		return b.sendPeers(ctx)
	}
	return nil
}

// slackHelp is Slack's wording of Telegram's /help.
const slackHelp = "Write here to talk to your agents.\n" +
	"• A message goes to the orchestrator. Start it with `@name` to send it to that agent.\n" +
	"• Reply in a message's thread to answer it; ✓ Done closes a question without words.\n" +
	"• In a message's thread, `fwd @name [note]` passes it on to another agent.\n" +
	"• `inbox` lists what needs you. `all [n]` shows the last n messages. `agents` lists the agents."

// slackRetired answers the sticky-target and notify commands (#762).
const slackRetired = "That command is gone. Every message goes to the orchestrator, or to an agent when it starts with `@name`. :eyes: on your message means its agent has read it."

// onText handles a human message: a command, or a new message to the
// orchestrator (or `@name`) through POST /conversation, as on Telegram.
// root is the Slack thread it belongs to, where answers are posted; ts is
// the message itself, its idempotency key.
func (b *Slack) onText(ctx context.Context, text, root, ts string) error {
	command, lower := strings.ToLower(strings.Fields(text + " ")[0]), strings.ToLower(text)
	switch {
	case lower == "help":
		return b.sendThread(ctx, root, slackHelp)
	case lower == "agents" || lower == "peers" || lower == "list":
		return b.sendPeers(ctx)
	case lower == "inbox":
		return b.sendInbox(ctx, root)
	case slackAllCommand(text):
		return b.sendAll(ctx, root, strings.TrimSpace(text[len(command):]))
	case isForwardCommand(text):
		return b.sendThread(ctx, root, "To pass a message on, reply in its thread with `fwd @name` and an optional note.")
	case slackRetiredCommand(text):
		return b.sendThread(ctx, root, slackRetired)
	}
	to, body := chatMessage(text)
	if body == "" {
		return b.sendThread(ctx, root, "Message text is required.")
	}
	return b.sendConversation(ctx, map[string]any{"text": body, "to": to}, root, ts)
}

// sendConversation sends the human's message (chatSend) and says so in its
// thread. An unknown outcome is returned.
func (b *Slack) sendConversation(ctx context.Context, payload map[string]any, root, ts string) error {
	failure, item, warning, err := chatSend(ctx, b.daemon, "slack", ts, root, payload)
	if detail, ok := TooLong(err); ok {
		return b.sendThread(ctx, root, "✗ Too long to send: "+escapeSlack(detail))
	}
	if err != nil {
		// Slack acks every envelope before it is handled, so nothing
		// redelivers this message: say the outcome is unknown.
		return b.sendThread(ctx, root, "⚠️ Not sure it was sent ("+escapeSlack(err.Error())+"). Check `inbox` before sending it again.")
	}
	if failure != "" {
		return b.sendThread(ctx, root, "✗ "+escapeSlack(failure))
	}
	b.noteSent(ctx, item, ts)
	// 👍 on the message means it is in, as on Telegram. The reaction needs
	// the optional reactions:write scope; without it, say so in words.
	reacted := ts != "" && b.botAPI(ctx, "reactions.add", map[string]any{"channel": b.channel, "timestamp": ts, "name": "+1"}, nil) == nil
	if warning != "" {
		// The send is in, but its delivery is uncertain: the caveat is the
		// confirmation, never a plain one. A failure to post it is logged;
		// the send is not redone.
		if err := b.sendThread(ctx, root, "⚠️ "+escapeSlack(warning)); err != nil {
			log.Printf("slack: post a send's warning: %v", err)
		}
		return nil
	}
	if reacted {
		return nil
	}
	who := "the orchestrator"
	if to, _ := payload["to"].(string); to != "" {
		who = "*@" + escapeSlack(to) + "*"
	}
	if payload["forward_ref"] != nil {
		return b.sendThread(ctx, root, "→ Passed on to "+who+".")
	}
	return b.sendThread(ctx, root, "✓ Sent to "+who+".")
}

// onForward passes the item whose thread this is on to another agent
// (#762 item 1): an open ask the human holds is delegated, anything else is
// sent on quoted, as on every other surface.
func (b *Slack) onForward(ctx context.Context, thread, ts string, fwd struct{ to, note string }) error {
	return b.sendConversation(ctx, map[string]any{"forward_ref": thread, "to": fwd.to, "text": fwd.note}, thread, ts)
}

// sendInbox lists what needs the human, then what is unread.
func (b *Slack) sendInbox(ctx context.Context, root string) error {
	lines, ok := inboxDigest(ctx, b.daemon)
	if !ok {
		return b.sendThread(ctx, root, "✗ "+escapeSlack(lines[0]))
	}
	if len(lines) > 1 {
		lines = append(lines, "", "Reply in a message's thread to answer it.")
	}
	return b.sendThread(ctx, root, escapeSlack(strings.Join(lines, "\n")))
}

// sendAll is the last n items across every agent.
func (b *Slack) sendAll(ctx context.Context, root, arg string) error {
	lines, ok := allDigest(ctx, b.daemon, arg, "`all`")
	if !ok && !strings.HasPrefix(lines[0], "Usage") {
		lines[0] = "✗ " + lines[0]
	}
	return b.sendThread(ctx, root, escapeSlack(strings.Join(lines, "\n")))
}

func (b *Slack) sendPeers(ctx context.Context) error {
	peers, err := b.daemon.ActivePeers(ctx)
	if err != nil {
		return b.send(ctx, "✗ Couldn't list agents: "+escapeSlack(err.Error()), nil)
	}
	if len(peers) == 0 {
		return b.send(ctx, "No agents online.", nil)
	}
	blocks := make([]any, 0, len(peers))
	names := make([]string, 0, len(peers))
	for _, peer := range peers {
		name := textField(peer, "display_name")
		names = append(names, name)
		line := ":large_green_circle: *" + escapeSlack(name) + "*"
		if description := textField(peer, "description"); description != "" {
			line += "\n_" + escapeSlack(description) + "_"
		}
		blocks = append(blocks, map[string]any{
			"type": "section", "text": map[string]string{"type": "mrkdwn", "text": line},
		})
	}
	blocks = append(blocks, map[string]any{"type": "context", "elements": []any{map[string]string{"type": "mrkdwn", "text": "Start a message with `@name` to send it to one of them."}}})
	return b.send(ctx, "Online: "+strings.Join(names, ", "), blocks)
}

func escapeSlack(text string) string {
	text = strings.ReplaceAll(text, "&", "&amp;")
	text = strings.ReplaceAll(text, "<", "&lt;")
	return strings.ReplaceAll(text, ">", "&gt;")
}

// slackRetiredCommand is a sticky-target or notify command (#762): select,
// switch or to with @name, a bare clear, or notify/fyi as the bare word or
// with @name. "switch branches", "to staging" and "fyi the deploy is
// green" are ordinary text and are sent.
func slackRetiredCommand(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	fields := strings.Fields(lower)
	switch {
	case lower == "clear":
		return true
	case len(fields) == 2 && strings.HasPrefix(fields[1], "@") && (fields[0] == "select" || fields[0] == "switch" || fields[0] == "to"):
		return true
	}
	for _, word := range []string{"notify", "fyi"} {
		if lower == word || strings.HasPrefix(lower, word+" @") {
			return true
		}
	}
	return false
}

// slackAllCommand is "all" alone or with a count: "all good" is a message.
func slackAllCommand(text string) bool {
	fields := strings.Fields(strings.ToLower(text))
	if len(fields) == 0 || fields[0] != "all" || len(fields) > 2 {
		return false
	}
	if len(fields) == 2 {
		_, err := strconv.Atoi(fields[1])
		return err == nil
	}
	return true
}
