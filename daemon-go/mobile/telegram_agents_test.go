package mobile

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type agentRig struct {
	bot              *Telegram
	api              *fakeTelegramAPI
	mu               sync.Mutex
	rows             []map[string]any
	posts            []map[string]any
	queries          []string
	partial          []string
	hidden           string
	inbox, status    int
	ambiguous        bool
	entered, release chan struct{}
}

func newAgentRig(t *testing.T) *agentRig {
	t.Helper()
	r := &agentRig{status: 200}
	for i := 0; i < 14; i++ {
		r.rows = append(r.rows, map[string]any{"peer_id": fmt.Sprint("peer-", i), "machine": "desk", "address": fmt.Sprintf("peer-%d@desk", i), "display_name": fmt.Sprint("agent-", i), "label": "Release helper", "role": "agent", "status": "online", "addressable": true})
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		switch q.URL.Path {
		case "/peers":
			r.mu.Lock()
			defer r.mu.Unlock()
			r.queries = append(r.queries, q.URL.RawQuery)
			rows := r.rows
			if q.URL.Query().Get("listed") == "true" && r.hidden != "" {
				rows = nil
				for _, row := range r.rows {
					if textField(row, "peer_id") != r.hidden {
						rows = append(rows, row)
					}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"peers": rows, "self": "desk", "partial": r.partial})
		case "/conversation":
			var p map[string]any
			_ = json.NewDecoder(q.Body).Decode(&p)
			r.mu.Lock()
			r.posts = append(r.posts, p)
			status, ambiguous, entered, release := r.status, r.ambiguous, r.entered, r.release
			r.mu.Unlock()
			if entered != nil {
				entered <- struct{}{}
				<-release
			}
			if ambiguous {
				_, _ = w.Write([]byte(`not-json`))
				return
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":"refused"}`))
		case "/inbox/reply":
			r.mu.Lock()
			r.inbox++
			r.mu.Unlock()
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(server.Close)
	r.api = newFakeTelegramAPI(t, func(_ int, c telegramCall) string {
		if c.method == "getMe" {
			return `{"ok":true,"result":{"id":900,"is_bot":true}}`
		}
		if c.method == "setMessageReaction" {
			return `{"ok":false,"error_code":400,"description":"reaction refused"}`
		}
		return ""
	})
	r.bot, _ = newSurfaceBot(t, r.api.URL, server.URL)
	return r
}
func (r *agentRig) count() int          { r.mu.Lock(); defer r.mu.Unlock(); return len(r.posts) }
func agentFrom(id int64) map[string]any { return map[string]any{"id": id, "is_bot": false} }
func agentChat() map[string]any         { return map[string]any{"id": 42} }
func agentUpdate(id int64, m map[string]any) map[string]any {
	m["chat"] = agentChat()
	if m["from"] == nil {
		m["from"] = agentFrom(7)
	}
	raw, _ := json.Marshal(map[string]any{"update_id": id, "message": m})
	var decoded map[string]any
	_ = json.Unmarshal(raw, &decoded)
	return decoded
}
func (r *agentRig) open(t *testing.T) (string, *agentPicker) {
	t.Helper()
	if err := r.bot.onUpdate(context.Background(), agentUpdate(1, map[string]any{"message_id": int64(10), "text": keyPeers})); err != nil {
		t.Fatal(err)
	}
	r.bot.agents.mu.Lock()
	defer r.bot.agents.mu.Unlock()
	for k, p := range r.bot.agents.pickers {
		return k, p
	}
	t.Fatal("no picker")
	return "", nil
}
func (r *agentRig) callback(token string, p *agentPicker, action string) error {
	return r.bot.onUpdate(context.Background(), map[string]any{"callback_query": map[string]any{"id": "tap", "from": agentFrom(7), "data": "ag:" + token + ":" + action, "message": map[string]any{"message_id": p.message, "chat": agentChat(), "from": map[string]any{"id": int64(900), "is_bot": true}}}})
}
func (r *agentRig) prompt(t *testing.T) *agentPrompt {
	t.Helper()
	token, p := r.open(t)
	if err := r.callback(token, p, "s:0"); err != nil {
		t.Fatal(err)
	}
	r.bot.agents.mu.Lock()
	defer r.bot.agents.mu.Unlock()
	for _, p := range r.bot.agents.prompts {
		if p.message > 0 {
			return p
		}
	}
	t.Fatal("no prompt")
	return nil
}
func promptReply(p *agentPrompt, body string) map[string]any {
	return map[string]any{"message_id": int64(600), "text": body, "reply_to_message": map[string]any{"message_id": p.message, "text": agentMarker + "Release helper", "from": map[string]any{"id": 900, "is_bot": true}, "chat": agentChat()}}
}
func (r *agentRig) reply(p *agentPrompt, id int64, body string) error {
	return r.bot.onUpdate(context.Background(), agentUpdate(id, promptReply(p, body)))
}

func TestTelegramAgentsPagesAndSelection(t *testing.T) {
	r := newAgentRig(t)
	token, p := r.open(t)
	sent := r.api.sent()
	pageJSON, _ := json.Marshal(sent[len(sent)-1].payload)
	t.Logf("picker payload: %s", pageJSON)
	rows := sent[len(sent)-1].payload["reply_markup"].(map[string]any)["inline_keyboard"].([]any)
	if len(rows) != 8 {
		t.Fatalf("rows=%d", len(rows))
	}
	for _, row := range rows {
		for _, v := range row.([]any) {
			if len(v.(map[string]any)["callback_data"].(string)) > 64 {
				t.Fatal("callback overflow")
			}
		}
	}
	if err := r.callback(token, p, "p:1"); err != nil {
		t.Fatal(err)
	}
	if err := r.callback(token, p, "s:7"); err != nil {
		t.Fatal(err)
	}
	if r.count() != 0 || r.inbox != 0 {
		t.Fatal("selection performed action")
	}
	sent = r.api.sent()
	last := sent[len(sent)-1].payload
	promptJSON, _ := json.Marshal(last)
	t.Logf("compose payload: %s", promptJSON)
	if last["reply_markup"].(map[string]any)["force_reply"] != true || !strings.Contains(last["text"].(string), p.targets[7].address) {
		t.Fatal("missing destination")
	}
}
func TestTelegramAgentsAcceptanceNotPresentation(t *testing.T) {
	r := newAgentRig(t)
	p := r.prompt(t)
	r.status = 413
	if err := r.reply(p, 2, "hello"); err != nil {
		t.Fatal(err)
	}
	if p.state != "rejected" {
		t.Fatal(p.state)
	}
	if err := r.reply(p, 2, "hello"); err != nil {
		t.Fatal(err)
	}
	if r.count() != 1 {
		t.Fatal("refused duplicate POST")
	}
	r.status = 200
	m := promptReply(p, "edited")
	m["message_id"] = int64(601)
	if err := r.bot.onUpdate(context.Background(), agentUpdate(3, m)); err != nil {
		t.Fatal(err)
	}
	if p.state != "accepted" {
		t.Fatal("reaction failure reopened send")
	}
	if err := r.reply(p, 4, "other"); err != nil {
		t.Fatal(err)
	}
	if r.count() != 2 {
		t.Fatal("consumed draft sent")
	}
	if r.posts[1]["to"] != p.target.address || r.posts[1]["idempotency_key"] != "telegram:601" {
		t.Fatal(r.posts)
	}
}
func TestTelegramAgentsUnknownExactReconciliation(t *testing.T) {
	r := newAgentRig(t)
	p := r.prompt(t)
	r.ambiguous = true
	if err := r.reply(p, 2, "hello"); err == nil {
		t.Fatal("ambiguous accepted")
	}
	if p.state != "unknown" {
		t.Fatal(p.state)
	}
	for _, body := range []string{"changed", "hello"} {
		m := promptReply(p, body)
		m["message_id"] = int64(601)
		if err := r.bot.onUpdate(context.Background(), agentUpdate(2, m)); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.reply(p, 3, "hello"); err != nil {
		t.Fatal(err)
	}
	if r.count() != 1 {
		t.Fatal("unknown binding changed")
	}
	r.ambiguous = false
	if err := r.reply(p, 2, "hello"); err != nil {
		t.Fatal(err)
	}
	if p.state != "accepted" || r.count() != 2 {
		t.Fatal("reconciliation failed")
	}
}
func TestTelegramAgentsInflightPinsOwnership(t *testing.T) {
	r := newAgentRig(t)
	p := r.prompt(t)
	r.entered = make(chan struct{}, 1)
	r.release = make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(r.release) }) })
	done := make(chan error, 1)
	go func() { done <- r.reply(p, 2, "first") }()
	select {
	case <-r.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("send did not reach mocked daemon")
	}
	r.bot.agents.mu.Lock()
	p.expires = time.Now().Add(-time.Minute)
	r.bot.agents.prune(time.Now())
	_, present := r.bot.agents.prompts[p.message]
	r.bot.agents.mu.Unlock()
	if !present {
		t.Fatal("inflight evicted")
	}
	if err := r.reply(p, 3, "second"); err != nil {
		t.Fatal(err)
	}
	if r.count() != 1 {
		t.Fatal("second send")
	}
	once.Do(func() { close(r.release) })
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
func TestTelegramAgentsAllFallbackBoundaries(t *testing.T) {
	for _, kind := range []string{"expired", "restart", "otherbot", "missingfrom", "wronguser", "topic", "business", "photo", "document", "forward", "cancel"} {
		t.Run(kind, func(t *testing.T) {
			r := newAgentRig(t)
			p := r.prompt(t)
			m := promptReply(p, "hello")
			switch kind {
			case "expired":
				p.expires = time.Now().Add(-time.Second)
			case "restart":
				r.bot.agents.prompts = nil
				r.bot.agents.botID = 0
			case "otherbot":
				m["reply_to_message"].(map[string]any)["from"] = map[string]any{"id": 901, "is_bot": true}
			case "missingfrom":
				m["sender_chat"] = agentChat()
			case "wronguser":
				m["from"] = agentFrom(8)
			case "topic":
				m["message_thread_id"] = int64(8)
			case "business":
				m["business_connection_id"] = "business"
			case "photo":
				m["photo"] = []any{map[string]any{"file_id": "private"}}
				delete(m, "text")
			case "document":
				m["document"] = map[string]any{"file_id": "private"}
				delete(m, "text")
			case "forward":
				m["text"] = "/fwd @elsewhere note"
			case "cancel":
				m["text"] = "/cancel"
			}
			if err := r.bot.onUpdate(context.Background(), agentUpdate(2, m)); err != nil {
				t.Fatal(err)
			}
			if r.count() != 0 || r.inbox != 0 {
				t.Fatalf("fallback posts=%d inbox=%d", r.count(), r.inbox)
			}
			r.api.mu.Lock()
			defer r.api.mu.Unlock()
			for _, c := range r.api.calls {
				if c.method == "getFile" {
					t.Fatal("upload before intercept")
				}
			}
		})
	}
}
func TestTelegramAgentsOfflineAndReusedName(t *testing.T) {
	for _, stale := range []bool{false, true} {
		t.Run(fmt.Sprint(stale), func(t *testing.T) {
			r := newAgentRig(t)
			p := r.prompt(t)
			r.mu.Lock()
			for _, row := range r.rows {
				row["status"] = "offline"
				if stale {
					row["peer_id"] = "replacement"
					row["address"] = "replacement@desk"
				}
			}
			r.mu.Unlock()
			if err := r.reply(p, 2, "hello"); err != nil {
				t.Fatal(err)
			}
			want := 1
			if stale {
				want = 0
			}
			if r.count() != want {
				t.Fatalf("posts=%d want=%d", r.count(), want)
			}
		})
	}
}
func TestTelegramAgentsCapacityAndMalformedCallbacks(t *testing.T) {
	r := newAgentRig(t)
	token, p := r.open(t)
	for _, action := range []string{"p:9223372036854775807", "p:-1", "s:999", "bad:0", "s:nope"} {
		if err := r.callback(token, p, action); err != nil {
			t.Fatal(err)
		}
	}
	r.bot.agents.prompts = map[int64]*agentPrompt{}
	for i := int64(1); i <= agentPromptCap; i++ {
		r.bot.agents.prompts[i] = &agentPrompt{state: "unknown", expires: time.Now().Add(time.Minute)}
	}
	if err := r.callback(token, p, "s:0"); err != nil {
		t.Fatal(err)
	}
	sent := r.api.sent()
	if !strings.Contains(sent[len(sent)-1].payload["text"].(string), "Too many") {
		t.Fatal("capacity not refused")
	}
	if len(r.bot.agents.prompts) != agentPromptCap {
		t.Fatal("unknown evicted")
	}
}

func TestTelegramAgentsUnboundTextKeepsExistingRoute(t *testing.T) {
	r := newAgentRig(t)
	if err := r.bot.onUpdate(context.Background(), agentUpdate(2, map[string]any{"message_id": int64(600), "text": "ordinary message"})); err != nil {
		t.Fatal(err)
	}
	if r.count() != 1 || r.posts[0]["to"] != nil {
		t.Fatal("picker changed ordinary orchestrator routing")
	}
}
func TestTelegramAgentsExpiredMarkerAndVerifiedIdentityFailure(t *testing.T) {
	r := newAgentRig(t)
	p := r.prompt(t)
	r.bot.agents.prompts = nil
	r.bot.agents.botID = 0
	r.api.script = func(_ int, c telegramCall) string {
		if c.method == "getMe" {
			return `{"ok":false,"error_code":503,"description":"unavailable"}`
		}
		return ""
	}
	if err := r.reply(p, 2, "hello"); err == nil {
		t.Fatal("unverified bot accepted")
	}
	if r.count() != 0 || r.inbox != 0 {
		t.Fatal("identity error fell through")
	}
}
func TestTelegramAgentsAmbiguousPromptCreationReservesCapacity(t *testing.T) {
	r := newAgentRig(t)
	token, p := r.open(t)
	r.api.script = func(_ int, c telegramCall) string {
		if c.method == "sendMessage" && strings.HasPrefix(textField(c.payload, "text"), agentMarker) {
			return `broken`
		}
		return ""
	}
	for i := 0; i < 2; i++ {
		if err := r.callback(token, p, "s:0"); err != nil {
			t.Fatal(err)
		}
	}
	attempts := 0
	for _, c := range r.api.sent() {
		if strings.HasPrefix(textField(c.payload, "text"), agentMarker) {
			attempts++
		}
	}
	if attempts != 1 {
		t.Fatalf("same callback created %d prompts", attempts)
	}
	if len(r.bot.agents.prompts) != 1 {
		t.Fatal("ambiguous slot not retained")
	}
	for _, draft := range r.bot.agents.prompts {
		if draft.state != "unknown" || draft.message != 0 {
			t.Fatal("ambiguous prompt became sendable")
		}
	}
	if r.count() != 0 {
		t.Fatal("selection sent")
	}
}
func TestTelegramAgentsCrossMachineLabelsAndRosterQueries(t *testing.T) {
	r := newAgentRig(t)
	r.rows[1]["machine"] = "laptop"
	r.rows[1]["address"] = "peer-1@laptop"
	rows, _, err := r.bot.agentRoster(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range rows {
		if row.address == "peer-1@laptop" {
			found = true
			if row.machine != "laptop" {
				t.Fatal("machine identity lost")
			}
		}
	}
	if !found {
		t.Fatal("remote missing")
	}
	token, p := r.open(t)
	for _, action := range []string{"s:0", "p:0"} {
		before := len(r.api.sent())
		err := r.bot.onUpdate(context.Background(), map[string]any{"callback_query": map[string]any{"id": "tap", "from": agentFrom(8), "data": "ag:" + token + ":" + action, "message": map[string]any{"message_id": p.message, "chat": agentChat(), "from": map[string]any{"id": int64(900), "is_bot": true}}}})
		if err != nil {
			t.Fatal(err)
		}
		sent := r.api.sent()
		if len(sent) != before+1 || !strings.Contains(textField(sent[len(sent)-1].payload, "text"), "unavailable") {
			t.Fatal("wrong user callback allowed")
		}
	}
	if r.count() != 0 {
		t.Fatal("wrong user sent")
	}
}

func TestTelegramAgentsPartialIdentityAndFilteredPresentation(t *testing.T) {
	r := newAgentRig(t)
	p := r.prompt(t)
	if len(r.queries) != 2 || !strings.Contains(r.queries[0], "listed=true") || !strings.Contains(r.queries[1], "listed=true") {
		t.Fatal("selection omitted owning eligibility query", r.queries)
	}
	r.partial = []string{"desk"}
	if err := r.reply(p, 2, "hello"); err != nil {
		t.Fatal(err)
	}
	if r.count() != 0 {
		t.Fatal("partial identity sent")
	}
}
func TestTelegramAgentsForgedQuoteAndCallbackOrigin(t *testing.T) {
	r := newAgentRig(t)
	token, p := r.open(t)
	err := r.bot.onUpdate(context.Background(), map[string]any{"callback_query": map[string]any{"id": "tap", "from": agentFrom(7), "data": "ag:" + token + ":s:0", "message": map[string]any{"message_id": p.message + 1, "chat": agentChat(), "from": map[string]any{"id": int64(900), "is_bot": true}}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.bot.agents.prompts) != 0 {
		t.Fatal("wrong-origin callback opened draft")
	}
	draft := &agentPrompt{message: 999}
	m := promptReply(draft, "hello")
	m["reply_to_message"].(map[string]any)["from"] = agentFrom(7)
	if err := r.bot.onUpdate(context.Background(), agentUpdate(2, m)); err != nil {
		t.Fatal(err)
	}
	if r.count() != 0 || r.inbox != 0 {
		t.Fatal("forged quote fell through")
	}
}

func TestTelegramAgentsAmbiguousPickerCommandRedelivery(t *testing.T) {
	r := newAgentRig(t)
	r.api.script = func(_ int, c telegramCall) string {
		if c.method == "getMe" {
			return `{"ok":true,"result":{"id":900,"is_bot":true}}`
		}
		// Simulate lost picker response AND failed best-effort notice.
		if c.method == "sendMessage" {
			return `broken`
		}
		return ""
	}
	update := agentUpdate(11, map[string]any{"message_id": int64(20), "text": "/AGENTS ignored"})
	for i := 0; i < 2; i++ {
		if err := r.bot.handleUpdate(context.Background(), update); err != nil {
			t.Fatal(err)
		}
	}
	attempts := 0
	for _, c := range r.api.sent() {
		if strings.HasPrefix(textField(c.payload, "text"), "Choose an agent") {
			attempts++
		}
	}
	if attempts != 1 || len(r.bot.agents.pickers) != 1 || r.bot.offset != 12 {
		t.Fatalf("attempts=%d slots=%d offset=%d", attempts, len(r.bot.agents.pickers), r.bot.offset)
	}
}
func TestTelegramAgentsEligibilityUsesServerListedRule(t *testing.T) {
	r := newAgentRig(t)
	p := r.prompt(t)
	// Real PeerInfo has no listed boolean. The server's existing listed=true
	// rule can omit this unchanged addressable child when its parent exits.
	for _, row := range r.rows {
		if _, present := row["listed"]; present {
			t.Fatal("invented wire field")
		}
	}
	r.hidden = p.target.id
	if err := r.reply(p, 2, "hello"); err != nil {
		t.Fatal(err)
	}
	if r.count() != 0 || p.state != "rejected" {
		t.Fatal("server-unlisted identity accepted")
	}
	if !strings.Contains(r.queries[len(r.queries)-1], "listed=true") {
		t.Fatal("eligibility proof bypassed owner")
	}
}
func TestTelegramAgentsCallbackIdentityFailureVisible(t *testing.T) {
	r := newAgentRig(t)
	token, p := r.open(t)
	r.bot.agents.botID = 0
	r.api.script = func(_ int, c telegramCall) string {
		if c.method == "getMe" {
			return `{"ok":false,"error_code":503,"description":"unavailable"}`
		}
		return ""
	}
	if err := r.callback(token, p, "s:0"); err != nil {
		t.Fatal(err)
	}
	sent := r.api.sent()
	if !strings.Contains(textField(sent[len(sent)-1].payload, "text"), "Could not verify") {
		t.Fatal("missing refusal")
	}
	if len(r.bot.agents.prompts) != 0 || r.count() != 0 {
		t.Fatal("unverified selection proceeded")
	}
}

func TestTelegramAgentsAcceptedCreationRedelivery(t *testing.T) {
	r := newAgentRig(t)
	token, p := r.open(t)
	if err := r.bot.onUpdate(context.Background(), agentUpdate(1, map[string]any{"message_id": int64(10), "text": keyPeers})); err != nil {
		t.Fatal(err)
	}
	if len(r.bot.agents.pickers) != 1 {
		t.Fatal("duplicate command created picker")
	}
	for i := 0; i < 2; i++ {
		if err := r.callback(token, p, "s:0"); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.bot.agents.prompts) != 1 {
		t.Fatal("duplicate callback created prompt")
	}
	picker, prompt := 0, 0
	for _, c := range r.api.sent() {
		text := textField(c.payload, "text")
		if strings.HasPrefix(text, "Choose an agent") {
			picker++
		}
		if strings.HasPrefix(text, agentMarker) {
			prompt++
		}
	}
	if picker != 1 || prompt != 1 {
		t.Fatalf("picker=%d prompt=%d", picker, prompt)
	}
}

func TestTelegramAgentsCreationReceiptsSurviveCloseAndCancel(t *testing.T) {
	r := newAgentRig(t)
	token, picker := r.open(t)
	if err := r.callback(token, picker, "s:0"); err != nil {
		t.Fatal(err)
	}
	var prompt *agentPrompt
	for _, p := range r.bot.agents.prompts {
		prompt = p
	}
	if err := r.reply(prompt, 2, "/cancel"); err != nil {
		t.Fatal(err)
	}
	if err := r.callback(token, picker, "s:0"); err != nil {
		t.Fatal(err)
	}
	if len(r.bot.agents.prompts) != 1 || prompt.state != "cancelled" {
		t.Fatal("cancel discarded creation receipt")
	}
	if err := r.callback(token, picker, "x:0"); err != nil {
		t.Fatal(err)
	}
	if err := r.bot.onUpdate(context.Background(), agentUpdate(1, map[string]any{"message_id": int64(10), "text": keyPeers})); err != nil {
		t.Fatal(err)
	}
	if len(r.bot.agents.pickers) != 1 || !picker.closed {
		t.Fatal("close discarded command receipt")
	}
	if r.count() != 0 {
		t.Fatal("cancel/close sent")
	}
}
