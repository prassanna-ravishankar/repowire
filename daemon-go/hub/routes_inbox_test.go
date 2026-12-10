package hub

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/internal/statetest"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// inboxStack is the real delivery stack (WebSocket transport, registry,
// SQLite store, inbox) behind an httptest server, with no fakes in the path.
type inboxStack struct {
	h      *Hub
	srv    *httptest.Server
	store  *state.Store
	asks   *service.AskTracker
	inbox  *service.Inbox
	human  proto.PeerID
	mcpDel *service.PeerDelivery

	// sockets holds every client socket dial opened, from the moment it
	// opened: teardown closes them all before it waits for the handlers.
	socketsMu sync.Mutex
	sockets   []stackSocket
}

// stackSocket is one client socket of the stack, the name it dialled as and,
// once its handshake is done, its peer id.
type stackSocket struct {
	name string
	conn *websocket.Conn
	id   proto.PeerID
}

// stackHandlerWait bounds the teardown's wait for the WebSocket handlers once
// every client socket is closed. A handler still running after it is a hub
// bug, named in the failure rather than hanging the package (#1192).
const stackHandlerWait = 10 * time.Second

func newInboxStack(t *testing.T) *inboxStack {
	t.Helper()
	return newInboxStackWith(t, config.HumanConfig{})
}

func newInboxStackWith(t *testing.T, human config.HumanConfig) *inboxStack {
	t.Helper()
	// Registered before t.TempDir, so it runs after its RemoveAll: if that
	// failed (#839, "directory not empty"), name what was left, without
	// delaying or masking the race.
	var dir string
	t.Cleanup(func() {
		if es, err := os.ReadDir(dir); err == nil && len(es) > 0 {
			var names []string
			for _, e := range es {
				names = append(names, e.Name())
			}
			t.Logf("#839: left in the store dir after cleanup: %v", names)
		}
	})
	dir = t.TempDir()
	store := statetest.NewStore(t, filepath.Join(dir, "state.db"))
	transport := service.NewWebSocketTransport()
	reg, err := peer.NewRegistry(context.Background(), memStore{}, deadLive{}, transport)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHubWithTransport(reg, transport, "")
	asks := service.NewAskTracker(0)
	delivery := service.NewPeerDelivery(reg, h.Router(), transport, asks, store)
	inbox := service.NewInbox(store, reg, transport, asks, human)
	asks.SetOnSettled(inbox.AskSettled) // as main wires it
	humanID, humanName, err := service.RegisterHumanPeer(context.Background(), reg, "prass", "m")
	if err != nil {
		t.Fatal(err)
	}
	inbox.SetHuman(humanID, humanName)
	delivery.WithInbox(inbox)
	h.WithMessaging(delivery, store).WithAskLifecycle(asks, delivery, reg).WithInbox(inbox).WithSessionRoutes(reg, store)
	h.store = store // queued replay on connect

	mux := http.NewServeMux()
	mux.HandleFunc("/ws", h.HandleWS)
	h.messaging.Register(mux, h.requireAuth)
	h.registerAskLifecycleRoutes(mux)
	h.registerMailRoutes(mux)
	h.registerInboxRoutes(mux)
	h.registerConversationRoutes(mux)
	h.registerSessionRoutes(mux)
	h.EventsStreamRoutes(mux)
	srv := httptest.NewServer(mux)
	s := &inboxStack{h: h, srv: srv, store: store, asks: asks, inbox: inbox, human: humanID, mcpDel: delivery}
	t.Cleanup(func() {
		// As main shuts down, and before the store closes: close every client
		// socket the stack opened, wait (bounded) for each handler's
		// teardown, then join the hub's replay workers and receipt waits
		// (#1099), the inbox, delivery and the registry's goroutines, which
		// can all still write (#839).
		s.closeSockets()
		srv.Close()
		s.waitHandlers(t, stackHandlerWait)
		h.Shutdown(ShutdownParts{Inbox: inbox, Delivery: delivery, Registry: reg, Store: store})
	})
	return s
}

// dial opens a client socket to the stack's /ws, owned by the stack from
// here on: whatever the test does next, teardown closes it.
func (s *inboxStack) dial(t *testing.T, ctx context.Context, name string) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(s.srv.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	s.socketsMu.Lock()
	s.sockets = append(s.sockets, stackSocket{name: name, conn: conn})
	s.socketsMu.Unlock()
	return conn
}

func (s *inboxStack) closeSockets() {
	s.socketsMu.Lock()
	defer s.socketsMu.Unlock()
	for _, c := range s.sockets {
		_ = c.conn.CloseNow()
	}
}

// waitHandlers waits up to bound (stackHandlerWait in teardown) for every
// WebSocket handler to return. Past it, it fails naming the sockets the
// stack dialled, and teardown goes on.
func (s *inboxStack) waitHandlers(t interface{ Errorf(string, ...any) }, bound time.Duration) {
	done := make(chan struct{})
	go func() { s.h.wsHandlers.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(bound):
		var sockets []string
		s.socketsMu.Lock()
		for _, c := range s.sockets {
			switch {
			case c.id == "":
				sockets = append(sockets, c.name+" (no handshake)")
			case s.h.transport.IsConnected(c.id):
				sockets = append(sockets, fmt.Sprintf("%s (%s, still on the transport)", c.name, c.id))
			default:
				sockets = append(sockets, fmt.Sprintf("%s (%s)", c.name, c.id))
			}
		}
		s.socketsMu.Unlock()
		t.Errorf("teardown: a WebSocket handler is still running %s after the stack closed every client socket: %v. "+
			"A handler whose socket is closed should return: look for a connect step or a write it blocks in",
			bound, sockets)
	}
}

// wsClient is one connected peer that records every frame it was handed.
type wsClient struct {
	t      *testing.T
	conn   *websocket.Conn
	id     proto.PeerID
	mu     sync.Mutex
	frames []map[string]any
	// receipt, when set, answers inbox_item frames (the fake surface).
	receipt func(frame map[string]any, n int) map[string]any
	// ack, when set, answers every other frame carrying a delivery_id with a
	// delivery_ack of the status it returns, none for ""; unset, ask and notify
	// frames are acked accepted, as the real ws-hook does.
	ack func(frame map[string]any) string
}

func (s *inboxStack) connect(t *testing.T, frame map[string]any, receipt func(map[string]any, int) map[string]any) *wsClient {
	t.Helper()
	return s.connectAcking(t, frame, receipt, nil)
}

// connectAcking is connect with the client's ack set before it reads a frame.
func (s *inboxStack) connectAcking(t *testing.T, frame map[string]any, receipt func(map[string]any, int) map[string]any, ack func(map[string]any) string) *wsClient {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := s.dial(t, ctx, fmt.Sprint(frame["display_name"]))
	frame["type"] = "connect"
	if err := wsjson.Write(ctx, conn, frame); err != nil {
		t.Fatal(err)
	}
	var connected proto.ConnectedFrame
	if err := wsjson.Read(ctx, conn, &connected); err != nil || connected.Type != proto.FrameConnected {
		t.Fatalf("connect: %+v %v", connected, err)
	}
	c := &wsClient{t: t, conn: conn, id: connected.SessionID, receipt: receipt, ack: ack}
	s.socketsMu.Lock()
	for i := range s.sockets {
		if s.sockets[i].conn == conn {
			s.sockets[i].id = c.id
		}
	}
	s.socketsMu.Unlock()
	go c.loop()
	deadline := time.Now().Add(2 * time.Second)
	for !s.h.transport.IsConnected(c.id) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	// The transport is ready before the handler has done its connect steps
	// (inbox catch-up, surface release, the replay request); a pong comes
	// back only through the read loop that starts after them, so a test
	// never races those steps (#756).
	if _, err := s.h.transport.Ping(context.Background(), c.id, 10*time.Second); err != nil {
		t.Fatalf("connect: the handler never reached its read loop: %v", err)
	}
	return c
}

func (c *wsClient) loop() {
	ctx := context.Background()
	for {
		var frame map[string]any
		if err := wsjson.Read(ctx, c.conn, &frame); err != nil {
			return
		}
		if frame["type"] == "ping" { // answered as the ws-hook does, not recorded
			_ = wsjson.Write(ctx, c.conn, map[string]any{"type": "pong"})
			continue
		}
		c.mu.Lock()
		c.frames = append(c.frames, frame)
		n, answer := len(c.frames), c.ack
		c.mu.Unlock()
		if frame["type"] == "inbox_item" && c.receipt != nil {
			ack := c.receipt(frame, n)
			ack["type"], ack["delivery_id"] = "delivery_ack", frame["delivery_id"]
			_ = wsjson.Write(ctx, c.conn, ack)
		} else if frame["delivery_id"] != nil {
			status := ""
			if answer != nil {
				status = answer(frame)
			} else if frame["type"] == "ask" || frame["type"] == "notify" {
				status = "accepted" // as the real ws-hook, once its inbox takes the frame
			}
			if status != "" {
				_ = wsjson.Write(ctx, c.conn, map[string]any{"type": "delivery_ack", "delivery_id": frame["delivery_id"], "message_type": frame["type"], "status": status})
			}
		}
	}
}

// waitFrame returns the first frame matching match, waiting up to 3s.
func (c *wsClient) waitFrame(match func(map[string]any) bool) map[string]any {
	c.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		for _, f := range c.frames {
			if match(f) {
				c.mu.Unlock()
				return f
			}
		}
		c.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	c.t.Fatalf("frame never arrived; have %+v", c.frames)
	return nil
}

func ofType(typ string) func(map[string]any) bool {
	return func(f map[string]any) bool { return f["type"] == typ }
}

func decodeBody(t *testing.T, resp *http.Response) map[string]any {
	t.Helper()
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode >= 300 {
		t.Fatalf("status %d: %+v", resp.StatusCode, out)
	}
	return out
}

// waitStage polls the ledger for stage on traceID (pushes are asynchronous).
func (s *inboxStack) waitStage(t *testing.T, traceID, stage string) state.TraceRow {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rows, _ := s.store.StagesFor(context.Background(), traceID)
		for _, r := range rows {
			if r.Stage == stage {
				return r
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	rows, _ := s.store.StagesFor(context.Background(), traceID)
	t.Fatalf("%s never recorded %s; have %v", traceID, stage, rows)
	return state.TraceRow{}
}

func telegramSurface(frame map[string]any, n int) map[string]any {
	return map[string]any{"status": "pushed", "surface_ref": fmt.Sprint(1000 + n)}
}

// TestHumanInboxEndToEnd drives the whole loop on the real stack: an agent
// notifies "telegram" and the human's inbox stores it and the Telegram
// surface receipts it; an agent asks the human and a Telegram reply-to acks
// it; the human asks an agent from Telegram and the answer threads back under
// the human's own message.
func TestHumanInboxEndToEnd(t *testing.T) {
	s := newInboxStack(t)
	bridge := s.connect(t, map[string]any{"display_name": "telegram", "circle": "default", "backend": "claude-code",
		"role": "service", "path": "/telegram", "capabilities": []string{proto.CapInboxSurface}}, telegramSurface)
	agent := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)

	// 1. notify to the legacy address lands in the inbox, with a receipt.
	notified := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(agent.id), "to_peer": "telegram", "text": "PR is up: https://example.test/1"}))
	itemID, _ := notified["inbox_item_id"].(string)
	if itemID == "" || notified["to_peer_name"] != "prass" || fmt.Sprint(notified["surfaces"]) != "[telegram]" {
		t.Fatalf("notify receipt = %+v", notified)
	}
	pushed := bridge.waitFrame(ofType("inbox_item"))
	if item, _ := pushed["item"].(map[string]any); item["text"] != "PR is up: https://example.test/1" || item["kind"] != "notify" {
		t.Fatalf("surface got %+v", pushed)
	}
	deliveryID := notified["delivery_id"].(string)
	if row := s.waitStage(t, deliveryID, "surface_pushed"); row.Detail["surface"] != "telegram" {
		t.Fatalf("surface_pushed = %+v", row)
	}
	rows, _ := s.store.StagesFor(context.Background(), deliveryID)
	assertInboxTraceOrder(t, rows)
	for _, r := range rows {
		raw, _ := json.Marshal(r.Detail)
		if strings.Contains(string(raw), "example.test") {
			t.Fatalf("trace %s carries message text: %s", r.Stage, raw)
		}
	}
	if s.asks.OpenCount() != 0 {
		t.Fatal("a plain notify opened an ask")
	}

	// 2. MCP notify_peer goes through the same traced path.
	res, err := s.h.mcpNotifyPeer(context.Background(), s.mcpDel, mcpNotifyPeerArgs{PeerName: "telegram", Message: "via mcp"}, string(agent.id))
	if err != nil {
		t.Fatal(err)
	}
	out := mcpText(t, res)
	mcpDelivery := strings.Fields(out)[0]
	if !strings.Contains(out, "inbox_item=inb-") || !strings.Contains(out, "surfaces=telegram") {
		t.Fatalf("notify_peer result = %q", out)
	}
	s.waitStage(t, mcpDelivery, "created")
	s.waitStage(t, mcpDelivery, "inbox_stored")

	// 3. An agent asks the human; a Telegram reply-to on that message acks it.
	asked := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": "merge #12?"}))
	cid := asked["correlation_id"].(string)
	if inbox, _ := asked["inbox"].(map[string]any); inbox["item_id"] == "" {
		t.Fatalf("ask receipt = %+v", asked)
	}
	askFrame := bridge.waitFrame(func(f map[string]any) bool {
		item, _ := f["item"].(map[string]any)
		return item != nil && item["kind"] == "ask"
	})
	askItem := askFrame["item"].(map[string]any)
	if askItem["correlation_id"] != cid {
		t.Fatalf("ask item = %+v", askItem)
	}
	ref := s.waitStage(t, cid, "surface_pushed")
	stored, _ := s.store.InboxItem(context.Background(), ref.Detail["item_id"].(string))
	replied := decodeBody(t, postJSON(t, s.srv.URL+"/inbox/reply", map[string]any{
		"surface": "telegram", "surface_ref": stored.Pushes[0].SurfaceRef, "ref": "2001", "text": "yes, merge"}))
	if replied["action"] != "acked" || replied["correlation_id"] != cid {
		t.Fatalf("reply = %+v", replied)
	}
	agent.waitFrame(func(f map[string]any) bool {
		return f["type"] == "notify" && strings.Contains(fmt.Sprint(f["text"]), "yes, merge")
	})
	if ask, _ := s.asks.Get(cid); !ask.Closed || ask.CloseReason != "ack_with_msg" {
		t.Fatalf("ask after reply = %+v", ask)
	}
	s.waitStage(t, cid, "inbox_replied")

	// 4. The human asks the agent from Telegram; the ack threads under it.
	mine := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": "telegram", "to_peer": string(agent.id), "text": "status?",
		"origin": map[string]any{"surface": "telegram", "ref": "77"}}))
	myCID := mine["correlation_id"].(string)
	if ask, _ := s.asks.Get(myCID); ask.FromPeerID != s.human {
		t.Fatalf("an ask typed on telegram must come from the human, got %s", ask.FromPeerID)
	}
	humanAsk := agent.waitFrame(func(f map[string]any) bool { return f["type"] == "ask" && f["correlation_id"] == myCID })
	if humanAsk["from_role"] != "human" || humanAsk["from_peer"] != "prass" {
		t.Fatalf("the agent must see the human's ask framed as human: %+v", humanAsk)
	}
	decodeBody(t, postJSON(t, s.srv.URL+"/ack", map[string]any{"correlation_id": myCID, "message": "all green"}))
	answer := bridge.waitFrame(func(f map[string]any) bool {
		item, _ := f["item"].(map[string]any)
		return item != nil && item["kind"] == "answer"
	})
	if answer["reply_to_ref"] != "77" || answer["item"].(map[string]any)["text"] != "all green" {
		t.Fatalf("answer frame = %+v", answer)
	}

	// 5. Read on one surface is read everywhere.
	listed := decodeBody(t, httpGet(t, s.srv.URL+"/inbox?unread=1"))
	before := len(anyList(listed["items"]))
	decodeBody(t, postJSON(t, s.srv.URL+"/inbox/"+itemID+"/read", map[string]any{"surface": "cli"}))
	after := len(anyList(decodeBody(t, httpGet(t, s.srv.URL+"/inbox?unread=1"))["items"]))
	if after != before-1 {
		t.Fatalf("unread %d -> %d after read", before, after)
	}
	s.waitStage(t, notified["delivery_id"].(string), "inbox_read")
}

// TestHumanInboxCatchUpOnReconnect (#480): an item stored while the Telegram
// bridge was down is pushed to it when it connects.
func TestHumanInboxCatchUpOnReconnect(t *testing.T) {
	s := newInboxStack(t)
	agent := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	notified := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": "while you were away"}))
	if hook, _ := notified["hook_delivery"].(map[string]any); fmt.Sprint(hook["surfaces"]) != "[]" {
		t.Fatalf("no surface was connected, receipt = %+v", notified)
	}
	bridge := s.connect(t, map[string]any{"display_name": "telegram", "circle": "default", "backend": "claude-code",
		"role": "service", "path": "/telegram", "capabilities": []string{proto.CapInboxSurface}}, telegramSurface)
	pushed := bridge.waitFrame(ofType("inbox_item"))
	if item, _ := pushed["item"].(map[string]any); item["text"] != "while you were away" {
		t.Fatalf("catch-up pushed %+v", pushed)
	}
	s.waitStage(t, notified["delivery_id"].(string), "surface_pushed")
}

// TestHumanInboxSurfaceFailureIsRecordedNotFatal: a surface that reports a
// failed push leaves the item stored and a surface_failed trace with only the
// error class; the sender still got its receipt.
func TestHumanInboxSurfaceFailureIsRecordedNotFatal(t *testing.T) {
	s := newInboxStack(t)
	bridge := s.connect(t, map[string]any{"display_name": "telegram", "circle": "default", "backend": "claude-code",
		"role": "service", "path": "/telegram", "capabilities": []string{proto.CapInboxSurface}},
		func(map[string]any, int) map[string]any {
			return map[string]any{"status": "failed", "error_class": "network"}
		})
	agent := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	body := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": "hello"}))
	bridge.waitFrame(ofType("inbox_item"))
	row := s.waitStage(t, body["delivery_id"].(string), "surface_failed")
	if row.Status != "fail" || row.Detail["error_class"] != "network" {
		t.Fatalf("surface_failed = %+v", row)
	}
	item, _ := s.store.InboxItem(context.Background(), body["inbox_item_id"].(string))
	if item == nil || item.Pushes[0].Status != state.PushFailed {
		t.Fatalf("item = %+v", item)
	}
}

// assertInboxTraceOrder checks the documented partial order: created, then
// inbox_stored, then each surface stage. The hub's resolved_peer is written
// when Notify returns, so it may land before or after a fast surface's push.
func assertInboxTraceOrder(t *testing.T, rows []state.TraceRow) {
	t.Helper()
	at := map[string]int{}
	for i, r := range rows {
		if _, seen := at[r.Stage]; !seen {
			at[r.Stage] = i
		}
	}
	created, ok1 := at["created"]
	stored, ok2 := at["inbox_stored"]
	_, ok3 := at["resolved_peer"]
	if !ok1 || !ok2 || !ok3 || created != 0 || stored != 1 {
		t.Fatalf("trace must start created, inbox_stored and include resolved_peer: %v", rows)
	}
	for _, stage := range []string{"surface_pushed", "surface_failed"} {
		if i, ok := at[stage]; ok && i < stored {
			t.Fatalf("%s before inbox_stored: %v", stage, rows)
		}
	}
}

// TestHumanInboxReplyToAnyChunk: a long item renders as several Telegram
// messages; a reply to a later chunk still acks the ask behind it.
func TestHumanInboxReplyToAnyChunk(t *testing.T) {
	s := newInboxStack(t)
	s.connect(t, map[string]any{"display_name": "telegram", "circle": "default", "backend": "claude-code",
		"role": "service", "path": "/telegram", "capabilities": []string{proto.CapInboxSurface}},
		func(map[string]any, int) map[string]any {
			return map[string]any{"status": "pushed", "surface_ref": "500", "surface_refs": []string{"500", "501", "502"}}
		})
	agent := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	asked := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": strings.Repeat("long ", 2000)}))
	cid := asked["correlation_id"].(string)
	s.waitStage(t, cid, "surface_pushed")

	replied := decodeBody(t, postJSON(t, s.srv.URL+"/inbox/reply", map[string]any{
		"surface": "telegram", "surface_ref": "502", "ref": "600", "text": "ok"}))
	if replied["action"] != "acked" || replied["correlation_id"] != cid {
		t.Fatalf("reply to the last chunk = %+v", replied)
	}
	if ask, _ := s.asks.Get(cid); !ask.Closed {
		t.Fatalf("ask still open after a reply to a later chunk: %+v", ask)
	}
}

// TestHumanQueuedDeliveriesKeepHumanRole: with a custom human name, a notify
// the human sent to an offline agent replays over WS, and drains over
// /deliveries/pending, framed as human.
func TestHumanQueuedDeliveriesKeepHumanRole(t *testing.T) {
	s := newInboxStack(t)
	connect := map[string]any{"display_name": "beta", "circle": "default", "backend": "claude-code", "role": "agent", "path": "/work/beta"}
	beta := s.connect(t, connect, nil)
	_ = beta.conn.CloseNow()
	deadline := time.Now().Add(2 * time.Second)
	for s.h.transport.IsConnected(beta.id) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	for _, text := range []string{"replay me", "drain me"} {
		body := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": "prass", "to_peer": string(beta.id), "text": text}))
		if body["queued"] != true {
			t.Fatalf("notify to an offline agent must queue: %+v", body)
		}
	}
	pending := decodeBody(t, httpGet(t, s.srv.URL+"/deliveries/pending?peer_id="+string(beta.id)))
	drained := anyList(pending["deliveries"])
	if len(drained) != 2 {
		t.Fatalf("pending = %+v", pending)
	}
	for _, raw := range drained {
		d := raw.(map[string]any)
		if d["from_role"] != "human" || d["from_peer"] != "prass" {
			t.Fatalf("drained delivery loses the human framing: %+v", d)
		}
	}

	decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": "prass", "to_peer": string(beta.id), "text": "replay me"}))
	connect["peer_id"] = string(beta.id)
	again := s.connect(t, connect, nil)
	replayed := again.waitFrame(func(f map[string]any) bool { return f["type"] == "notify" && f["text"] == "replay me" })
	if replayed["from_role"] != "human" || replayed["from_peer"] != "prass" {
		t.Fatalf("replayed frame loses the human framing: %+v", replayed)
	}
}

// sseClient is an open /events/stream connection that records every event.
type sseClient struct {
	mu     sync.Mutex
	events []map[string]any
	cancel context.CancelFunc
}

func (s *inboxStack) openStream(t *testing.T, query string) *sseClient {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, s.srv.URL+"/events/stream"+query, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	c := &sseClient{cancel: cancel}
	go func() {
		defer resp.Body.Close()
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 1<<20), 1<<20)
		for scanner.Scan() {
			line := scanner.Text()
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var ev map[string]any
			if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev) == nil {
				c.mu.Lock()
				c.events = append(c.events, ev)
				c.mu.Unlock()
			}
		}
	}()
	t.Cleanup(cancel)
	return c
}

func (c *sseClient) waitEvent(t *testing.T, match func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		for _, ev := range c.events {
			if match(ev) {
				c.mu.Unlock()
				return ev
			}
		}
		c.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("event never streamed; have %+v", c.events)
	return nil
}

// waitSurfaceStage polls for stage recorded by one surface on traceID.
func (s *inboxStack) waitSurfaceStage(t *testing.T, traceID, stage, surface string) state.TraceRow {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rows, _ := s.store.StagesFor(context.Background(), traceID)
		for _, r := range rows {
			if r.Stage == stage && r.Detail["surface"] == surface {
				return r
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	rows, _ := s.store.StagesFor(context.Background(), traceID)
	t.Fatalf("%s never recorded %s by %s; have %v", traceID, stage, surface, rows)
	return state.TraceRow{}
}

func (s *inboxStack) dashboardLive(t *testing.T, want bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if human, ok := s.h.reg.GetPeer(s.human); ok {
			surfaces, _ := human.Metadata["surfaces"].(map[string]any)
			dash, _ := surfaces["dashboard"].(map[string]any)
			if dash["live"] == want && s.h.dashboard.Live() == want {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("dashboard presence never became live=%v", want)
}

// TestHumanInboxDashboardSurface: an open dashboard is an inbox surface like
// Telegram. Its event stream is its channel: it is live while a dashboard
// stream is open, a push is receipted once the stream flushed the item, and
// opening the item on the dashboard marks it read for every surface,
// Telegram included.
func TestHumanInboxDashboardSurface(t *testing.T) {
	s := newInboxStack(t)
	bridge := s.connect(t, map[string]any{"display_name": "telegram", "circle": "default", "backend": "claude-code",
		"role": "service", "path": "/telegram", "capabilities": []string{proto.CapInboxSurface}}, telegramSurface)
	agent := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)

	// Any other event-stream reader (a CLI tail, a share viewer) is not the dashboard.
	s.openStream(t, "")
	plain := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": "before"}))
	if fmt.Sprint(plain["surfaces"]) != "[telegram]" {
		t.Fatalf("a plain stream must not count as the dashboard: %+v", plain)
	}

	dash := s.openStream(t, "?surface=dashboard")
	s.dashboardLive(t, true)

	notified := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": "deployed"}))
	itemID := notified["inbox_item_id"].(string)
	if fmt.Sprint(notified["surfaces"]) != "[dashboard telegram]" {
		t.Fatalf("receipt surfaces = %+v", notified["surfaces"])
	}
	ev := dash.waitEvent(t, func(ev map[string]any) bool { return ev["type"] == "inbox_item" && ev["item_id"] == itemID })
	if ev["kind"] != "notify" || ev["from_peer_id"] != string(agent.id) || ev["text"] != nil {
		t.Fatalf("inbox_item event = %+v (it must not carry the text)", ev)
	}
	deliveryID := notified["delivery_id"].(string)
	if row := s.waitSurfaceStage(t, deliveryID, "surface_pushed", "dashboard"); row.Detail["verified"] != true || row.Detail["item_id"] != itemID {
		t.Fatalf("dashboard surface_pushed = %+v", row)
	}
	s.waitSurfaceStage(t, deliveryID, "surface_pushed", "telegram")
	bridge.waitFrame(func(f map[string]any) bool { return f["delivery_id"] == itemID })

	// Opening the item on the dashboard reads it on every surface.
	decodeBody(t, postJSON(t, s.srv.URL+"/inbox/"+itemID+"/read", map[string]any{"surface": "dashboard"}))
	if row := s.waitSurfaceStage(t, deliveryID, "inbox_read", "dashboard"); row.Detail["item_id"] != itemID {
		t.Fatalf("inbox_read = %+v", row)
	}
	for _, raw := range anyList(decodeBody(t, httpGet(t, s.srv.URL+"/inbox?unread=1"))["items"]) {
		if raw.(map[string]any)["id"] == itemID {
			t.Fatal("an item opened on the dashboard is still unread for Telegram")
		}
	}
	item := decodeBody(t, httpGet(t, s.srv.URL+"/inbox/"+itemID))
	if item["read"] != true || item["read_surface"] != "dashboard" {
		t.Fatalf("item after dashboard read = %+v", item)
	}
	dash.waitEvent(t, func(ev map[string]any) bool {
		return ev["type"] == "inbox_updated" && ev["item_id"] == itemID && ev["read"] == true
	})

	// A read from Telegram fans out to the dashboard the same way.
	decodeBody(t, postJSON(t, s.srv.URL+"/inbox/"+plain["inbox_item_id"].(string)+"/read", map[string]any{"surface": "telegram"}))
	dash.waitEvent(t, func(ev map[string]any) bool {
		return ev["type"] == "inbox_updated" && ev["item_id"] == plain["inbox_item_id"] && ev["surface"] == "telegram"
	})

	// Closing the dashboard takes it off the surface list.
	dash.cancel()
	s.dashboardLive(t, false)
	after := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": "after"}))
	if fmt.Sprint(after["surfaces"]) != "[telegram]" {
		t.Fatalf("a closed dashboard still received a push: %+v", after["surfaces"])
	}
}

// TestHumanInboxDashboardReplyClosesTheAsk: the dashboard's reply box closes
// an open ask with the typed text, and on a plain item asks the sender back,
// exactly as the CLI does.
func TestHumanInboxDashboardReplyClosesTheAsk(t *testing.T) {
	s := newInboxStack(t)
	agent := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	s.openStream(t, "?surface=dashboard")
	s.dashboardLive(t, true)

	asked := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": "merge #12?"}))
	cid := asked["correlation_id"].(string)
	itemID := asked["inbox"].(map[string]any)["item_id"].(string)
	s.waitSurfaceStage(t, cid, "surface_pushed", "dashboard")
	replied := decodeBody(t, postJSON(t, s.srv.URL+"/inbox/"+itemID+"/reply", map[string]any{"surface": "dashboard", "text": "yes"}))
	if replied["action"] != "acked" {
		t.Fatalf("reply = %+v", replied)
	}
	agent.waitFrame(func(f map[string]any) bool {
		return f["type"] == "notify" && strings.Contains(fmt.Sprint(f["text"]), "yes")
	})
	s.waitSurfaceStage(t, cid, "inbox_replied", "dashboard")

	notified := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": "fyi"}))
	back := decodeBody(t, postJSON(t, s.srv.URL+"/inbox/"+notified["inbox_item_id"].(string)+"/reply", map[string]any{"surface": "dashboard", "text": "why?"}))
	if back["action"] != "replied" || back["correlation_id"] != nil {
		t.Fatalf("reply to a notify = %+v", back)
	}
	// Mail on the note's thread (#994): a message, no ask opened.
	agent.waitFrame(func(f map[string]any) bool {
		return f["type"] == "notify" && strings.Contains(fmt.Sprint(f["text"]), "why?") && f["from_role"] == "human"
	})
}

func httpGet(t *testing.T, url string) *http.Response {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func anyList(v any) []any { out, _ := v.([]any); return out }

func mcpText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if res == nil || len(res.Content) != 1 {
		t.Fatalf("tool result = %+v", res)
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content = %T", res.Content[0])
	}
	return text.Text
}

// #591: once an ask moves away from the human, the human's reply must not
// resolve it under the new holder: it is refused, nothing is sent, and the
// item reads unanswerable.
func TestHumanInboxReplyToAMovedAskIsRefused(t *testing.T) {
	s := newInboxStack(t)
	agent := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)

	asked := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": "merge #12?"}))
	cid := asked["correlation_id"].(string)
	itemID := asked["inbox"].(map[string]any)["item_id"].(string)
	if view := decodeBody(t, httpGet(t, s.srv.URL+"/inbox/"+itemID)); view["answerable"] != true {
		t.Fatalf("fresh item = %+v", view)
	}
	// An admin hand-off (no from_peer) moves the ask from the human to beta.
	if moved := postJSON(t, s.srv.URL+"/asks/"+cid+"/delegate", map[string]any{"to_peer": "beta-claude-code"}); moved.StatusCode != http.StatusOK {
		t.Fatalf("move: %d", moved.StatusCode)
	}
	resp := postJSON(t, s.srv.URL+"/inbox/"+itemID+"/reply", map[string]any{"surface": "dashboard", "text": "yes"})
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || body["error"] != "ask_moved" || body["holder"] != "beta-claude-code" {
		t.Fatalf("reply to a moved ask: %d %+v", resp.StatusCode, body)
	}
	if view := decodeBody(t, httpGet(t, s.srv.URL+"/inbox/"+itemID)); view["answerable"] != false {
		t.Fatalf("moved item = %+v", view)
	}
	if ask, _ := s.asks.Get(cid); ask.Closed {
		t.Fatal("the human's reply closed an ask that had moved to beta")
	}
}

// On Slack a thread reply names only the thread root, which names the newest
// item posted there. When that is a progress notify filed under the human's
// open ask, the reply still answers the ask rather than opening a new one.
func TestHumanInboxThreadReplyUnderProgressAnswersTheOpenAsk(t *testing.T) {
	s := newInboxStack(t)
	s.connect(t, map[string]any{"display_name": "slack", "circle": "default", "backend": "claude-code",
		"role": "service", "path": "/slack", "capabilities": []string{proto.CapInboxSurface}},
		func(_ map[string]any, n int) map[string]any {
			// The ask starts thread 1.1; the progress notify is posted in it
			// and names the root first, as the Slack bridge does.
			if n == 1 {
				return map[string]any{"status": "pushed", "surface_ref": "1.1", "surface_refs": []string{"1.1"}}
			}
			return map[string]any{"status": "pushed", "surface_ref": "1.1", "surface_refs": []string{"1.1", "1.2"}}
		})
	agent := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	asked := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": "ship it?"}))
	cid := asked["correlation_id"].(string)
	s.waitStage(t, cid, "surface_pushed")
	progress := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": "CI is running", "correlation_id": cid}))
	if progress["thread_id"] != cid {
		t.Fatalf("progress not threaded: %+v", progress)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if found, _ := s.store.InboxItemBySurfaceRef(context.Background(), "slack", "1.1"); found != nil && found.Kind == "notify" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the progress notify was never receipted on the thread root")
		}
		time.Sleep(5 * time.Millisecond)
	}

	replied := decodeBody(t, postJSON(t, s.srv.URL+"/inbox/reply", map[string]any{
		"surface": "slack", "surface_ref": "1.1", "ref": "1.1", "text": "yes, ship it"}))
	if replied["action"] != "acked" || replied["correlation_id"] != cid {
		t.Fatalf("thread reply = %+v; want it to answer the open ask", replied)
	}
	if ask, _ := s.asks.Get(cid); !ask.Closed {
		t.Fatalf("ask still open: %+v", ask)
	}
}

// The human's answer is stored on their inbox item, whichever way it came:
// an inbox reply carries its surface, a direct /answer reads "api" and keeps
// the chosen option's id beside its title.
func TestHumanReplyTextIsStoredOnTheInboxItem(t *testing.T) {
	s := newInboxStack(t)
	agent := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)

	asked := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": "merge #12?"}))
	itemID := asked["inbox"].(map[string]any)["item_id"].(string)
	if r := decodeBody(t, postJSON(t, s.srv.URL+"/inbox/"+itemID+"/reply", map[string]any{"surface": "ios", "text": "Here"})); r["action"] != "acked" {
		t.Fatalf("reply = %+v", r)
	}
	item := decodeBody(t, httpGet(t, s.srv.URL+"/inbox/"+itemID))
	if item["reply_text"] != "Here" || item["reply_surface"] != "ios" || item["replied"] != true || item["reply_option_id"] != nil {
		t.Fatalf("item after an inbox reply = %+v", item)
	}

	options := []map[string]any{{"id": "yes", "title": "Yes, deploy"}, {"id": "later", "title": "Later"}}
	choice := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": "deploy?",
		"question": map[string]any{"kind": "choice", "options": options}}))
	choiceItem := choice["inbox"].(map[string]any)["item_id"].(string)
	human := string(s.human)
	if resp := postJSON(t, s.srv.URL+"/answer", map[string]any{"correlation_id": choice["correlation_id"], "from_peer": human, "option_id": "yes"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("answer: %d", resp.StatusCode)
	}
	item = decodeBody(t, httpGet(t, s.srv.URL+"/inbox/"+choiceItem))
	if item["reply_text"] != "Yes, deploy" || item["reply_option_id"] != "yes" || item["reply_surface"] != "api" || item["replied"] != true {
		t.Fatalf("item after a direct answer = %+v", item)
	}
}

// #690: a pull-mode ask's reply is recorded as a reply message to the asker,
// in full, so an asker that stopped waiting can still read it.
func TestPullAskReplyIsRecordedForTheAsker(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	agent := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)

	asked := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": "long answer please", "reply_delivery": "pull"}))
	cid := asked["correlation_id"].(string)
	itemID := asked["inbox"].(map[string]any)["item_id"].(string)
	long := strings.Repeat("word ", 300) + "END"
	if r := decodeBody(t, postJSON(t, s.srv.URL+"/inbox/"+itemID+"/reply", map[string]any{"surface": "ios", "text": long})); r["action"] != "acked" {
		t.Fatalf("reply = %+v", r)
	}
	got, err := s.store.ListPeerMessages(context.Background(), state.PeerMessageFilter{PeerID: string(agent.id)})
	if err != nil {
		t.Fatal(err)
	}
	var reply *state.PeerMessage
	for i := range got {
		if got[i].Kind == state.MessageReply && got[i].CorrelationID == cid {
			reply = &got[i]
		}
	}
	if reply == nil || reply.Text != long || reply.FromPeerID != string(s.human) || reply.ReadAt != "" {
		t.Fatalf("pull reply message = %+v (all %d)", reply, len(got))
	}
}

// A reply stored before #719 kept the wire frame in its body; the view shows
// the body, and a frame naming another ask is left as written.
func TestMessageViewDropsALegacyReplyFrame(t *testing.T) {
	s := newInboxStack(t)
	legacy := &state.PeerMessage{Kind: state.MessageReply, CorrelationID: "ask-1", Text: "[ack #ask-1 from @human] the second"}
	if v := s.h.messageView(legacy, true); *v.Text != "the second" || v.Preview != "the second" {
		t.Fatalf("legacy view = %q / %q", *v.Text, v.Preview)
	}
	other := &state.PeerMessage{Kind: state.MessageReply, CorrelationID: "ask-1", Text: "[ack #ask-2 from @human] quoted"}
	if v := s.h.messageView(other, true); *v.Text != other.Text {
		t.Fatalf("foreign frame rewritten: %q", *v.Text)
	}
}

// An asker that waited on its ask and gave up (wait_on_ack timed out) is not
// waiting any more: the reply that lands later is pushed into its session like
// any message, and stored as its body, with the frame's facts as fields.
func TestReplyAfterAWaitTimedOutIsPushedToTheAsker(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	agent := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)

	asked := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": "which one?"}))
	cid := asked["correlation_id"].(string)
	itemID := asked["inbox"].(map[string]any)["item_id"].(string)
	waited := decodeBody(t, postJSON(t, s.srv.URL+"/asks/"+cid+"/wait", map[string]any{"peer_id": string(agent.id), "timeout_seconds": 0.05}))
	if waited["status"] != "pending" {
		t.Fatalf("wait = %+v", waited)
	}
	if ask, _ := s.h.ask.asks.Get(cid); ask.ReplyDelivery != "push" {
		t.Fatalf("after the wait timed out the ask is %q, want push", ask.ReplyDelivery)
	}

	if r := decodeBody(t, postJSON(t, s.srv.URL+"/inbox/"+itemID+"/reply", map[string]any{"surface": "ios", "text": "the second"})); r["action"] != "acked" {
		t.Fatalf("reply = %+v", r)
	}
	agent.waitFrame(func(f map[string]any) bool {
		text, _ := f["text"].(string)
		return strings.Contains(text, "[ack #"+cid+" ") && strings.HasSuffix(text, "the second")
	})
	got, _ := s.store.ListPeerMessages(context.Background(), state.PeerMessageFilter{PeerID: string(agent.id)})
	var reply *state.PeerMessage
	for i := range got {
		if got[i].Kind == state.MessageReply && got[i].CorrelationID == cid {
			reply = &got[i]
		}
	}
	if reply == nil || reply.Text != "the second" || reply.FromPeerID != string(s.human) {
		t.Fatalf("stored reply = %+v", reply)
	}
}

// in_reply_to is stored with the message and returned wherever it is read:
// an agent's message, the human's inbox item, and the ask the human opens by
// answering an item (which links back to that item on its own).
func TestInReplyToIsStoredAndReturned(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)
	ctx := context.Background()

	sent := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": string(beta.id), "text": "re that", "in_reply_to": "msg-0000beef"}))
	msg, err := s.store.PeerMessage(ctx, sent["message_id"].(string))
	if err != nil || msg == nil || msg.InReplyTo != "msg-0000beef" {
		t.Fatalf("agent message %+v %v", msg, err)
	}
	if view := s.h.messageView(msg, true); view.InReplyTo != "msg-0000beef" {
		t.Fatalf("message view %+v", view)
	}

	toHuman := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "done", "in_reply_to": "inb-12345678"}))
	itemID := toHuman["inbox_item_id"].(string)
	if item := decodeBody(t, httpGet(t, s.srv.URL+"/inbox/"+itemID)); item["in_reply_to"] != "inb-12345678" {
		t.Fatalf("inbox item %+v", item)
	}

	back := decodeBody(t, postJSON(t, s.srv.URL+"/inbox/"+itemID+"/reply", map[string]any{"surface": "ios", "text": "why?"}))
	if back["action"] != "replied" {
		t.Fatalf("reply = %+v", back)
	}
	if reply := mustMessage(t, s.store, back["message_id"].(string)); reply.InReplyTo != itemID || reply.CorrelationID != "" {
		t.Fatalf("the human's reply does not link back to the item: %+v", reply)
	}

	// A hand-off keeps the link: the copy the new holder answers carries it.
	asked := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": string(beta.id), "text": "take this", "in_reply_to": "msg-0000cafe"}))
	cid := asked["correlation_id"].(string)
	from := string(beta.id)
	if resp := postJSON(t, s.srv.URL+"/asks/"+cid+"/delegate", map[string]any{"to_peer": "prass", "from_peer": from}); resp.StatusCode != http.StatusOK {
		t.Fatalf("delegate: %d", resp.StatusCode)
	}
	items, _ := s.store.ListInbox(ctx, state.InboxFilter{})
	var handed *state.InboxItem
	for i := range items {
		if items[i].CorrelationID == cid && items[i].Kind == "ask" {
			handed = &items[i]
		}
	}
	if handed == nil || handed.InReplyTo != "msg-0000cafe" {
		t.Fatalf("delegated copy lost the link: %+v", handed)
	}

	for _, bad := range []string{"two words", strings.Repeat("x", 129)} {
		if resp := postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": string(beta.id), "text": "x", "in_reply_to": bad}); resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("notify in_reply_to %q: %d", bad[:8], resp.StatusCode)
		}
		if resp := postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(alpha.id), "to_peer": string(beta.id), "text": "x", "in_reply_to": bad}); resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("ask in_reply_to %q: %d", bad[:8], resp.StatusCode)
		}
	}
}

// answer_only acts only on an ask the human can answer: an open ask is acked,
// a notify or a closed ask is a 404 and nothing is sent.
func TestHumanInboxAnswerOnlyActsOnlyOnAnOpenAsk(t *testing.T) {
	s := newInboxStack(t)
	var refs atomic.Int64
	refs.Store(700)
	s.connect(t, map[string]any{"display_name": "telegram", "circle": "default", "backend": "claude-code",
		"role": "service", "path": "/telegram", "capabilities": []string{proto.CapInboxSurface}},
		func(map[string]any, int) map[string]any {
			ref := strconv.FormatInt(refs.Add(1), 10)
			return map[string]any{"status": "pushed", "surface_ref": ref, "surface_refs": []string{ref}}
		})
	agent := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	waitRef := func(ref string) {
		deadline := time.Now().Add(2 * time.Second)
		for {
			if found, _ := s.store.InboxItemBySurfaceRef(context.Background(), "telegram", ref); found != nil {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("nothing receipted as %s", ref)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	answer := func(ref, text string) *http.Response {
		return postJSON(t, s.srv.URL+"/inbox/reply", map[string]any{
			"surface": "telegram", "surface_ref": ref, "ref": "900", "text": text, "answer_only": true})
	}

	_ = decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": "fyi"}))
	waitRef("701")
	if resp := answer("701", "thanks"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("answer_only on a notify = %d, want 404", resp.StatusCode)
	}

	asked := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": "build it?"}))
	cid := asked["correlation_id"].(string)
	waitRef("702")
	replied := decodeBody(t, answer("702", "go"))
	if replied["action"] != "acked" || replied["correlation_id"] != cid {
		t.Fatalf("answer_only on an open ask = %+v", replied)
	}
	if resp := answer("702", "again"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("answer_only on a closed ask = %d, want 404", resp.StatusCode)
	}

	// A choice needs one of its options: text alone is refused.
	choice := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": "allow?",
		"question": map[string]any{"kind": "choice", "options": []any{map[string]any{"id": "yes", "title": "Yes"}}}}))
	waitRef("703")
	if resp := answer("703", "what's the status?"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("answer_only text on a choice = %d, want 404", resp.StatusCode)
	}
	if ask, _ := s.asks.Get(choice["correlation_id"].(string)); ask.Closed {
		t.Fatal("text closed a choice question")
	}

	// The asker's own progress note on its open ask points at that ask, so
	// text right under the note answers it (#734, Prass: one rule for every
	// surface).
	open := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": "ship it?"}))
	openCID := open["correlation_id"].(string)
	waitRef("704")
	_ = decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": "CI is running", "correlation_id": openCID}))
	waitRef("705")
	if got := decodeBody(t, answer("705", "go")); got["action"] != "acked" || got["correlation_id"] != openCID {
		t.Fatalf("answer_only under the asker's progress note = %+v, want it to answer the ask", got)
	}

	items, err := s.store.ListInbox(context.Background(), state.InboxFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.Direction == state.InboxOut {
			t.Fatalf("a refused answer_only sent something: %+v", item)
		}
	}
}

// needs_reply lists every ask that waits on the human, unpaged and read or
// not; an answered ask and a notify are left out.
func TestInboxNeedsReplyListsEveryOpenAsk(t *testing.T) {
	s := newInboxStack(t)
	agent := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	ask := func(text string) string {
		return decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": text}))["correlation_id"].(string)
	}
	oldest := ask("oldest, still open")
	answered := ask("answered")
	read := ask("read but open")
	_ = decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": "fyi"}))
	newest := ask("newest")

	decodeBody(t, postJSON(t, s.srv.URL+"/ack", map[string]any{"correlation_id": answered, "from_peer": "prass", "message": "done"}))
	items, err := s.store.ListInbox(context.Background(), state.InboxFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.CorrelationID == read {
			decodeBody(t, postJSON(t, s.srv.URL+"/inbox/"+item.ID+"/read", map[string]any{"surface": "web"}))
		}
	}

	body := decodeBody(t, httpGet(t, s.srv.URL+"/inbox?needs_reply=1"))
	var got []string
	for _, raw := range anyList(body["items"]) {
		item := raw.(map[string]any)
		if item["answerable"] != true {
			t.Fatalf("needs_reply listed an unanswerable item: %+v", item)
		}
		got = append(got, item["correlation_id"].(string))
	}
	if want := []string{newest, read, oldest}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("needs_reply = %v, want %v", got, want)
	}
	if _, ok := body["next_cursor"]; ok {
		t.Fatalf("needs_reply is unpaged: %+v", body)
	}
	for _, query := range []string{"needs_reply=1&limit=1", "needs_reply=1&unread=1", "needs_reply=1&surface=telegram", "needs_reply=1&cursor=x", "needs_reply=1&through_ref=5"} {
		if resp := httpGet(t, s.srv.URL+"/inbox?"+query); resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s = %d, want 400", query, resp.StatusCode)
		}
	}
}

// A message from the human records the surface it came from: the one the
// sender named (an ask's origin), else the alias it was sent as. Agents and
// the human addressed by name record none.
func TestHumanMessagesRecordTheirSurface(t *testing.T) {
	s := newInboxStack(t)
	messages := service.NewMessages(s.store)
	s.h.WithMessages(messages)
	s.mcpDel.WithMessages(messages)
	alpha := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	beta := s.connect(t, map[string]any{"display_name": "beta", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/beta"}, nil)
	ctx := context.Background()
	surfaceOf := func(id string) string {
		msg, err := s.store.PeerMessage(ctx, id)
		if err != nil || msg == nil {
			t.Fatalf("message %s: %+v %v", id, msg, err)
		}
		return msg.Surface
	}

	fromAgent := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": string(beta.id), "text": "hi"}))
	if got := surfaceOf(fromAgent["message_id"].(string)); got != "" {
		t.Fatalf("an agent's message has surface %q", got)
	}
	byName := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": "prass", "to_peer": string(beta.id), "text": "hi"}))
	if got := surfaceOf(byName["message_id"].(string)); got != "" {
		t.Fatalf("the human by name has surface %q", got)
	}
	// A surface's bridge peer is an alias of the human.
	s.connect(t, map[string]any{"display_name": "telegram", "circle": "default", "backend": "claude-code",
		"role": "service", "path": "/telegram", "capabilities": []string{proto.CapInboxSurface}}, nil)
	asTelegram := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": "telegram", "to_peer": string(beta.id), "text": "hi"}))
	if got := surfaceOf(asTelegram["message_id"].(string)); got != "telegram" {
		t.Fatalf("a notify sent through the telegram bridge has surface %q", got)
	}
	if view := s.h.messageView(mustMessage(t, s.store, asTelegram["message_id"].(string)), true); view.Surface != "telegram" {
		t.Fatalf("message view %+v", view)
	}

	toHuman := decodeBody(t, postJSON(t, s.srv.URL+"/notify", map[string]any{"from_peer": string(alpha.id), "to_peer": "prass", "text": "done"}))
	back := decodeBody(t, postJSON(t, s.srv.URL+"/inbox/"+toHuman["inbox_item_id"].(string)+"/reply", map[string]any{"surface": "ios", "text": "why?"}))
	if got := surfaceOf(back["message_id"].(string)); got != "ios" {
		t.Fatalf("the human's reply from the app has surface %q", got)
	}
}

func mustMessage(t *testing.T, store *state.Store, id string) *state.PeerMessage {
	t.Helper()
	msg, err := store.PeerMessage(context.Background(), id)
	if err != nil || msg == nil {
		t.Fatalf("message %s: %+v %v", id, msg, err)
	}
	return msg
}

// TestHumanInboxReplyRetryIsHandledOnce: a surface that retries the same
// human message (its first call timed out after the daemon acked) gets the
// first outcome back. Without it, the retry finds the ask closed and either
// 404s into a new message (answer_only) or opens a new ask (#725). Another
// message with the same text is still a new reply.
func TestHumanInboxReplyRetryIsHandledOnce(t *testing.T) {
	s := newInboxStack(t)
	s.connect(t, map[string]any{"display_name": "telegram", "circle": "default", "backend": "claude-code",
		"role": "service", "path": "/telegram", "capabilities": []string{proto.CapInboxSurface}},
		func(map[string]any, int) map[string]any {
			return map[string]any{"status": "pushed", "surface_ref": "500", "surface_refs": []string{"500"}}
		})
	agent := s.connect(t, map[string]any{"display_name": "alpha", "circle": "1", "backend": "claude-code", "role": "agent", "path": "/work/alpha"}, nil)
	asked := decodeBody(t, postJSON(t, s.srv.URL+"/ask", map[string]any{"from_peer": string(agent.id), "to_peer": "prass", "text": "merge #12?"}))
	cid := asked["correlation_id"].(string)
	s.waitStage(t, cid, "surface_pushed")

	reply := func(messageRef string, answerOnly bool) *http.Response {
		body := map[string]any{"surface": "telegram", "surface_ref": "500", "ref": messageRef, "message_ref": messageRef, "text": "yes"}
		if answerOnly {
			body["answer_only"] = true
		}
		return postJSON(t, s.srv.URL+"/inbox/reply", body)
	}
	first := decodeBody(t, reply("601", false))
	if first["action"] != "acked" || first["duplicate"] != nil {
		t.Fatalf("first reply = %+v", first)
	}
	for _, answerOnly := range []bool{false, true} {
		resp := reply("601", answerOnly)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("retry (answer_only=%v) status %d", answerOnly, resp.StatusCode)
		}
		again := decodeBody(t, resp)
		if again["action"] != "acked" || again["correlation_id"] != cid || again["duplicate"] != true {
			t.Fatalf("retry (answer_only=%v) = %+v, want the first outcome marked duplicate", answerOnly, again)
		}
	}
	// A new human message under the closed ask is a new reply: mail on its
	// thread (#994), and its retry is handled once as well.
	next := decodeBody(t, reply("602", false))
	if next["action"] != "replied" || next["duplicate"] != nil {
		t.Fatalf("a new message = %+v, want a reply", next)
	}
	if again := decodeBody(t, reply("602", false)); again["action"] != "replied" || again["message_id"] != next["message_id"] || again["duplicate"] != true {
		t.Fatalf("retry of a reply = %+v, want the first outcome marked duplicate", again)
	}
}
