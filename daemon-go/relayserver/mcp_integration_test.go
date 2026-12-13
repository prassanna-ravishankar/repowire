package relayserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/hub"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/relay"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

type noProcesses struct{}

func (noProcesses) PIDAlive(int) bool { return false }

// mcpRig is a relay with OAuth, a real daemon (registry, router, tracker)
// tunneled to it as real-machine, and one agent on that daemon's /ws. No
// live mesh hooks.
type mcpRig struct {
	f       *authFixture
	ctx     context.Context
	local   string
	access  string
	agentID string
	frames  chan map[string]any
	conn    *relay.Client
}

func newMCPRig(t *testing.T) *mcpRig {
	t.Helper()
	f := newAuthFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	store, err := state.NewStore(filepath.Join(t.TempDir(), "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	transport := service.NewWebSocketTransport()
	registry, err := peer.NewRegistry(ctx, store, noProcesses{}, transport)
	if err != nil {
		t.Fatal(err)
	}
	daemonHub := hub.NewHubWithTransport(registry, transport, "local-secret")
	asks := service.NewAskTracker(0)
	delivery := service.NewPeerDelivery(registry, daemonHub.Router(), transport, asks, nil)
	t.Cleanup(delivery.Close)
	daemonHub.WithAskLifecycle(asks, delivery, registry).WithMessaging(delivery, store).WithReviews(hub.NewReviewQueueStore(filepath.Join(t.TempDir(), "reviews.json")))
	mux := http.NewServeMux()
	daemonHub.Routes(mux)
	local := httptest.NewServer(mux)
	t.Cleanup(local.Close)
	connector := relay.NewClient("ws"+strings.TrimPrefix(f.http.URL, "http"), f.key, "real-machine", local.URL).WithAuthToken("local-secret")
	connector.Start(ctx)
	t.Cleanup(connector.Stop)
	waitForDaemon(t, f.http.URL, f.key, "real-machine")
	agent, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(local.URL, "http")+"/ws?token=local-secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { agent.CloseNow() })
	authToken := "local-secret"
	if err := wsjson.Write(ctx, agent, proto.ConnectFrame{AuthToken: &authToken, Type: proto.FrameConnect, DisplayName: "round-trip-worker", Circle: "test", Backend: proto.AgentClaudeCode, Role: proto.RoleAgent}); err != nil {
		t.Fatal(err)
	}
	var connected proto.ConnectedFrame
	if err := wsjson.Read(ctx, agent, &connected); err != nil {
		t.Fatal(err)
	}
	if connected.Type != proto.FrameConnected {
		t.Fatalf("connect rejected: %#v", connected)
	}
	deadline := time.Now().Add(time.Second)
	for !transport.IsConnected(connected.SessionID) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	// Every frame the agent receives but pings, in order.
	frames := make(chan map[string]any, 16)
	go func() {
		for {
			var frame map[string]any
			if wsjson.Read(ctx, agent, &frame) != nil {
				return
			}
			if frame["type"] == "ping" {
				_ = wsjson.Write(ctx, agent, map[string]any{"type": "pong"})
				continue
			}
			frames <- frame
		}
	}()
	tokens := f.tokens(t, oauthRead+" "+oauthWrite)
	return &mcpRig{f: f, ctx: ctx, local: local.URL, access: tokens["access_token"].(string), agentID: string(connected.SessionID), frames: frames, conn: connector}
}

// result calls a tool and returns its result envelope; a protocol error fails.
func (r *mcpRig) result(t *testing.T, token, name string, args any) map[string]any {
	t.Helper()
	status, result := r.f.rpc(t, token, "tools/call", map[string]any{"name": name, "arguments": args})
	if status != 200 || result["error"] != nil {
		t.Fatalf("%s HTTP %d: %v", name, status, result)
	}
	return result["result"].(map[string]any)
}

// call calls a tool that must succeed and returns its structured result.
func (r *mcpRig) call(t *testing.T, name string, args any) map[string]any {
	t.Helper()
	out := r.result(t, r.access, name, args)
	if out["isError"] == true {
		t.Fatalf("%s: %v", name, out)
	}
	data, _ := out["structuredContent"].(map[string]any)
	return data
}

// refused calls a tool that must fail and returns its error text.
func (r *mcpRig) refused(t *testing.T, token, name string, args any) string {
	t.Helper()
	out := r.result(t, token, name, args)
	if out["isError"] != true {
		t.Fatalf("%s was not refused: %v", name, out)
	}
	content, _ := out["content"].([]any)
	if len(content) == 0 {
		return ""
	}
	text, _ := content[0].(map[string]any)["text"].(string)
	return text
}

// frame is the agent's next frame.
func (r *mcpRig) frame(t *testing.T) map[string]any {
	t.Helper()
	select {
	case frame := <-r.frames:
		return frame
	case <-r.ctx.Done():
		t.Fatal("the agent received nothing")
		return nil
	}
}

// answer is the agent's reply to an ask, through the daemon's /ack.
func (r *mcpRig) answer(t *testing.T, id, text string) {
	t.Helper()
	req, _ := http.NewRequestWithContext(r.ctx, "POST", r.local+"/ack", strings.NewReader(`{"correlation_id":"`+id+`","message":"`+text+`"}`))
	req.Header.Set("Authorization", "Bearer local-secret")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("agent ack %d", res.StatusCode)
	}
}

// The six tools over real HTTP and both WebSocket hops: machines, peers,
// send with and without expect_reply, wait, inbox and reply, with machine
// left out (the only machine online) and named.
func TestRelayMCPAgentRoundTrip(t *testing.T) {
	r := newMCPRig(t)
	// machines names home by id, as GET /api/v1/machines does: a string,
	// never the relay's own home record.
	machines := r.call(t, "machines", map[string]any{})
	if home, ok := machines["home_id"].(string); !ok || home != "" || len(machines["machines"].([]any)) == 0 {
		t.Fatalf("machines = %v", machines)
	}
	// No home and two machines online (the fixture's laptop too): the
	// tools name them rather than pick one.
	if msg := r.refused(t, r.access, "peers", map[string]any{}); !strings.Contains(msg, "laptop, real-machine") {
		t.Fatalf("no home and two machines: %q", msg)
	}
	// With home set, machine may be left out.
	if err := r.f.s.tokens.putHome("token-"+secretHash(r.f.key), homeRow{Machine: "real-machine"}); err != nil {
		t.Fatal(err)
	}
	listing := r.call(t, "peers", map[string]any{})
	if listing["machine"] != "real-machine" || len(listing["peers"].([]any)) != 1 {
		t.Fatalf("peers %v", listing)
	}
	sent := r.call(t, "send", map[string]any{"machine": "real-machine", "to": r.agentID, "message": "Reply with the marker relay-round-trip", "expect_reply": true})
	id, _ := sent["message_id"].(string)
	if id == "" || sent["status"] != "pending" || sent["machine"] != "real-machine" {
		t.Fatalf("send %v", sent)
	}
	if frame := r.frame(t); frame["correlation_id"] != id {
		t.Fatalf("the agent got %v, not ask %s", frame, id)
	}
	inbox := r.call(t, "inbox", map[string]any{})
	threads := inbox["threads"].([]any)
	if len(threads) != 1 || threads[0].(map[string]any)["message_id"] != id || threads[0].(map[string]any)["status"] != "pending" {
		t.Fatalf("inbox %v", inbox)
	}
	if pending := r.call(t, "wait", map[string]any{"message_id": id}); pending["status"] != "pending" {
		t.Fatalf("wait before the answer %v", pending)
	}
	// reply adds to the open thread: the agent gets it, and the thread
	// stays open for its answer.
	added := r.call(t, "reply", map[string]any{"message_id": id, "message": "also check the docs"})
	if added["outcome"] != "added" || added["message_id"] != id {
		t.Fatalf("reply %v", added)
	}
	if frame := r.frame(t); !strings.Contains(fmt.Sprint(frame["text"]), id) || !strings.HasSuffix(fmt.Sprint(frame["text"]), "also check the docs") {
		t.Fatalf("follow-up frame %v", frame)
	}
	if again := r.call(t, "inbox", map[string]any{}); len(again["threads"].([]any)) != 1 {
		t.Fatalf("reply closed the thread: %v", again)
	}
	r.answer(t, id, "relay-round-trip")
	reply := r.call(t, "wait", map[string]any{"message_id": id, "timeout_seconds": 5})
	if reply["status"] != "resolved" || reply["reply"] != "relay-round-trip" || reply["message_id"] != id {
		t.Fatalf("wait %v", reply)
	}
	if _, leaked := reply["correlation_id"]; leaked {
		t.Fatalf("wait answers under the daemon's name too: %v", reply)
	}
	// An answered thread stays in inbox (#1114), with the start of its reply,
	// after any open one.
	open := r.call(t, "send", map[string]any{"to": r.agentID, "message": "second question", "expect_reply": true})
	openID, _ := open["message_id"].(string)
	if frame := r.frame(t); frame["correlation_id"] != openID {
		t.Fatalf("the agent got %v, not ask %s", frame, openID)
	}
	after := r.call(t, "inbox", map[string]any{})
	listed := after["threads"].([]any)
	if len(listed) != 2 || after["note"] != nil || after["truncated"] != nil {
		t.Fatalf("inbox after the answer %v", after)
	}
	first, second := listed[0].(map[string]any), listed[1].(map[string]any)
	if first["message_id"] != openID || first["status"] != "pending" || first["reply_preview"] != nil {
		t.Fatalf("the open thread is not first: %v", after)
	}
	if second["message_id"] != id || second["status"] != "answered" || second["reply_preview"] != "relay-round-trip" || second["responder"] == nil {
		t.Fatalf("the answered thread %v", second)
	}
	r.answer(t, openID, "second done")
	// Without expect_reply send is a note, with the daemon's delivery state.
	note := r.call(t, "send", map[string]any{"to": r.agentID, "message": "follow-up-marker"})
	if note["delivered"] != true || note["message_id"] != nil {
		t.Fatalf("note %v", note)
	}
	if frame := r.frame(t); frame["text"] != "follow-up-marker" {
		t.Fatalf("notification: %v", frame)
	}
	// to is a peer_id, never a display name.
	if msg := r.refused(t, r.access, "send", map[string]any{"to": "round-trip-worker", "message": "x"}); !strings.Contains(msg, "peer_id") {
		t.Fatalf("display name accepted, or the refusal does not say why: %q", msg)
	}

	// Another app connection cannot read, or add to, this one's thread.
	other := r.f.tokens(t, oauthRead+" "+oauthWrite)["access_token"].(string)
	r.refused(t, other, "wait", map[string]any{"message_id": id})
	r.refused(t, other, "reply", map[string]any{"message_id": id, "message": "not yours"})
	select {
	case frame := <-r.frames:
		t.Fatalf("another app's reply reached the agent: %v", frame)
	case <-time.After(200 * time.Millisecond):
	}
	// Machine selection cannot be spoofed with another namespace's daemon ID.
	otherKey, _ := r.f.s.tokens.validate("rw_another-owner-secret")
	r.f.s.registerConn(&daemonConn{userID: otherKey.UserID, daemonID: "other-machine"})
	r.refused(t, r.access, "peers", map[string]any{"machine": "other-machine"})
	r.conn.Stop()
	r.refused(t, r.access, "peers", map[string]any{"machine": "real-machine"})
}

// The names before #1017 are gone from tools/list but still served, with
// their old arguments and results, each ending with the line naming its
// replacement.
func TestRelayMCPLegacyNames(t *testing.T) {
	r := newMCPRig(t)
	status, listed := r.f.rpc(t, r.access, "tools/list", map[string]any{})
	if status != 200 {
		t.Fatalf("tools/list %d", status)
	}
	var names []string
	for _, tool := range listed["result"].(map[string]any)["tools"].([]any) {
		names = append(names, tool.(map[string]any)["name"].(string))
	}
	sort.Strings(names)
	if want := []string{"inbox", "machines", "peers", "reply", "send", "wait"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("tools/list = %v, want %v", names, want)
	}
	legacy := func(name string, args any) map[string]any {
		t.Helper()
		out := r.result(t, r.access, name, args)
		if out["isError"] == true {
			t.Fatalf("%s: %v", name, out)
		}
		content := out["content"].([]any)
		if last := content[len(content)-1].(map[string]any)["text"]; last != relayLegacyTools[name] {
			t.Fatalf("%s ends with %q, not its replacement line", name, last)
		}
		data, _ := out["structuredContent"].(map[string]any)
		return data
	}
	if machines := legacy("list_machines", map[string]any{}); len(machines["machines"].([]any)) != 2 {
		t.Fatalf("list_machines %v", machines)
	}
	if agents := legacy("list_agents", map[string]any{"daemon_id": "real-machine"}); agents["daemon_id"] != "real-machine" || len(agents["agents"].([]any)) != 1 {
		t.Fatalf("list_agents %v", agents)
	}
	asked := legacy("ask_agent", map[string]any{"daemon_id": "real-machine", "peer_id": r.agentID, "message": "legacy ask"})
	id, _ := asked["request_id"].(string)
	if id == "" || asked["status"] != "pending" || asked["peer_id"] != r.agentID {
		t.Fatalf("ask_agent %v", asked)
	}
	r.frame(t)
	requests := legacy("list_requests", map[string]any{"daemon_id": "real-machine"})
	if rows := requests["requests"].([]any); len(rows) != 1 || rows[0].(map[string]any)["request_id"] != id || rows[0].(map[string]any)["to_agent"] == nil {
		t.Fatalf("list_requests %v", requests)
	}
	r.answer(t, id, "legacy-answer")
	if got := legacy("get_reply", map[string]any{"daemon_id": "real-machine", "request_id": id, "wait_seconds": 5}); got["reply"] != "legacy-answer" || got["request_id"] != id {
		t.Fatalf("get_reply %v", got)
	}
	if sent := legacy("send_message", map[string]any{"daemon_id": "real-machine", "peer_id": r.agentID, "message": "legacy note"}); sent["delivered"] != true || sent["peer_id"] != r.agentID {
		t.Fatalf("send_message %v", sent)
	}
	// A new name's result has no such line.
	out := r.result(t, r.access, "machines", map[string]any{})
	if n := len(out["content"].([]any)); n != 1 {
		t.Fatalf("machines has %d content blocks", n)
	}
}

// list_machines is one tool under one name: the daemon's MCP tool answers
// what the relay's does, row for row, and adds only self on its own row.
// That holds with home online, with home offline (both name it and when it
// was last seen), and the daemon's tool alone says relay_error when the
// relay does not answer.
func TestMachinesSameInDaemonAndRelay(t *testing.T) {
	f := newAuthFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store, err := state.NewStore(filepath.Join(t.TempDir(), "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	transport := service.NewWebSocketTransport()
	registry, err := peer.NewRegistry(ctx, store, noProcesses{}, transport)
	if err != nil {
		t.Fatal(err)
	}
	daemonHub := hub.NewHubWithTransport(registry, transport, "local-secret")
	delivery := service.NewPeerDelivery(registry, daemonHub.Router(), transport, service.NewAskTracker(0), nil)
	defer delivery.Close()
	daemonHub.WithMCP(config.MCPHTTPConfig{Enabled: true, AllowUnauthenticatedLocalhost: true}, delivery)
	mux := http.NewServeMux()
	daemonHub.Routes(mux)
	local := httptest.NewServer(mux)
	defer local.Close()
	relayURL := "ws" + strings.TrimPrefix(f.http.URL, "http")
	hello := func() map[string]any {
		return map[string]any{"kind": "daemon", "backends": []any{"claude-code", "pi"}, "version": "0.22.0", "schema": 24,
			"capabilities": map[string]any{"inbox": true, "spawn": true}}
	}
	known := func(c *relay.Client) {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if ok, _, _ := c.Home(); ok {
				return
			}
		}
		t.Fatal("the relay never answered machine_hello")
	}
	// home-box connects first, so it is home; the daemon under test is not.
	idle := httptest.NewServer(http.NotFoundHandler())
	defer idle.Close()
	homeBox := relay.NewClient(relayURL, f.key, "home-box", idle.URL).WithMachine("inst-home", hello)
	homeBox.Start(ctx)
	waitForDaemon(t, f.http.URL, f.key, "home-box")
	known(homeBox)
	connector := relay.NewClient(relayURL, f.key, "real-machine", local.URL).WithAuthToken("local-secret").WithMachine("inst-real", hello)
	self := func() map[string]any { out := hello(); out["id"] = "real-machine"; return out }
	daemonHub.WithMachines(self, connector)
	connector.Start(ctx)
	defer connector.Stop()
	waitForDaemon(t, f.http.URL, f.key, "real-machine")
	known(connector)

	access := f.tokens(t, oauthRead)["access_token"].(string)
	relayTool := func() map[string]any {
		t.Helper()
		status, result := f.rpc(t, access, "tools/call", map[string]any{"name": "machines", "arguments": map[string]any{}})
		if status != 200 || result["error"] != nil {
			t.Fatalf("relay machines = %d %v", status, result)
		}
		out, _ := result["result"].(map[string]any)["structuredContent"].(map[string]any)
		return out
	}
	// The daemon's machine list, as `repowire machines` reads it (the MCP
	// list_machines went with the legacy names, #1113), in tool rows.
	daemonTool := func() map[string]any {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, local.URL+"/machines", nil)
		req.Header.Set("Authorization", "Bearer local-secret")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("daemon machines = %d %v %v", resp.StatusCode, out, err)
		}
		// Rows as the relay's tool shows them, keeping the daemon's self mark.
		for i, raw := range out["machines"].([]any) {
			desc := raw.(map[string]any)
			row := proto.MachineToolRow(desc)
			if desc["self"] == true {
				row["self"] = true
			}
			out["machines"].([]any)[i] = row
		}
		return out
	}
	byID := func(out map[string]any) map[string]map[string]any {
		rows := map[string]map[string]any{}
		for _, raw := range out["machines"].([]any) {
			row := raw.(map[string]any)
			rows[row["id"].(string)] = row
		}
		return rows
	}
	same := func(when string) map[string]any {
		t.Helper()
		relayOut, daemonOut := relayTool(), daemonTool()
		relayRows, daemonRows := byID(relayOut), byID(daemonOut)
		if len(relayRows) != len(daemonRows) {
			t.Fatalf("%s: relay rows %v, daemon rows %v", when, relayRows, daemonRows)
		}
		for id, want := range relayRows {
			got := daemonRows[id]
			if id == "real-machine" {
				if got["self"] != true {
					t.Fatalf("%s: the daemon's own row has no self: %v", when, got)
				}
				got = cloneRow(got)
				delete(got, "self")
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("%s: row %s: daemon %v, relay %v", when, id, got, want)
			}
		}
		for _, key := range []string{"home_id", "home_seen_at"} {
			if fmt.Sprint(daemonOut[key]) != fmt.Sprint(relayOut[key]) {
				t.Fatalf("%s: %s: daemon %v, relay %v", when, key, daemonOut[key], relayOut[key])
			}
		}
		if daemonOut["self"] != "real-machine" {
			t.Fatalf("%s: the daemon names itself %v", when, daemonOut["self"])
		}
		if _, ok := daemonOut["relay_error"]; ok {
			t.Fatalf("%s: relay_error while the relay answers: %v", when, daemonOut)
		}
		return relayOut
	}
	if out := same("home online"); out["home_id"] != "home-box" {
		t.Fatalf("home online: %v", out)
	}
	homeBox.Stop()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, gone := byID(relayTool())["home-box"]; !gone {
			break
		}
	}
	if out := same("home offline"); out["home_id"] != "home-box" || out["home_seen_at"] == nil {
		t.Fatalf("home offline: %v", out)
	}
	connector.Stop()
	alone := daemonTool()
	rows := byID(alone)
	if why, _ := alone["relay_error"].(string); why == "" || len(rows) != 1 || rows["real-machine"]["self"] != true || alone["home_id"] != "" {
		t.Fatalf("relay not answering: %v", alone)
	}
}

func cloneRow(in map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range in {
		out[k] = v
	}
	return out
}

// An id of "." or ".." is a path segment, not an id: the daemon's ServeMux
// would clean /asks/../wait to another route (#1300). Every tool that takes
// an id refuses both before anything reaches the machine.
func TestRelayMCPRefusesDotIDs(t *testing.T) {
	r := newMCPRig(t)
	for _, id := range []string{".", ".."} {
		for name, args := range map[string]map[string]any{
			"wait":  {"machine": "real-machine", "message_id": id, "timeout_seconds": 0},
			"reply": {"machine": "real-machine", "message_id": id, "message": "hi"},
			"send":  {"machine": "real-machine", "to": id, "message": "hi"},
		} {
			if msg := r.refused(t, r.access, name, args); !strings.Contains(msg, "required") {
				t.Fatalf("%s with %q: %q", name, id, msg)
			}
		}
	}
	select {
	case frame := <-r.frames:
		t.Fatalf("the agent received %v", frame)
	default:
	}
}
