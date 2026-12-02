package relayserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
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

// Uses real HTTP, both WebSocket hops, the production registry/router/tracker,
// and an agent fixture that receives and acknowledges work. No live mesh hooks.
func TestRelayMCPAgentRoundTrip(t *testing.T) {
	f := newAuthFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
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
	asks := service.NewAskTracker(0)
	delivery := service.NewPeerDelivery(registry, daemonHub.Router(), transport, asks, nil)
	defer delivery.Close()
	daemonHub.WithAskLifecycle(asks, delivery, registry).WithMessaging(delivery, store).WithReviews(hub.NewReviewQueueStore(filepath.Join(t.TempDir(), "reviews.json")))
	mux := http.NewServeMux()
	daemonHub.Routes(mux)
	local := httptest.NewServer(mux)
	defer local.Close()
	connector := relay.NewClient("ws"+strings.TrimPrefix(f.http.URL, "http"), f.key, "real-machine", local.URL).WithAuthToken("local-secret")
	connector.Start(ctx)
	defer connector.Stop()
	waitForDaemon(t, f.http.URL, f.key, "real-machine")
	agent, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(local.URL, "http")+"/ws?token=local-secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer agent.CloseNow()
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
	tokens := f.tokens(t, oauthRead+" "+oauthWrite)
	access := tokens["access_token"].(string)
	call := func(name string, args any) map[string]any {
		t.Helper()
		status, result := f.rpc(t, access, "tools/call", map[string]any{"name": name, "arguments": args})
		if status != 200 || result["error"] != nil {
			t.Fatalf("%s HTTP %d: %v", name, status, result)
		}
		out := result["result"].(map[string]any)
		if out["isError"] == true {
			t.Fatalf("%s: %v", name, out)
		}
		if data, ok := out["structuredContent"].(map[string]any); ok {
			return data
		}
		var data map[string]any
		content := out["content"].([]any)
		_ = json.Unmarshal([]byte(content[0].(map[string]any)["text"].(string)), &data)
		return data
	}
	// list_machines names home by id, as GET /api/v1/machines does: a string,
	// never the relay's own home record.
	machines := call("list_machines", map[string]any{})
	if home, ok := machines["home_id"].(string); !ok || home != "" || len(machines["machines"].([]any)) == 0 {
		t.Fatalf("list_machines = %v", machines)
	}
	listing := call("list_agents", map[string]any{"daemon_id": "real-machine"})
	if len(listing["agents"].([]any)) != 1 {
		t.Fatalf("agent discovery %v", listing)
	}
	received := make(chan string, 1)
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
			if cid, ok := frame["correlation_id"].(string); ok && cid != "" {
				received <- cid
				return
			}
		}
	}()
	sent := call("ask_agent", map[string]any{"daemon_id": "real-machine", "peer_id": string(connected.SessionID), "message": "Reply with the marker relay-round-trip"})
	requestID := sent["request_id"].(string)
	select {
	case cid := <-received:
		if cid != requestID {
			t.Fatal("wrong correlation ID")
		}
	case <-ctx.Done():
		t.Fatal("agent did not receive ask")
	}
	pending := call("list_requests", map[string]any{"daemon_id": "real-machine"})
	if len(pending["requests"].([]any)) != 1 {
		t.Fatalf("pending %v", pending)
	}
	// Fast reply arrives before any get_reply call.
	req, _ := http.NewRequestWithContext(ctx, "POST", local.URL+"/ack", strings.NewReader(`{"correlation_id":"`+requestID+`","message":"relay-round-trip"}`))
	req.Header.Set("Authorization", "Bearer local-secret")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("agent ack %d", res.StatusCode)
	}
	reply := call("get_reply", map[string]any{"daemon_id": "real-machine", "request_id": requestID})
	if reply["status"] != "resolved" || reply["reply"] != "relay-round-trip" {
		t.Fatalf("reply %v", reply)
	}
	// Notification delivery uses the same concrete target and reports acceptance.
	notification := make(chan map[string]any, 1)
	go func() {
		var frame map[string]any
		if wsjson.Read(ctx, agent, &frame) == nil {
			notification <- frame
		}
	}()
	sentMessage := call("send_message", map[string]any{"daemon_id": "real-machine", "peer_id": string(connected.SessionID), "message": "follow-up-marker"})
	if sentMessage["delivered"] != true {
		t.Fatalf("notify acceptance: %v", sentMessage)
	}
	select {
	case frame := <-notification:
		if frame["text"] != "follow-up-marker" {
			t.Fatalf("notification: %v", frame)
		}
	case <-ctx.Done():
		t.Fatal("notification did not reach agent")
	}

	// New grants cannot read another app connection's request.
	other := f.tokens(t, oauthRead)
	_, result := f.rpc(t, other["access_token"].(string), "tools/call", map[string]any{"name": "get_reply", "arguments": map[string]any{"daemon_id": "real-machine", "request_id": requestID}})
	if result["result"].(map[string]any)["isError"] != true {
		t.Fatal("cross-grant reply leaked")
	}
	// Machine selection cannot be spoofed with another namespace's daemon ID.
	otherKey, _ := f.s.tokens.validate("rw_another-owner-secret")
	f.s.registerConn(&daemonConn{userID: otherKey.UserID, daemonID: "other-machine"})
	_, result = f.rpc(t, access, "tools/call", map[string]any{"name": "list_agents", "arguments": map[string]any{"daemon_id": "other-machine"}})
	if result["result"].(map[string]any)["isError"] != true {
		t.Fatal("cross-owner machine exposed")
	}
	connector.Stop()
	_, result = f.rpc(t, access, "tools/call", map[string]any{"name": "list_agents", "arguments": map[string]any{"daemon_id": "real-machine"}})
	if result["result"].(map[string]any)["isError"] != true {
		t.Fatal("offline machine did not fail loudly")
	}
}

// list_machines is one tool under one name: the daemon's MCP tool answers
// what the relay's does, row for row, and adds only self on its own row.
func TestListMachinesSameInDaemonAndRelay(t *testing.T) {
	f := newAuthFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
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
	hello := func() map[string]any {
		return map[string]any{"kind": "daemon", "backends": []any{"claude-code", "pi"}, "version": "0.22.0", "schema": 24,
			"capabilities": map[string]any{"inbox": true, "spawn": true}}
	}
	connector := relay.NewClient("ws"+strings.TrimPrefix(f.http.URL, "http"), f.key, "real-machine", local.URL).WithAuthToken("local-secret").WithMachine("inst-real", hello)
	self := func() map[string]any { out := hello(); out["id"] = "real-machine"; return out }
	daemonHub.WithMachines(self, connector)
	connector.Start(ctx)
	defer connector.Stop()
	waitForDaemon(t, f.http.URL, f.key, "real-machine")
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if known, _, _ := connector.Home(); known {
			break
		}
	}

	tokens := f.tokens(t, oauthRead)
	status, result := f.rpc(t, tokens["access_token"].(string), "tools/call", map[string]any{"name": "list_machines", "arguments": map[string]any{}})
	if status != 200 || result["error"] != nil {
		t.Fatalf("relay list_machines = %d %v", status, result)
	}
	relayOut, _ := result["result"].(map[string]any)["structuredContent"].(map[string]any)

	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "list_machines", "arguments": map[string]any{}}})
	req, _ := http.NewRequest(http.MethodPost, local.URL+"/mcp", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var envelope struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil || len(envelope.Result.Content) != 1 {
		t.Fatalf("daemon list_machines = %d %+v %v", resp.StatusCode, envelope, err)
	}
	var daemonOut map[string]any
	if err := json.Unmarshal([]byte(envelope.Result.Content[0].Text), &daemonOut); err != nil {
		t.Fatal(err)
	}

	byID := func(out map[string]any) map[string]map[string]any {
		rows := map[string]map[string]any{}
		for _, raw := range out["machines"].([]any) {
			row := raw.(map[string]any)
			rows[row["id"].(string)] = row
		}
		return rows
	}
	relayRows, daemonRows := byID(relayOut), byID(daemonOut)
	if len(relayRows) < 2 || len(relayRows) != len(daemonRows) {
		t.Fatalf("relay rows %v, daemon rows %v", relayRows, daemonRows)
	}
	for id, want := range relayRows {
		got := daemonRows[id]
		if id == "real-machine" {
			if got["self"] != true {
				t.Fatalf("the daemon's own row has no self: %v", got)
			}
			got = cloneRow(got)
			delete(got, "self")
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("row %s: daemon %v, relay %v", id, got, want)
		}
	}
	if daemonOut["home_id"] != relayOut["home_id"] || daemonOut["home_id"] != "real-machine" {
		t.Fatalf("home: daemon %v, relay %v", daemonOut["home_id"], relayOut["home_id"])
	}
	if _, ok := daemonOut["self"]; ok {
		t.Fatalf("the daemon tool answers top-level self: %v", daemonOut)
	}
}

func cloneRow(in map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range in {
		out[k] = v
	}
	return out
}
