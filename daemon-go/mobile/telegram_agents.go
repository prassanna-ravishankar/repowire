package mobile

// Agents is an adapter-local navigation flow. A selection never sends to an
// agent; only a reply bound to a verified compose prompt can do that.
import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const agentMarker = "✍ Repowire compose · "
const agentTTL = 15 * time.Minute
const agentPageSize = 6
const agentPickerCap = 32
const agentPromptCap = 64

type agentTarget struct{ id, machine, address, label, name, status string }
type agentPicker struct {
	creation      string
	user, message int64
	targets       []agentTarget
	partial       bool
	expires       time.Time
	busy          bool
	closed        bool
}
type agentPrompt struct {
	creation       string
	user, message  int64
	target         agentTarget
	expires        time.Time
	state          string // ready, inflight, unknown, accepted, rejected, cancelled
	update, source int64
	body, failure  string
}
type telegramAgents struct {
	identifying chan struct{}
	mu          sync.Mutex
	botID       int64
	pickers     map[string]*agentPicker
	prompts     map[int64]*agentPrompt
	creating    int
	nextUnknown int64
}

func tgID(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case float64:
		if n > -9007199254740992 && n < 9007199254740992 && n == float64(int64(n)) {
			return int64(n)
		}
	}
	return 0
}
func agentUser(m map[string]any) int64 {
	if m["sender_chat"] != nil {
		return 0
	}
	from, _ := m["from"].(map[string]any)
	if from["is_bot"] == true {
		return 0
	}
	return tgID(from["id"])
}
func agentContext(m map[string]any) bool {
	return m["message_thread_id"] == nil && m["is_topic_message"] != true && m["business_connection_id"] == nil && m["external_reply"] == nil
}
func agentsCommand(s string) bool {
	if s == keyPeers || s == legacyKeyPeers {
		return true
	}
	words := strings.Fields(s)
	if len(words) == 0 {
		return false
	}
	switch strings.ToLower(words[0]) {
	case "/agents", "/peers", "/list":
		return true
	}
	return false
}
func (a *telegramAgents) prune(now time.Time) {
	for k, p := range a.pickers {
		if !p.busy && now.After(p.expires) {
			delete(a.pickers, k)
		}
	}
	for k, p := range a.prompts {
		if p.state != "inflight" && now.After(p.expires) {
			delete(a.prompts, k)
		}
	}
}
func (b *Telegram) ownAgentBot(ctx context.Context) (int64, error) {
	a := &b.agents
	a.mu.Lock()
	if a.botID > 0 {
		id := a.botID
		a.mu.Unlock()
		return id, nil
	}
	if pending := a.identifying; pending != nil {
		a.mu.Unlock()
		select {
		case <-pending:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
		a.mu.Lock()
		id := a.botID
		a.mu.Unlock()
		if id == 0 {
			return 0, fmt.Errorf("could not verify compose bot identity")
		}
		return id, nil
	}
	pending := make(chan struct{})
	a.identifying = pending
	a.mu.Unlock()
	var me struct {
		ID  int64 `json:"id"`
		Bot bool  `json:"is_bot"`
	}
	err := b.call(ctx, "getMe", map[string]any{}, &me)
	if err == nil && (me.ID <= 0 || !me.Bot) {
		err = fmt.Errorf("could not verify compose bot identity")
	}
	a.mu.Lock()
	if err == nil {
		a.botID = me.ID
	}
	a.identifying = nil
	close(pending)
	a.mu.Unlock()
	if err != nil {
		return 0, err
	}
	return me.ID, nil
}
func (b *Telegram) agentRoster(ctx context.Context, activeOnly bool) ([]agentTarget, bool, error) {
	path := "/peers?machines=all&listed=true&addressable=true"
	// Only the presentation read applies an online/busy filter below.
	// Both reads delegate listed eligibility (including parent liveness) to the daemon.
	var out struct {
		Peers      []map[string]any `json:"peers"`
		Self       string           `json:"self"`
		Partial    []string         `json:"partial"`
		RelayError string           `json:"relay_error"`
	}
	resp, err := b.daemon.JSON(ctx, http.MethodGet, path, nil, &out)
	if err != nil {
		return nil, false, err
	}
	if resp.StatusCode != 200 {
		return nil, false, fmt.Errorf("agent roster unavailable")
	}
	var targets []agentTarget
	for _, p := range out.Peers {
		role := textField(p, "role")
		if role != "agent" && role != "orchestrator" {
			continue
		}
		if p["addressable"] == false || textField(p, "initiator") == "system" {
			continue
		}
		id := textField(p, "peer_id")
		if id == "" || id == b.daemon.PeerID() {
			continue
		}
		status := textField(p, "status")
		if activeOnly && status != "online" && status != "busy" {
			continue
		}
		machine := textField(p, "machine")
		unreadable := false
		for _, failed := range out.Partial {
			if machine == failed {
				unreadable = true
			}
		}
		if unreadable || (out.RelayError != "" && machine != "" && machine != out.Self) {
			continue
		}
		address := textField(p, "address")
		// With no relay self identity, /peers supplies only this daemon's local
		// rows. Remote rows must have their server-supplied canonical address.
		if len(address) > 512 || len(id) > 256 || len(machine) > 128 {
			continue
		}
		if address == "" {
			if machine != "" && machine != out.Self {
				continue
			}
			address = id
		}
		label := senderLabel(textField(p, "label"), textField(p, "display_name"), nil)
		targets = append(targets, agentTarget{id, machine, address, label, textField(p, "display_name"), status})
	}
	sort.Slice(targets, func(i, j int) bool {
		x, y := targets[i], targets[j]
		return x.label+"\x00"+x.machine+"\x00"+x.address < y.label+"\x00"+y.machine+"\x00"+y.address
	})
	return targets, len(out.Partial) > 0 || out.RelayError != "", nil
}
func (b *Telegram) verifyAgent(ctx context.Context, t agentTarget) error {
	rows, _, err := b.agentRoster(ctx, false)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.id == t.id && r.machine == t.machine && r.address == t.address {
			if r.label != t.label || r.name != t.name {
				return fmt.Errorf("agent label changed; choose it again")
			}
			return nil
		}
	}
	return fmt.Errorf("destination unavailable or changed; choose it again")
}
func shortAgent(s string, n int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return string(r)
}
func agentPage(token string, p *agentPicker, page int) (string, any) {
	pages := (len(p.targets) + agentPageSize - 1) / agentPageSize
	rows := [][]map[string]string{}
	start := page * agentPageSize
	end := start + agentPageSize
	if end > len(p.targets) {
		end = len(p.targets)
	}
	for i := start; i < end; i++ {
		t := p.targets[i]
		machine := t.machine
		if machine == "" {
			machine = "this machine"
		}
		// Index makes even identical or truncated labels distinguishable; full
		// destination is shown before any composition can be submitted.
		label := fmt.Sprintf("%d · %s · %s", i+1, shortAgent(t.label, 40), shortAgent(machine, 16))
		if t.status == "busy" {
			label += " · busy"
		}
		rows = append(rows, []map[string]string{{"text": label, "callback_data": fmt.Sprintf("ag:%s:s:%d", token, i)}})
	}
	nav := []map[string]string{}
	if page > 0 {
		nav = append(nav, map[string]string{"text": "‹ Previous", "callback_data": fmt.Sprintf("ag:%s:p:%d", token, page-1)})
	}
	if page+1 < pages {
		nav = append(nav, map[string]string{"text": "Next ›", "callback_data": fmt.Sprintf("ag:%s:p:%d", token, page+1)})
	}
	if len(nav) > 0 {
		rows = append(rows, nav)
	}
	rows = append(rows, []map[string]string{{"text": "Refresh", "callback_data": "ag:" + token + ":r:0"}, {"text": "Close", "callback_data": "ag:" + token + ":x:0"}})
	text := fmt.Sprintf("Choose an agent · %d/%d\nSelection opens a draft; nothing is sent yet.", page+1, pages)
	if p.partial {
		text += "\nSome machines could not be read."
	}
	return text, map[string]any{"inline_keyboard": rows}
}
func (b *Telegram) openAgents(ctx context.Context, m map[string]any, creation string) error {
	user := agentUser(m)
	if user <= 0 || !agentContext(m) {
		return b.send(ctx, "Agent picker requires an identified user in an ordinary chat (not a topic or business message).", nil)
	}
	if _, err := b.ownAgentBot(ctx); err != nil {
		_ = b.send(ctx, "Could not verify this bot. No compose draft was opened.", nil)
		return err
	}
	targets, partial, err := b.agentRoster(ctx, true)
	if err != nil {
		return b.send(ctx, "✗ Couldn't list agents. Try Agents again.", nil)
	}
	if len(targets) == 0 {
		return b.send(ctx, "No agents online.", nil)
	}
	var entropy [12]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return err
	}
	token := hex.EncodeToString(entropy[:])
	p := &agentPicker{creation: creation, user: user, targets: targets, partial: partial, expires: time.Now().Add(agentTTL), busy: true}
	a := &b.agents
	a.mu.Lock()
	a.prune(time.Now())
	if a.pickers == nil {
		a.pickers = map[string]*agentPicker{}
	}
	for _, previous := range a.pickers {
		if previous.creation == creation {
			a.mu.Unlock()
			return nil
		}
	}
	if len(a.pickers) >= agentPickerCap {
		a.mu.Unlock()
		return b.send(ctx, "Too many recent agent pickers; wait for an existing picker receipt to expire.", nil)
	}
	a.pickers[token] = p
	a.mu.Unlock()
	text, markup := agentPage(token, p, 0)
	var sent struct {
		ID int64 `json:"message_id"`
	}
	err = b.call(ctx, "sendMessage", map[string]any{"chat_id": b.chatID, "text": text, "reply_markup": markup}, &sent)
	a.mu.Lock()
	p.message = sent.ID
	p.busy = false
	a.mu.Unlock()
	if err != nil || sent.ID <= 0 {
		// Creation is terminal for this update even if the response was lost.
		// Failure of this best-effort notice must not replay the creation.
		_ = b.send(ctx, "The picker could not be confirmed. Tap Agents again to retry deliberately.", nil)
		return nil
	}
	return nil
}
func (b *Telegram) agentCallback(ctx context.Context, c, m map[string]any) error {
	refuse := func() error { return b.send(ctx, "This agent picker is unavailable. Tap Agents again.", nil) }
	parts := strings.Split(textField(c, "data"), ":")
	if len(parts) != 4 || len(textField(c, "data")) > 64 || textField(c, "id") == "" || len(textField(c, "id")) > 256 || !agentContext(m) {
		return refuse()
	}
	user := agentUser(c)
	botID, identityErr := b.ownAgentBot(ctx)
	from, _ := m["from"].(map[string]any)
	if identityErr != nil {
		return b.send(ctx, "Could not verify this bot. No draft was opened. Tap Agents again.", nil)
	}
	if tgID(from["id"]) != botID || from["is_bot"] != true {
		return refuse()
	}
	if user <= 0 {
		return refuse()
	}
	i, err := strconv.Atoi(parts[3])
	if err != nil || i < 0 {
		return refuse()
	}
	a := &b.agents
	a.mu.Lock()
	a.prune(time.Now())
	p := a.pickers[parts[1]]
	if p == nil || p.busy || p.closed || p.user != user || p.message != tgID(m["message_id"]) || time.Now().After(p.expires) {
		a.mu.Unlock()
		return refuse()
	}
	p.busy = true
	snapshot := *p
	a.mu.Unlock()
	defer func() { a.mu.Lock(); p.busy = false; a.mu.Unlock() }()
	switch parts[2] {
	case "x":
		a.mu.Lock()
		p.closed = true
		a.mu.Unlock()
		return b.call(ctx, "editMessageText", map[string]any{"chat_id": b.chatID, "message_id": p.message, "text": "Agent picker closed.", "reply_markup": map[string]any{"inline_keyboard": []any{}}}, nil)
	case "r":
		a.mu.Lock()
		p.closed = true
		a.mu.Unlock()
		return b.openAgents(ctx, map[string]any{"from": c["from"]}, "c:"+textField(c, "id"))
	case "p":
		if i >= (len(snapshot.targets)+agentPageSize-1)/agentPageSize {
			return refuse()
		}
		text, markup := agentPage(parts[1], &snapshot, i)
		return b.call(ctx, "editMessageText", map[string]any{"chat_id": b.chatID, "message_id": p.message, "text": text, "reply_markup": markup}, nil)
	case "s":
		if i >= len(snapshot.targets) {
			return refuse()
		}
		t := snapshot.targets[i]
		if err := b.verifyAgent(ctx, t); err != nil {
			return b.send(ctx, "✗ "+err.Error(), nil)
		}
		a.mu.Lock()
		a.prune(time.Now())
		for _, previous := range a.prompts {
			if previous.creation == "c:"+textField(c, "id") {
				a.mu.Unlock()
				return nil
			}
		}
		if len(a.prompts)+a.creating >= agentPromptCap {
			a.mu.Unlock()
			return b.send(ctx, "Too many compose drafts; wait for an existing draft to expire.", nil)
		}
		a.creating++
		a.mu.Unlock()
		machine := t.machine
		if machine == "" {
			machine = "this machine"
		}
		text := agentMarker + shortAgent(t.label, 100) + " · " + shortAgent(machine, 64) + "\n@" + shortAgent(t.name, 120) + "\nDestination: " + t.address + "\nReply to THIS message with text to send. Reply /cancel to cancel. Draft expires in 15 minutes."
		var sent struct {
			ID int64 `json:"message_id"`
		}
		err := b.call(ctx, "sendMessage", map[string]any{"chat_id": b.chatID, "text": text, "reply_markup": map[string]any{"force_reply": true, "input_field_placeholder": "Write to " + shortAgent(t.label, 45)}, "reply_parameters": map[string]any{"message_id": tgID(m["message_id"])}}, &sent)
		a.mu.Lock()
		// Ambiguous creation remains a reserved slot until TTL; there is no
		// safe returned prompt ID. A marker reply will fail closed regardless.
		if a.prompts == nil {
			a.prompts = map[int64]*agentPrompt{}
		}
		if err == nil && sent.ID > 0 {
			a.creating--
			a.prompts[sent.ID] = &agentPrompt{creation: "c:" + textField(c, "id"), user: user, message: sent.ID, target: t, expires: time.Now().Add(agentTTL), state: "ready"}
		} else { // bounded reservation with an unaddressable private key
			a.creating--
			a.nextUnknown--
			key := a.nextUnknown
			a.prompts[key] = &agentPrompt{creation: "c:" + textField(c, "id"), expires: time.Now().Add(agentTTL), state: "unknown"}
		}
		a.mu.Unlock()
		if err != nil || sent.ID <= 0 {
			_ = b.send(ctx, "The compose prompt could not be confirmed. No agent message was sent. Choose again deliberately.", nil)
			return nil
		}
		return nil
	}
	return refuse()
}

// This classifier precedes photo upload, forwards, inbox replies and plain
// answers. Marker text can only deny an expired draft, never select a target.
func (b *Telegram) agentMessage(ctx context.Context, u, m map[string]any) (bool, error) {
	parent, _ := m["reply_to_message"].(map[string]any)
	id := tgID(parent["message_id"])
	a := &b.agents
	a.mu.Lock()
	a.prune(time.Now())
	p := a.prompts[id]
	a.mu.Unlock()
	marker := strings.HasPrefix(textField(parent, "text"), agentMarker)
	if p == nil && !marker {
		if parent == nil && agentsCommand(strings.TrimSpace(textField(m, "text"))) {
			return true, b.openAgents(ctx, m, fmt.Sprintf("m:%d:%d", tgID(u["update_id"]), tgID(m["message_id"])))
		}
		return false, nil
	}
	deny := func(s string) (bool, error) { return true, b.send(ctx, s, nil) }
	botID, err := b.ownAgentBot(ctx)
	if err != nil {
		_ = b.send(ctx, "Could not verify this compose reply. No message was sent.", nil)
		return true, err
	}
	from, _ := parent["from"].(map[string]any)
	if !b.matchesChat(parent) || !agentContext(m) || !agentContext(parent) || tgID(from["id"]) != botID || from["is_bot"] != true || agentUser(m) <= 0 {
		return deny("Cannot verify this compose reply. Tap Agents again.")
	}
	if p == nil {
		return deny("This compose draft expired or the bridge restarted. Tap Agents again; an earlier send may have an unknown outcome.")
	}
	body := strings.TrimSpace(textField(m, "text"))
	update, source := tgID(u["update_id"]), tgID(m["message_id"])
	a.mu.Lock()
	if a.prompts[id] != p || p.user != agentUser(m) || p.message != id || time.Now().After(p.expires) {
		a.mu.Unlock()
		return deny("This compose draft is unavailable for this user. Tap Agents again.")
	}
	if p.state == "inflight" {
		a.mu.Unlock()
		return deny("This draft already has a send in progress. Wait for its result.")
	}
	same := p.update == update && p.source == source && p.body == body
	if p.state == "cancelled" {
		a.mu.Unlock()
		return deny("This compose draft was cancelled. Tap Agents to start another.")
	}
	if p.state == "accepted" {
		a.mu.Unlock()
		return deny("This draft was already sent. Tap Agents to start another.")
	}
	if p.state == "unknown" && !same {
		a.mu.Unlock()
		return deny("The previous send's outcome is unknown. This draft cannot send a different message.")
	}
	if p.state == "rejected" && same {
		failure := p.failure
		a.mu.Unlock()
		return deny("✗ " + failure)
	}
	if p.state != "unknown" && body == "/cancel" {
		p.state = "cancelled"
		a.mu.Unlock()
		return deny("Compose draft cancelled.")
	}
	// Unsupported media with a text field is rejected too; no upload occurs.
	if m["photo"] != nil || m["document"] != nil || m["video"] != nil || m["audio"] != nil || m["voice"] != nil || m["sticker"] != nil {
		a.mu.Unlock()
		return deny("Compose drafts accept text only. No attachment was sent.")
	}
	if body == "" || source <= 0 || update <= 0 || strings.HasPrefix(body, "/") || strings.HasPrefix(body, "@") {
		a.mu.Unlock()
		return deny("Reply with plain text only, or /cancel. Use a new ordinary message for commands or @addressing.")
	}
	wasUnknown := p.state == "unknown"
	p.state = "inflight"
	p.update = update
	p.source = source
	p.body = body
	a.mu.Unlock()
	if err := b.verifyAgent(ctx, p.target); err != nil {
		a.mu.Lock()
		if wasUnknown {
			p.state = "unknown"
		} else {
			p.state = "rejected"
		}
		p.failure = err.Error()
		a.mu.Unlock()
		return deny("✗ " + err.Error())
	}
	ref := strconv.FormatInt(source, 10)
	failure, item, warning, sendErr := chatSend(ctx, b.daemon, "telegram", ref, ref, map[string]any{"to": p.target.address, "text": body})
	a.mu.Lock()
	if sendErr != nil {
		p.state = "unknown"
	} else if failure != "" {
		p.state = "rejected"
		p.failure = failure
	} else {
		p.state = "accepted"
	}
	a.mu.Unlock()
	if sendErr != nil {
		return true, sendErr
	}
	if failure != "" {
		return deny("✗ " + failure)
	}
	_ = b.react(ctx, source, reactionSent)
	b.noteSent(ctx, item, source)
	if warning != "" {
		_ = b.send(ctx, "⚠️ "+warning, nil)
	}
	return true, nil
}
