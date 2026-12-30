package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/internal/statetest"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/relay"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// meshLink stands in for the relay between in-process test daemons: it runs
// the target's remote handler with the source named as the relay would.
type meshLink struct {
	mu      sync.Mutex
	self    string
	daemons map[string]*remoteDaemon
	extra   []string // machines listed online that never answer
	// lose, when it returns true for a path, drops the request before the
	// target runs it and reports an unknown outcome.
	lose func(path string) bool
	// refuse, when it returns a status for a path, answers with it as the
	// target refusing the request: a definite outcome.
	refuse func(path string) int
	// home is the owner's home machine as the relay would answer it
	// (rfcs/machines.md); "" is not known yet.
	home *string
	// served, when set, runs after the target answered a request and before
	// the source hears the answer: what the target does in that window
	// races the source's handling of the answer (#1150).
	served func(path string)
	// old lists the machines whose descriptor lacks remote_cancel and
	// remote_attachments: a daemon from before them (#1145, #1134).
	old map[string]bool
	// noReplyFiles lists the machines that take attachments but not a
	// reply's (#1134 without #1205).
	noReplyFiles map[string]bool
}

func (l *meshLink) from(self string) *meshLink {
	return &meshLink{self: self, daemons: l.daemons, extra: l.extra, lose: l.lose, refuse: l.refuse, home: l.home, old: l.old, noReplyFiles: l.noReplyFiles}
}

// Home is the relay client's answer to machine_hello.
func (l *meshLink) Home() (known, isHome bool, homeID string) {
	if l.home == nil || *l.home == "" {
		return false, false, ""
	}
	return true, *l.home == l.self, *l.home
}

func (l *meshLink) MachineRequest(ctx context.Context, machine, method, path string, body []byte) (int, []byte, error) {
	l.mu.Lock()
	target, lose, refuse := l.daemons[machine], l.lose, l.refuse
	l.mu.Unlock()
	if lose != nil && lose(path) {
		return 0, nil, errors.New("relay connection lost")
	}
	if refuse != nil {
		if status := refuse(path); status != 0 {
			return status, []byte(`{"detail":"refused"}`), nil
		}
	}
	if target == nil {
		return http.StatusNotFound, []byte(`{"detail":"machine offline"}`), nil
	}
	req := httptest.NewRequestWithContext(relay.WithRemoteMachine(ctx, l.self), method, path, bytes.NewReader(body))
	w := httptest.NewRecorder()
	target.h.RemoteHandler().ServeHTTP(w, req)
	if l.served != nil {
		l.served(path)
	}
	return w.Code, w.Body.Bytes(), nil
}

// MachineDescriptors describes every daemon on the mesh as the relay
// does: each takes /remote/cancel unless it is listed old.
func (l *meshLink) MachineDescriptors(context.Context) ([]map[string]any, string, string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var rows []map[string]any
	for id := range l.daemons {
		flags := map[string]any{"remote": true}
		if !l.old[id] {
			flags[RemoteCancelCapability] = true
			flags[RemoteAttachmentsCapability] = true
			if !l.noReplyFiles[id] {
				flags[RemoteReplyAttachmentsCapability] = true
			}
		}
		rows = append(rows, map[string]any{"id": id, "kind": "daemon", "capabilities": flags})
	}
	return rows, "", "", nil
}

func (l *meshLink) Machines(context.Context) ([]string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := append([]string{}, l.extra...)
	for id := range l.daemons {
		if id != l.self {
			out = append(out, id)
		}
	}
	return out, nil
}

type remoteDaemon struct {
	id    string
	db    string
	h     *Hub
	srv   *httptest.Server
	store *state.Store
	asks  *service.AskTracker
}

func newRemoteDaemon(t *testing.T, mesh *meshLink, id, dbPath string) *remoteDaemon {
	t.Helper()
	return startDaemon(t, mesh, id, dbPath, daemonStart{relay: true})
}

// daemonStart picks how a test daemon starts: restore puts back the asks the
// last run persisted and writes through from then on (as main does before
// anything else); relay joins the mesh (WithRemote), else the run is local.
type daemonStart struct{ restore, relay, inbox bool }

func startDaemon(t *testing.T, mesh *meshLink, id, dbPath string, start daemonStart) *remoteDaemon {
	t.Helper()
	ctx := context.Background()
	store := statetest.NewStore(t, dbPath)
	transport := service.NewWebSocketTransport()
	reg, err := peer.NewRegistry(ctx, store, deadLive{}, transport)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHubWithTransport(reg, transport, "")
	asks := service.NewAskTracker(0)
	// The production queue store, so a fallback queue would show up.
	delivery := service.NewPeerDelivery(reg, h.Router(), transport, asks, store)
	// Messages as main wires them: each delivered message has its msg- id.
	messages := service.NewMessages(store)
	delivery.WithMessages(messages)
	h.WithMessages(messages)
	if start.restore {
		if _, err := asks.Restore(ctx, store); err != nil {
			t.Fatal(err)
		}
	}
	h.WithReadDeps(asks, store).WithAskLifecycle(asks, delivery, reg).WithMessaging(delivery, store)
	if start.inbox {
		// The owner's human here, with an inbox, as main wires it.
		inbox := service.NewInbox(store, reg, transport, asks, config.HumanConfig{})
		asks.SetOnSettled(inbox.AskSettled)
		humanID, humanName, err := service.RegisterHumanPeer(ctx, reg, "prass", id)
		if err != nil {
			t.Fatal(err)
		}
		inbox.SetHuman(humanID, humanName)
		delivery.WithInbox(inbox)
		h.WithInbox(inbox)
		t.Cleanup(inbox.Close)
	}
	h.GuardRemoteCloses()
	if start.relay {
		if err := h.WithRemote(ctx, mesh.from(id), id); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	h.Routes(mux)
	d := &remoteDaemon{id: id, db: dbPath, h: h, srv: httptest.NewServer(mux), store: store, asks: asks}
	if start.relay {
		mesh.mu.Lock()
		mesh.daemons[id] = d
		mesh.mu.Unlock()
	}
	t.Cleanup(func() { d.close() })
	return d
}

func (d *remoteDaemon) close() {
	d.srv.Close()
	d.h.reg.Close()
	_ = d.store.Close()
}

func (d *remoteDaemon) post(t *testing.T, path string, body any) (int, map[string]any) {
	t.Helper()
	encoded, _ := json.Marshal(body)
	res, err := http.Post(d.srv.URL+path, "application/json", bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

type testAgent struct {
	id     proto.PeerID
	name   string // the display name the registry gave it
	conn   *websocket.Conn
	frames chan map[string]any
}

func (d *remoteDaemon) agent(t *testing.T, name, circle string, claim *proto.PeerID) *testAgent {
	t.Helper()
	return d.agentAs(t, name, circle, proto.RoleAgent, claim)
}

func (d *remoteDaemon) agentAs(t *testing.T, name, circle string, role proto.PeerRole, claim *proto.PeerID) *testAgent {
	t.Helper()
	ctx := context.Background()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(d.srv.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := wsjson.Write(ctx, conn, proto.ConnectFrame{Type: proto.FrameConnect, DisplayName: proto.DisplayName(name), Circle: circle, Backend: proto.AgentClaudeCode, Role: role, PeerID: claim, Path: strp("/work/" + name)}); err != nil {
		t.Fatal(err)
	}
	var connected proto.ConnectedFrame
	if err := wsjson.Read(ctx, conn, &connected); err != nil || connected.Type != proto.FrameConnected {
		t.Fatalf("connect %s: %v %+v", name, err, connected)
	}
	a := &testAgent{id: connected.SessionID, conn: conn, frames: make(chan map[string]any, 16)}
	go func() {
		for {
			var frame map[string]any
			if wsjson.Read(ctx, conn, &frame) != nil {
				return
			}
			switch frame["type"] {
			case "ping":
				_ = wsjson.Write(ctx, conn, map[string]any{"type": "pong"})
			default:
				// Acknowledge delivery like a hook would, then surface it.
				if id, ok := frame["delivery_id"].(string); ok && id != "" {
					_ = wsjson.Write(ctx, conn, map[string]any{"type": "delivery_ack", "delivery_id": id, "status": "delivered"})
				}
				a.frames <- frame
			}
		}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for !d.h.transport.IsConnected(a.id) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if p, ok := d.h.reg.GetPeer(a.id); ok {
		a.name = string(p.DisplayName)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return a
}

// next returns the next frame whose text contains want.
func (a *testAgent) next(t *testing.T, want string) map[string]any {
	t.Helper()
	timeout := time.After(3 * time.Second)
	for {
		select {
		case frame := <-a.frames:
			if strings.Contains(fmt.Sprint(frame["text"]), want) {
				return frame
			}
		case <-timeout:
			t.Fatalf("no frame containing %q", want)
		}
	}
}

func (a *testAgent) quiet(t *testing.T, within time.Duration) {
	t.Helper()
	select {
	case frame := <-a.frames:
		t.Fatalf("unexpected frame %v", frame)
	case <-time.After(within):
	}
}

func newMesh() *meshLink {
	return &meshLink{daemons: map[string]*remoteDaemon{}, home: new(string), old: map[string]bool{}, noReplyFiles: map[string]bool{}}
}

func twoMachines(t *testing.T) (*meshLink, *remoteDaemon, *remoteDaemon) {
	mesh := newMesh()
	dir := t.TempDir()
	return mesh, newRemoteDaemon(t, mesh, "alpha", filepath.Join(dir, "alpha.db")), newRemoteDaemon(t, mesh, "beta", filepath.Join(dir, "beta.db"))
}

func TestRemoteAskRoundTrip(t *testing.T) {
	mesh, alpha, beta := twoMachines(t)
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	carol := beta.agent(t, "carol", "proj", nil)

	status, sent := alpha.post(t, "/ask", map[string]any{"from_peer": string(asker.id), "to_peer": bob.name + "@beta", "text": "what is 6*7?"})
	if status != 200 || sent["error"] != nil {
		t.Fatalf("ask %d %v", status, sent)
	}
	cid := sent["correlation_id"].(string)
	frame := bob.next(t, "what is 6*7?")
	if frame["correlation_id"] != cid || frame["from_peer"] != asker.name+"@alpha" {
		t.Fatalf("bob got %v", frame)
	}

	// Only the recipient settles it, and the source's projection is not
	// settled locally.
	if status, _ := beta.post(t, "/ack", map[string]any{"correlation_id": cid, "message": "nope", "from_peer": string(carol.id)}); status != http.StatusForbidden {
		t.Fatalf("carol ack %d", status)
	}
	// (The asker's own ack withdraws it from a target that takes
	// /remote/cancel, #1145; this one does not.)
	mesh.mu.Lock()
	mesh.old["beta"] = true
	mesh.mu.Unlock()
	if status, _ := alpha.post(t, "/ack", map[string]any{"correlation_id": cid, "message": "nope", "from_peer": string(asker.id)}); status != http.StatusConflict {
		t.Fatalf("local ack of the projection %d", status)
	}

	if status, body := beta.post(t, "/ack", map[string]any{"correlation_id": cid, "message": "42", "from_peer": string(bob.id)}); status != 200 {
		t.Fatalf("bob ack %d %v", status, body)
	}
	reply := asker.next(t, "] 42")
	if !strings.Contains(fmt.Sprint(reply["text"]), "[ack #"+cid+" from @"+bob.name+"@beta]") {
		t.Fatalf("reply %v", reply)
	}
	// The frame arrives before the delivery ack completes the bookkeeping.
	eventually(t, func() bool {
		row, _ := alpha.store.GetOutbound(context.Background(), cid)
		ask, _ := alpha.asks.Get(cid)
		return row.State == state.RemoteSettled && row.Delivered && row.Reply != nil && *row.Reply == "42" && ask != nil && ask.Closed
	})
}

func TestRemoteCircleRules(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	asker := alpha.agent(t, "asker", "proj", nil)
	local := alpha.agent(t, "local", "3", nil)
	carol := beta.agent(t, "carol", "1", nil)
	dave := beta.agent(t, "dave", "other", nil)

	for _, to := range []string{carol.name + "@beta", dave.name + "@beta", "nobody@beta"} {
		if status, _ := alpha.post(t, "/ask", map[string]any{"from_peer": string(asker.id), "to_peer": to, "text": "hi"}); status != http.StatusNotFound {
			t.Fatalf("%s: %d", to, status)
		}
	}
	erin := beta.agent(t, "erin", "3", nil)
	if status, _ := alpha.post(t, "/ask", map[string]any{"from_peer": string(local.id), "to_peer": erin.name + "@beta", "text": "hi"}); status != http.StatusForbidden {
		t.Fatalf("local circle crossed: %d", status)
	}
}

// A lost settlement push is recovered by wait_on_ack reading the target.
func TestRemoteWaitRecoversALostPush(t *testing.T) {
	mesh, alpha, beta := twoMachines(t)
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	mesh.mu.Lock()
	mesh.lose = func(path string) bool { return path == "/remote/settled" }
	mesh.mu.Unlock()
	alpha.h.remote.link.(*meshLink).lose = mesh.lose
	beta.h.remote.link.(*meshLink).lose = mesh.lose

	_, sent := alpha.post(t, "/ask", map[string]any{"from_peer": string(asker.id), "to_peer": bob.name + "@beta", "text": "q"})
	cid := sent["correlation_id"].(string)
	bob.next(t, "q")
	if _, wait := alpha.post(t, "/asks/"+cid+"/wait", map[string]any{"peer_id": string(asker.id), "timeout_seconds": 0.2}); wait["status"] != "pending" {
		t.Fatalf("wait before ack %v", wait)
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		beta.post(t, "/ack", map[string]any{"correlation_id": cid, "message": "late", "from_peer": string(bob.id)})
	}()
	_, wait := alpha.post(t, "/asks/"+cid+"/wait", map[string]any{"peer_id": string(asker.id), "timeout_seconds": 5})
	if wait["status"] != "resolved" || wait["reply"] != "late" || wait["responder"] != bob.name+"@beta" {
		t.Fatalf("wait %v", wait)
	}
	asker.quiet(t, 200*time.Millisecond) // the waiter took the reply; nothing is pushed
	// A lost wait response loses nothing: waiting again answers from the row.
	if _, again := alpha.post(t, "/asks/"+cid+"/wait", map[string]any{"peer_id": string(asker.id), "timeout_seconds": 0}); again["reply"] != "late" {
		t.Fatalf("second wait %v", again)
	}
}

func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestAmbiguousSendIsOnlyATimeoutOrCancel(t *testing.T) {
	for err, want := range map[error]bool{
		context.DeadlineExceeded:                                              true,
		fmt.Errorf("ack: %w", context.Canceled):                               true,
		service.ErrNotConnected:                                               false,
		fmt.Errorf("%w: write: broken pipe", service.ErrTransportUnavailable): true,
		fmt.Errorf("%w: repow-x", service.ErrNotConnected):                    false,
		errors.New("Unknown peer: x"):                                         false,
		&service.DeliveryInjectionError{Status: "rejected"}:                   false,
		// Written, then its socket ended with no receipt: it may have landed.
		fmt.Errorf("%w: %w: repow-x", service.ErrNotConnected, service.ErrReceiptLost): true,
	} {
		if ambiguousSend(err) != want {
			t.Errorf("ambiguousSend(%v) = %v", err, !want)
		}
	}
}

// A create whose outcome is unknown stays uncertain; the next check fences
// it on the target, and the late create then dispatches nothing.
func TestRemoteUncertainCreateIsFencedNotReplayed(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	var lost []byte
	alpha.h.remote.link.(*meshLink).lose = func(path string) bool { return path == "/remote/ask" }

	status, sent := alpha.post(t, "/ask", map[string]any{"from_peer": string(asker.id), "to_peer": bob.name + "@beta", "text": "maybe"})
	if status != 200 || sent["error"] == nil || !strings.Contains(sent["error"].(string), "uncertain") {
		t.Fatalf("uncertain ask %d %v", status, sent)
	}
	cid := sent["correlation_id"].(string)
	row, _ := alpha.store.GetOutbound(context.Background(), cid)
	if row.State != state.RemoteUncertain {
		t.Fatalf("row %+v", row)
	}
	lost, _ = json.Marshal(remoteCreateRequest{ID: cid, From: row.From, ToPeer: row.ToPeerID, Text: row.Text, ExpectedEpoch: row.StoreEpoch})

	// The asker's Stop hook lists its asks; that request reconciles.
	if res := httpGet(t, alpha.srv.URL+"/asks/pending?peer_id="+string(asker.id)); res.StatusCode != 200 {
		t.Fatalf("pending %d", res.StatusCode)
	} else {
		res.Body.Close()
	}
	asker.next(t, "not_delivered")
	eventually(t, func() bool {
		row, _ = alpha.store.GetOutbound(context.Background(), cid)
		return row.CloseReason == "not_delivered" && row.Delivered
	})

	// The lost create arrives late: it finds the fence.
	req := httptest.NewRequestWithContext(relay.WithRemoteMachine(context.Background(), "alpha"), http.MethodPost, "/remote/ask", bytes.NewReader(lost))
	w := httptest.NewRecorder()
	beta.h.RemoteHandler().ServeHTTP(w, req)
	var receipt remoteReceipt
	_ = json.Unmarshal(w.Body.Bytes(), &receipt)
	if receipt.State != state.RemoteSettled || receipt.CloseReason != "not_delivered" {
		t.Fatalf("late create %d %s", w.Code, w.Body.String())
	}
	bob.quiet(t, 200*time.Millisecond)
}

// The target restarts with the ask open: the ask comes back with its age,
// and the recipient's ack still settles it on the source.
func TestRemoteTargetRestartKeepsTheAsk(t *testing.T) {
	mesh, alpha, beta := twoMachines(t)
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	_, sent := alpha.post(t, "/ask", map[string]any{"from_peer": string(asker.id), "to_peer": bob.name + "@beta", "text": "survive"})
	cid := sent["correlation_id"].(string)
	bob.next(t, "survive")
	before, _ := beta.asks.Get(cid)

	dbPath := beta.db
	_ = bob.conn.CloseNow()
	beta.close()
	beta = newRemoteDaemon(t, mesh, "beta", dbPath)
	after, ok := beta.asks.Get(cid)
	if !ok || after.Closed || !after.CreatedAt.Equal(before.CreatedAt.Truncate(time.Second)) {
		t.Fatalf("rehydrated %+v (was %v)", after, before.CreatedAt)
	}
	bob = beta.agent(t, "bob", "proj", &bob.id)
	if status, body := beta.post(t, "/ack", map[string]any{"correlation_id": cid, "message": "back", "from_peer": string(bob.id)}); status != 200 {
		t.Fatalf("ack after restart %d %v", status, body)
	}
	asker.next(t, "] back")
}

// TestRemoteAskAnsweredWithTheRelayOffStaysAnswered: a remote-origin ask
// restored on a run with the relay off and answered there is settled in
// remote_inbound, so the next relay-on start does not bring it back open
// (#729).
func TestRemoteAskAnsweredWithTheRelayOffStaysAnswered(t *testing.T) {
	mesh := newMesh()
	dir := t.TempDir()
	alpha := newRemoteDaemon(t, mesh, "alpha", filepath.Join(dir, "alpha.db"))
	betaDB := filepath.Join(dir, "beta.db")
	beta := startDaemon(t, mesh, "beta", betaDB, daemonStart{restore: true, relay: true})
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	_, sent := alpha.post(t, "/ask", map[string]any{"from_peer": string(asker.id), "to_peer": bob.name + "@beta", "text": "offline answer"})
	cid := sent["correlation_id"].(string)
	bob.next(t, "offline answer")

	restart := func(start daemonStart) {
		_ = bob.conn.CloseNow()
		if err := beta.asks.Flush(context.Background()); err != nil {
			t.Fatal(err)
		}
		beta.close()
		mesh.mu.Lock()
		delete(mesh.daemons, "beta")
		mesh.mu.Unlock()
		beta = startDaemon(t, mesh, "beta", betaDB, start)
	}
	restart(daemonStart{restore: true})
	if ask, ok := beta.asks.Get(cid); !ok || ask.Closed {
		t.Fatalf("relay off: the remote-origin ask was not restored: %+v", ask)
	}
	bob = beta.agent(t, "bob", "proj", &bob.id)
	if status, body := beta.post(t, "/ack", map[string]any{"correlation_id": cid, "message": "done offline", "from_peer": string(bob.id)}); status != 200 {
		t.Fatalf("ack with the relay off %d %v", status, body)
	}
	open, err := beta.store.InboundInStates(context.Background(), state.RemoteDispatching, state.RemoteOpen)
	if err != nil || len(open) != 0 {
		t.Fatalf("remote_inbound still open after the answer: %+v %v", open, err)
	}

	restart(daemonStart{restore: true, relay: true})
	if ask, ok := beta.asks.Get(cid); ok && !ask.Closed {
		t.Fatalf("the answered ask came back open on the relay-on start: %+v", ask)
	}
}

func TestRemoteDiscoveryNotifyAndBroadcast(t *testing.T) {
	mesh, alpha, beta := twoMachines(t)
	mesh.extra = []string{"gamma"}
	alpha.h.remote.link.(*meshLink).extra = mesh.extra
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	beta.agent(t, "carol", "1", nil)

	body := mcpText(t, textResult(alpha.h.mcpListPeersText(context.Background(), mcpPeersArgs{}, string(asker.id))))
	if !strings.Contains(body, bob.name+"@beta") || strings.Contains(body, "carol") || !strings.Contains(body, "# partial: gamma") {
		t.Fatalf("listing:\n%s", body)
	}

	id, delivery, err := alpha.h.remoteNotify(context.Background(), string(asker.id), bob.name, "beta", "fyi", nil)
	if err != nil || delivery != "delivered" {
		t.Fatalf("notify %s %s %v", id, delivery, err)
	}
	bob.next(t, "fyi")

	broadcast := func(text string) (string, error) {
		result, err := alpha.h.sendMail(context.Background(), alpha.h.ask.delivery, SendRequest{FromPeer: string(asker.id), To: "*", Message: text})
		return sendToolResult(result), err
	}
	if text, err := broadcast("all hands"); err != nil || !strings.Contains(text, "remote_sent=1") || !strings.Contains(text, "partial=gamma") {
		t.Fatalf("broadcast %v %v", text, err)
	}
	bob.next(t, "all hands")

	// A busy peer is held for its next turn: queued, not failed.
	_ = beta.h.reg.UpdateStatus(context.Background(), bob.id, proto.StatusBusy)
	if text, err := broadcast("busy hands"); err != nil || !strings.Contains(text, "remote_queued=1 remote_failed=0") || !strings.Contains(text, "queued_targets="+bob.name+"@beta") {
		t.Fatalf("busy broadcast %q %v", text, err)
	}
}

func TestRemoteCreateIsIdempotentAndEpochBound(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	_ = alpha
	bob := beta.agent(t, "bob", "proj", nil)
	from := state.RemotePrincipal{PeerID: "repow-x", DisplayName: "asker", Circle: "proj"}
	call := func(body remoteCreateRequest) (int, remoteReceipt) {
		encoded, _ := json.Marshal(body)
		req := httptest.NewRequestWithContext(relay.WithRemoteMachine(context.Background(), "alpha"), http.MethodPost, "/remote/notify", bytes.NewReader(encoded))
		w := httptest.NewRecorder()
		beta.h.RemoteHandler().ServeHTTP(w, req)
		var receipt remoteReceipt
		_ = json.Unmarshal(w.Body.Bytes(), &receipt)
		return w.Code, receipt
	}
	id := newRemoteID("notif")
	body := remoteCreateRequest{ID: id, From: from, ToPeer: string(bob.id), Text: "once", ExpectedEpoch: beta.h.remote.epoch}
	if status, receipt := call(body); status != 200 || receipt.State != state.RemoteDelivered {
		t.Fatalf("first %d %+v", status, receipt)
	}
	bob.next(t, "once")
	if status, receipt := call(body); status != 200 || receipt.State != state.RemoteDelivered {
		t.Fatalf("retry %d %+v", status, receipt)
	}
	bob.quiet(t, 200*time.Millisecond)

	body.ID, body.ExpectedEpoch = newRemoteID("notif"), "other-epoch"
	if status, _ := call(body); status != http.StatusConflict {
		t.Fatalf("epoch mismatch %d", status)
	}
	body.ID, body.ExpectedEpoch = fmt.Sprintf("notif-%d-%032x", time.Now().Add(-7*24*time.Hour).Unix(), 1), beta.h.remote.epoch
	if status, _ := call(body); status != http.StatusBadRequest {
		t.Fatalf("stale id %d", status)
	}
	// The handler is only for the relay: no remote machine, no service.
	encoded, _ := json.Marshal(body)
	w := httptest.NewRecorder()
	beta.h.RemoteHandler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/remote/notify", bytes.NewReader(encoded)))
	if w.Code != http.StatusForbidden {
		t.Fatalf("direct call %d", w.Code)
	}
}

// A notify caught mid-dispatch by a restart is never dispatched again.
func TestRemoteRestartSettlesADispatchingNotifyUncertain(t *testing.T) {
	mesh, _, beta := twoMachines(t)
	id := newRemoteID("notif")
	_, _, err := beta.store.CreateInbound(context.Background(), state.RemoteInbound{ID: id, Kind: "notify", FromMachine: "alpha", From: state.RemotePrincipal{PeerID: "p", DisplayName: "asker", Circle: "proj"}, ToPeerID: "t", Text: "x", CreatedAt: time.Now().Unix()})
	if err != nil {
		t.Fatal(err)
	}
	dbPath := beta.db
	beta.close()
	beta = newRemoteDaemon(t, mesh, "beta", dbPath)
	got, _ := beta.store.GetInbound(context.Background(), id)
	if got.State != state.RemoteSettled || got.CloseReason != "uncertain" {
		t.Fatalf("after restart %+v", got)
	}
}

// A replaced target database, or a result past retention, reads as lost,
// never as not delivered.
func TestRemoteLostResultsAreNotNonDelivery(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	from := state.RemotePrincipal{PeerID: string(asker.id), DisplayName: asker.name, Circle: "proj"}
	ctx := context.Background()
	for name, row := range map[string]state.RemoteOutbound{
		"replaced": {ID: newRemoteID("ask"), StoreEpoch: "an-older-database"},
		"expired":  {ID: fmt.Sprintf("ask-%d-%032x", time.Now().Add(-6*24*time.Hour-time.Hour).Unix(), 7), StoreEpoch: beta.h.remote.epoch},
	} {
		row.Machine, row.ToPeerID, row.ToName, row.From, row.Text, row.CreatedAt = "beta", string(bob.id), bob.name+"@beta", from, "q", time.Now().Unix()
		if err := alpha.store.InsertOutbound(ctx, row); err != nil {
			t.Fatal(err)
		}
		alpha.h.readOutbound(ctx, row, 0, false)
		got, _ := alpha.store.GetOutbound(ctx, row.ID)
		if got.CloseReason != "result_lost" {
			t.Fatalf("%s: %+v", name, got)
		}
	}
}

// A settlement pushed while the asker waits goes to the waiter only.
func TestRemoteWaitTakesTheReplyWithoutAPush(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	_, sent := alpha.post(t, "/ask", map[string]any{"from_peer": string(asker.id), "to_peer": bob.name + "@beta", "text": "q"})
	cid := sent["correlation_id"].(string)
	bob.next(t, "q")
	waited := make(chan map[string]any, 1)
	go func() {
		_, wait := alpha.post(t, "/asks/"+cid+"/wait", map[string]any{"peer_id": string(asker.id), "timeout_seconds": 5})
		waited <- wait
	}()
	// The ack must land while the asker waits: wait for the waiter, not a
	// fixed sleep (a busy -race runner can take longer than any sleep).
	deadline := time.Now().Add(3 * time.Second)
	for {
		if alpha.h.remote.waited(cid) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the wait never registered")
		}
		time.Sleep(5 * time.Millisecond)
	}
	beta.post(t, "/ack", map[string]any{"correlation_id": cid, "message": "pushed", "from_peer": string(bob.id)})
	if wait := <-waited; wait["reply"] != "pushed" {
		t.Fatalf("wait %v", wait)
	}
	asker.quiet(t, 300*time.Millisecond)

	// A reconcile that read the row as undelivered before the wait took the
	// reply, and delivers it after the wait ended, owes no push (the CI
	// flake after #775).
	stale, err := alpha.store.GetOutbound(context.Background(), cid)
	if err != nil || !stale.Delivered {
		t.Fatalf("after the wait %+v %v", stale, err)
	}
	stale.Delivered = false
	alpha.h.deliverOutbound(context.Background(), stale)
	asker.quiet(t, 300*time.Millisecond)
}

// A remote notify is dispatched at most once. A busy recipient is reported
// queued, not delivered; one with no live connection, which nothing reached,
// is queued as a local notify is and lands once when it is back. Only a send
// that may have left is never queued again.
func TestRemoteNotifyQueuesOnlyWhatNothingReached(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	ctx := context.Background()

	_ = beta.h.reg.UpdateStatus(ctx, bob.id, proto.StatusBusy)
	if _, outcome, err := alpha.h.remoteNotify(ctx, string(asker.id), bob.name, "beta", "later", nil); err != nil || outcome != "queued" {
		t.Fatalf("busy notify %q %v", outcome, err)
	}

	target, _ := beta.h.reg.GetPeer(bob.id)
	_ = bob.conn.CloseNow()
	eventually(t, func() bool { return !beta.h.transport.IsConnected(bob.id) })
	queuedBefore, _ := beta.store.ListDeliveries(ctx, string(bob.id), 100, time.Time{})
	record, _, _ := beta.store.CreateInbound(ctx, state.RemoteInbound{ID: newRemoteID("notif"), Kind: "notify", FromMachine: "alpha", From: state.RemotePrincipal{PeerID: string(asker.id), DisplayName: asker.name, Circle: "proj"}, ToPeerID: string(bob.id), Text: "gone", CreatedAt: time.Now().Unix()})
	target.Status = proto.StatusOnline // as it was when the create was admitted
	got, _, err := beta.h.dispatchRemote(ctx, record, target, "", "", nil)
	if err != nil || got.CloseReason != "queued" {
		t.Fatalf("dispatch to a dropped socket %+v %v, want queued", got, err)
	}
	if queued, _ := beta.store.ListDeliveries(ctx, string(bob.id), 100, time.Time{}); len(queued) != len(queuedBefore)+1 {
		t.Fatalf("queued %d -> %d, want one more", len(queuedBefore), len(queued))
	}
	back := beta.agent(t, "bob", "proj", &bob.id)
	back.next(t, "gone")
	back.quiet(t, 300*time.Millisecond)
}

// HTTP /notify and /broadcast, which OpenCode and Pi agents use, cross
// machines exactly as the MCP tools do.
func TestRemoteHTTPNotifyAndBroadcast(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)

	status, out := alpha.post(t, "/notify", map[string]any{"from_peer": string(asker.id), "to_peer": bob.name + "@beta", "text": "over http"})
	if status != http.StatusOK || out["delivery_state"] != "delivered" || out["delivered"] != true {
		t.Fatalf("notify %d %v", status, out)
	}
	bob.next(t, "over http")
	res := httpGet(t, alpha.srv.URL+"/traces/"+out["delivery_id"].(string))
	trace, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(string(trace), "remote_delivered") {
		t.Fatalf("trace %d %s", res.StatusCode, trace)
	}
	if _, err := alpha.h.sendMail(context.Background(), alpha.h.ask.delivery, SendRequest{FromPeer: string(asker.id), To: bob.name + "@beta", Message: "f", Attachments: []map[string]any{{"name": "a"}}}); err == nil || !strings.Contains(err.Error(), "attachment a is not in this machine's attachment store") {
		t.Fatalf("MCP attachment error %v", err)
	}

	status, out = alpha.post(t, "/notify", map[string]any{"from_peer": string(asker.id), "to_peer": "nobody@beta", "text": "lost"})
	if status != http.StatusNotFound {
		t.Fatalf("unknown remote peer %d %v", status, out)
	}

	status, out = alpha.post(t, "/notify", map[string]any{"from_peer": string(asker.id), "to_peer": bob.name + "@beta", "text": "file", "attachments": []map[string]any{{"name": "a.txt"}}})
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("attachment across machines %d %v", status, out)
	}

	status, out = alpha.post(t, "/broadcast", map[string]any{"from_peer": string(asker.id), "text": "http hands"})
	if sent, _ := out["remote_sent"].([]any); status != http.StatusOK || len(sent) != 1 || sent[0] != bob.name+"@beta" {
		t.Fatalf("broadcast %d %v", status, out)
	}
	bob.next(t, "http hands")
}

// #690 across machines: a pull asker that stopped waiting reads the reply on
// its own machine; the target machine keeps no copy for a peer it cannot serve.
func TestRemotePullReplyIsRecordedForTheAskerOnItsMachine(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	alpha.h.WithMessages(service.NewMessages(alpha.store))
	beta.h.WithMessages(service.NewMessages(beta.store))
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	_, sent := alpha.post(t, "/ask", map[string]any{"from_peer": string(asker.id), "to_peer": bob.name + "@beta", "text": "q", "reply_delivery": "pull"})
	cid := sent["correlation_id"].(string)
	bob.next(t, "q")
	long := strings.Repeat("word ", 200) + "END"
	beta.post(t, "/ack", map[string]any{"correlation_id": cid, "message": long, "from_peer": string(bob.id)})

	ctx := context.Background()
	replyFor := func(store *state.Store, peerID string) *state.PeerMessage {
		msgs, _ := store.ListPeerMessages(ctx, state.PeerMessageFilter{PeerID: peerID})
		for i := range msgs {
			if msgs[i].Kind == state.MessageReply && msgs[i].CorrelationID == cid {
				return &msgs[i]
			}
		}
		return nil
	}
	eventually(t, func() bool { return replyFor(alpha.store, string(asker.id)) != nil })
	if got := replyFor(alpha.store, string(asker.id)); !strings.HasSuffix(got.Text, "END") || got.ReadAt != "" || got.FromPeerID != string(proto.RemotePeerID("beta", string(bob.id))) {
		t.Fatalf("asker's reply %+v", got)
	}
	if got := replyFor(beta.store, string(proto.RemotePeerID("alpha", string(asker.id)))); got != nil {
		t.Fatalf("target kept a copy for the remote asker: %+v", got)
	}
	asker.quiet(t, 300*time.Millisecond)
}

// A cross-machine wait that timed out leaves the ask in its own delivery: the
// reply that settles later is pushed to the asker, not kept for a waiter that
// is gone (#719). Nothing about the wait is stored on the row.
func TestRemoteReplyAfterAWaitTimedOutIsPushed(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	_, sent := alpha.post(t, "/ask", map[string]any{"from_peer": string(asker.id), "to_peer": bob.name + "@beta", "text": "q"})
	cid := sent["correlation_id"].(string)
	bob.next(t, "q")
	if code, waited := alpha.post(t, "/asks/"+cid+"/wait", map[string]any{"peer_id": string(asker.id), "timeout_seconds": 0.2}); code != 200 || waited["status"] != "pending" {
		t.Fatalf("wait = %d %+v", code, waited)
	}
	if row, err := alpha.store.GetOutbound(context.Background(), cid); err != nil || row.ReplyDelivery != "push" {
		t.Fatalf("row after the wait = %+v %v", row, err)
	}
	beta.post(t, "/ack", map[string]any{"correlation_id": cid, "message": "later answer", "from_peer": string(bob.id)})
	asker.next(t, "later answer")
}

// send with expect_reply to another machine says when the create's outcome
// is unknown, as the ask tool did: the thread is live, and reading it as
// delivered would invite a resend.
func TestSendReportsAnUncertainCrossMachineAsk(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	alpha.h.remote.link.(*meshLink).lose = func(path string) bool { return path == "/remote/ask" }

	sent, err := alpha.h.sendMail(context.Background(), alpha.h.ask.delivery, SendRequest{FromPeer: string(asker.id), To: bob.name + "@beta", Message: "maybe", ExpectReply: true})
	if err != nil || len(sent.Recipients) != 1 || sent.ThreadID == "" {
		t.Fatalf("send = %+v %v", sent, err)
	}
	got := sent.Recipients[0]
	if text := sendToolResult(sent); got.State != "uncertain" || !strings.Contains(got.Note, "uncertain") || !strings.HasPrefix(text, sent.ThreadID+" to @") || !strings.Contains(text, " uncertain: ") || !strings.Contains(text, "do not resend") || strings.Contains(text, "wait_on_ack") {
		t.Fatalf("send result %+v\n%s", got, text)
	}
}

// A message header names its sender "@name@machine", and agents copy that
// form as the target, so it reaches the same peer as name@machine (#1465).
func TestALeadingAtNamesTheSameRemotePeer(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)

	for _, to := range []string{bob.name + "@beta", "@" + bob.name + "@beta"} {
		result, err := alpha.h.sendMail(context.Background(), alpha.h.ask.delivery, SendRequest{FromPeer: string(asker.id), To: to, Message: "notify " + to})
		if err != nil || !strings.Contains(sendToolResult(result), "delivered") {
			t.Fatalf("notify to %q: %v %v", to, sendToolResult(result), err)
		}
		bob.next(t, "notify "+to)
	}
	status, sent := alpha.post(t, "/ask", map[string]any{"from_peer": string(asker.id), "to_peer": "@" + bob.name + "@beta", "text": "ask by header form"})
	if status != 200 || sent["error"] != nil {
		t.Fatalf("ask %d %v", status, sent)
	}
	if frame := bob.next(t, "ask by header form"); frame["correlation_id"] != sent["correlation_id"] {
		t.Fatalf("bob got %v", frame)
	}
	result, err := beta.h.sendMail(context.Background(), beta.h.ask.delivery, SendRequest{FromPeer: string(bob.id), To: "@" + asker.name + "@alpha", Message: "back by header form"})
	if err != nil || !strings.Contains(sendToolResult(result), "delivered") {
		t.Fatalf("notify back: %v %v", sendToolResult(result), err)
	}
	asker.next(t, "back by header form")

	// The same form names a peer on this machine, bare or with its own
	// machine.
	carol := alpha.agent(t, "carol", "proj", nil)
	for _, to := range []string{"@" + carol.name, "@" + carol.name + "@alpha"} {
		result, err := alpha.h.sendMail(context.Background(), alpha.h.ask.delivery, SendRequest{FromPeer: string(asker.id), To: to, Message: "local notify " + to})
		if err != nil || !strings.Contains(sendToolResult(result), "delivered") {
			t.Fatalf("local notify to %q: %v %v", to, sendToolResult(result), err)
		}
		carol.next(t, "local notify "+to)
		status, sent := alpha.post(t, "/ask", map[string]any{"from_peer": string(asker.id), "to_peer": to, "text": "local ask " + to})
		if status != 200 || sent["error"] != nil {
			t.Fatalf("local ask to %q: %d %v", to, status, sent)
		}
		if frame := carol.next(t, "local ask "+to); frame["correlation_id"] != sent["correlation_id"] {
			t.Fatalf("carol got %v", frame)
		}
	}
	// Every form in one send names one recipient: one copy.
	result, err = alpha.h.sendMail(context.Background(), alpha.h.ask.delivery, SendRequest{FromPeer: string(asker.id), To: []any{carol.name, "@" + carol.name, "@@" + carol.name}, Cc: []string{"@" + carol.name, "@@" + carol.name}, Message: "once"})
	if err != nil || len(result.Recipients) != 1 {
		t.Fatalf("every form: %+v %v", result, err)
	}
	carol.next(t, "once")
	carol.quiet(t, 200*time.Millisecond)

	// A doubled machine is malformed, not a second name for carol: she gets
	// one copy, and it fails on its own.
	result, err = alpha.h.sendMail(context.Background(), alpha.h.ask.delivery, SendRequest{FromPeer: string(asker.id), To: []any{carol.name, carol.name + "@alpha@alpha"}, Message: "doubled"})
	if err != nil {
		t.Fatalf("doubled: %v", err)
	}
	carol.next(t, "doubled")
	carol.quiet(t, 200*time.Millisecond)
	failed := 0
	for _, r := range result.Recipients {
		if r.Error != "" {
			failed++
		}
	}
	if len(result.Recipients) != 2 || failed != 1 {
		t.Fatalf("doubled: %+v", result)
	}

	// An "@" before what is not a name keeps it from being one: no one,
	// everyone and a circle stay unknown peers.
	for _, to := range []string{"@", "@*", "@*@alpha", "*@alpha", "@alpha", "@circle:proj", bob.name + "@beta@alpha", "@" + bob.name + "@beta@alpha"} {
		if _, err := alpha.h.sendMail(context.Background(), alpha.h.ask.delivery, SendRequest{FromPeer: string(asker.id), To: to, Message: "not a name " + to}); err == nil || !strings.Contains(err.Error(), "Unknown peer") {
			t.Fatalf("send to %q: %v", to, err)
		}
	}
	carol.quiet(t, 200*time.Millisecond)
	bob.quiet(t, 200*time.Millisecond) // a machine before this one's never sends there
}

// A cross-machine asker hears its ask's undelivered warning: the target's
// wait tells it once in its read receipt, and the source's wait returns it,
// pending; a later wait waits as usual (Codex review of #1502).
func TestRemoteWaitHearsAnUndeliveredWarning(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	_, sent := alpha.post(t, "/ask", map[string]any{"from_peer": string(asker.id), "to_peer": bob.name + "@beta", "text": "q"})
	cid := sent["correlation_id"].(string)
	bob.next(t, "q")
	// Beta's copy for bob never reached him.
	beta.h.ask.asks.SetUndelivered(service.Undelivered{Lost: func(_ context.Context, asks []*service.Ask) (map[string]string, error) {
		out := map[string]string{}
		for _, a := range asks {
			out[a.CorrelationID] = state.QueueLost
		}
		return out, nil
	}})
	start := time.Now()
	_, wait := alpha.post(t, "/asks/"+cid+"/wait", map[string]any{"peer_id": string(asker.id), "timeout_seconds": 5})
	msg, _ := wait["message"].(string)
	if wait["status"] != "pending" || wait["undelivered"] != state.QueueLost || !strings.Contains(msg, "Not delivered") || time.Since(start) > 4*time.Second {
		t.Fatalf("wait = %v after %v, want pending with the lost warning, early", wait, time.Since(start))
	}
	start = time.Now()
	_, again := alpha.post(t, "/asks/"+cid+"/wait", map[string]any{"peer_id": string(asker.id), "timeout_seconds": 1})
	if again["status"] != "pending" || again["undelivered"] != state.QueueLost || time.Since(start) < 900*time.Millisecond {
		t.Fatalf("a later wait = %v after %v, want a full wait still showing the warning", again, time.Since(start))
	}
}

// A look (timeout 0) at a cross-machine ask reads the target once, so it
// shows the target's warning now, not only after a waiting read (#1516).
func TestARemoteLookShowsTheTargetsWarning(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	asker := alpha.agent(t, "asker", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	_, sent := alpha.post(t, "/ask", map[string]any{"from_peer": string(asker.id), "to_peer": bob.name + "@beta", "text": "q"})
	cid := sent["correlation_id"].(string)
	bob.next(t, "q")
	beta.h.ask.asks.SetUndelivered(service.Undelivered{Lost: func(_ context.Context, asks []*service.Ask) (map[string]string, error) {
		out := map[string]string{}
		for _, a := range asks {
			out[a.CorrelationID] = state.QueueLost
		}
		return out, nil
	}})
	_, look := alpha.post(t, "/asks/"+cid+"/wait", map[string]any{"peer_id": string(asker.id), "timeout_seconds": 0})
	if look["status"] != "pending" || look["undelivered"] != state.QueueLost {
		t.Fatalf("look = %v, want pending with the target's lost warning", look)
	}
}

// An ask delegated to another machine shows the warning its holder there
// earns: the reconciliation read of the carrier row carries the target's
// state back onto the original ask, while it still points at that row
// (Codex review of #1502).
func TestADelegatedAskShowsItsRemoteHoldersWarning(t *testing.T) {
	_, alpha, beta := twoMachines(t)
	carol := alpha.agent(t, "carol", "proj", nil)
	dave := alpha.agent(t, "dave", "proj", nil)
	bob := beta.agent(t, "bob", "proj", nil)
	_, asked := alpha.post(t, "/ask", map[string]any{"from_peer": string(carol.id), "to_peer": dave.name, "text": "which port?"})
	cid := asked["correlation_id"].(string)
	dave.next(t, "which port?")
	if code, out := alpha.post(t, "/forward", map[string]any{"from_peer": string(dave.id), "message_id": cid, "to": bob.name + "@beta"}); code != 200 || out["outcome"] != "delegated" {
		t.Fatalf("forward = %d %+v", code, out)
	}
	frame := bob.next(t, "which port?")
	carrier, _ := frame["correlation_id"].(string)
	beta.h.ask.asks.SetUndelivered(service.Undelivered{Lost: func(_ context.Context, asks []*service.Ask) (map[string]string, error) {
		out := map[string]string{}
		for _, a := range asks {
			out[a.CorrelationID] = state.QueueLost
		}
		return out, nil
	}})
	ctx := context.Background()
	row, err := alpha.store.GetOutbound(ctx, carrier)
	if err != nil {
		t.Fatal(err)
	}
	alpha.h.readOutbound(ctx, row, 0, true)
	if got := alpha.h.ask.asks.UndeliveredReason(cid); got != state.QueueLost {
		t.Fatalf("carol's ask shows %q, want its holder's loss there", got)
	}
}
