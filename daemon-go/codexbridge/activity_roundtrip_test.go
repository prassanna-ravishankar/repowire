package codexbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/repowire/repowire/daemon-go/hub"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/relay"
	"github.com/repowire/repowire/daemon-go/relayserver"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

type activityNoProcesses struct{}

func (activityNoProcesses) PIDAlive(int) bool { return false }

// One composition test, not provider certification: fictional source-contract
// notifications cross actual bridge parsing, mesh WS admission, SQLite, SSE,
// and the relay's private/anonymous HTTP routes. All services are loopback fakes.
func TestActivityProtocolRoundTrip(t *testing.T) {
	for _, initializedVersion := range []string{"0.172.0", "0.174.0", "0.173.0", "0.174.1", "0.174.0-alpha.1"} {
		t.Run(initializedVersion, func(t *testing.T) { activityProtocolRoundTrip(t, initializedVersion) })
	}
}

func TestToolActivityProtocolRoundTrip(t *testing.T) {
	for _, kind := range []string{"mcp", "dynamic"} {
		for _, version := range []string{"0.172.0", "0.174.0", "0.173.0"} {
			t.Run(kind+"/"+version, func(t *testing.T) { activityProtocolRoundTripKind(t, version, kind) })
		}
	}
}
func activityProtocolRoundTrip(t *testing.T, initializedVersion string) {
	activityProtocolRoundTripKind(t, initializedVersion, "command")
}
func activityProtocolRoundTripKind(t *testing.T, initializedVersion, kind string) {
	begun := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	store, err := state.NewStore(filepath.Join(t.TempDir(), "daemon.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	transport := service.NewWebSocketTransport()
	reg, err := peer.NewRegistry(ctx, store, activityNoProcesses{}, transport)
	if err != nil {
		t.Fatal(err)
	}
	h := hub.NewHubWithTransport(reg, transport, "fixture-secret").WithReadDeps(nil, store).WithReviews(hub.NewReviewQueueStore(filepath.Join(t.TempDir(), "reviews.json")))
	mux := http.NewServeMux()
	h.Routes(mux)
	wsDone := make(chan struct{})
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ws" {
			defer close(wsDone)
		}
		mux.ServeHTTP(w, r)
	}))
	defer local.Close()
	cwd := t.TempDir()
	prov := proto.Provenance{Source: proto.SourceCodexAppServer, Addressable: true}
	id, _, err := reg.AllocateAndRegister(ctx, peer.AllocateParams{Circle: "fixture", Backend: proto.AgentCodex, Path: &cwd, Machine: "fixture", Role: proto.RoleAgent, Provenance: &prov})
	if err != nil {
		t.Fatal(err)
	}
	who, runtimeID := string(id), "fixture-thread"
	if _, err = store.UpsertObservation(ctx, state.Observation{PeerID: &who, Backend: "codex", ProjectPath: &cwd, RuntimeSessionID: &runtimeID}); err != nil {
		t.Fatal(err)
	}
	pinfo, _ := reg.GetPeer(id)
	mesh, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(local.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		mesh.CloseNow()
		select {
		case <-wsDone:
		case <-time.After(time.Second):
			t.Error("owned hub WS handler did not stop")
		}
	}()
	token := "fixture-secret"
	if err = wsjson.Write(ctx, mesh, proto.ConnectFrame{Type: proto.FrameConnect, DisplayName: pinfo.DisplayName, Circle: "fixture", Backend: proto.AgentCodex, Role: proto.RoleAgent, Path: &cwd, PeerID: &id, AuthToken: &token, Provenance: &prov}); err != nil {
		t.Fatal(err)
	}
	var connected proto.ConnectedFrame
	if err = wsjson.Read(ctx, mesh, &connected); err != nil || connected.Type != proto.FrameConnected || connected.SessionID != id {
		t.Fatalf("mesh handshake: %+v %v", connected, err)
	}

	relayServer := relayserver.New("")
	defer relayServer.Close()
	if err = relayServer.EnableShareStore(filepath.Join(t.TempDir(), "shares.sqlite")); err != nil {
		t.Fatal(err)
	}
	remote := httptest.NewServer(relayServer.Handler())
	defer remote.Close()
	key := "rw_test-activity-roundtrip"
	connector := relay.NewClient("ws"+strings.TrimPrefix(remote.URL, "http"), key, "fixture-machine", local.URL).WithAuthToken(token)
	connector.Start(ctx)
	relayStarted := time.Since(begun)
	defer connector.Stop()
	request := func(method, url, auth string, body any) *http.Response {
		t.Helper()
		var data bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&data).Encode(body); err != nil {
				t.Fatal(err)
			}
		}
		req, err := http.NewRequestWithContext(ctx, method, url, &data)
		if err != nil {
			t.Fatal(err)
		}
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	// Bounded fixture registration wait; never a production daemon or provider.
	// A timeout says where the budget went: a CI run once timed out here with
	// no relay client log at all (neither connected nor a dial failure).
	for {
		var daemons []map[string]any
		req, _ := http.NewRequestWithContext(ctx, "GET", remote.URL+"/api/v1/daemons", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = json.NewDecoder(resp.Body).Decode(&daemons)
			resp.Body.Close()
		}
		if len(daemons) == 1 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("fake relay registration timed out: the connector started %s into the 15s budget; its status %+v", relayStarted.Round(time.Millisecond), connector.Status())
		case <-time.After(10 * time.Millisecond):
		}
	}
	resp := request("POST", remote.URL+"/api/v1/share", key, map[string]any{"peer_name": string(pinfo.DisplayName), "peer_id": who, "permissions": "ro"})
	var share map[string]any
	err = json.NewDecoder(resp.Body).Decode(&share)
	resp.Body.Close()
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("create fixture share: %d %v %v", resp.StatusCode, share, err)
	}
	type stream struct {
		lines chan string
		done  chan struct{}
		mu    sync.Mutex
		body  strings.Builder
	}
	open := func(path, auth string) *stream {
		t.Helper()
		response := request("GET", remote.URL+path, auth, nil)
		if response.StatusCode != 200 {
			response.Body.Close()
			t.Fatalf("stream %s: %d", path, response.StatusCode)
		}
		s := &stream{lines: make(chan string, 64), done: make(chan struct{})}
		go func() {
			defer close(s.done)
			defer response.Body.Close()
			scanner := bufio.NewScanner(response.Body)
			scanner.Buffer(make([]byte, 4096), 64*1024)
			for scanner.Scan() {
				line := scanner.Text()
				s.mu.Lock()
				s.body.WriteString(line + "\n")
				s.mu.Unlock()
				select {
				case s.lines <- line:
				case <-ctx.Done():
					return
				}
			}
		}()
		return s
	}
	owner := open("/events/stream", key)
	anon := open("/s/"+share["share_id"].(string)+"/stream", "")
	defer func() { cancel(); <-owner.done; <-anon.done }()
	waitLine := func(s *stream, value string) {
		t.Helper()
		for {
			select {
			case line := <-s.lines:
				if strings.Contains(line, value) {
					return
				}
			case <-ctx.Done():
				t.Fatalf("missing stream barrier %s", value)
			}
		}
	}
	public := func(text string) {
		reg.Publish("chat_turn", map[string]any{"peer_id": who, "peer": string(pinfo.DisplayName), "text": text})
	}
	public("PUBLIC_BEFORE")
	waitLine(owner, "PUBLIC_BEFORE")
	waitLine(anon, "PUBLIC_BEFORE")

	accepted := make(chan *websocket.Conn, 1)
	appServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, e := websocket.Accept(w, r, nil)
		if e == nil {
			accepted <- c
		}
	}))
	defer appServer.Close()
	app, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(appServer.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer app.CloseNow()
	producer := <-accepted
	defer producer.CloseNow()
	b := &Bridge{ctx: ctx, version: "offline-fixture", pending: map[int64]chan rpcReply{}, threads: map[string]*threadPeer{}, daemonHTTP: local.URL, daemonWS: "ws" + strings.TrimPrefix(local.URL, "http") + "/ws", token: token}
	p := &threadPeer{bridge: b, id: runtimeID, cwd: cwd, peerID: who, activeTurn: "fixture-turn", conn: mesh, provenance: prov, toolCalls: map[string][]map[string]string{}, seenItems: map[string]map[string]bool{}}
	b.threads[runtimeID] = p
	p.commandSender = p.startCommandSender(ctx, mesh)
	rpcDone := make(chan struct{})
	ready := make(chan struct{})
	rpcErrors := make(chan string, 4)
	subscriptions := newActivitySubscriptions(runtimeID)
	var appWrite sync.Mutex
	var readyOnce sync.Once
	writeApp := func(v any) error { appWrite.Lock(); defer appWrite.Unlock(); return wsjson.Write(ctx, producer, v) }
	go func() {
		defer close(rpcDone)
		for {
			var r map[string]any
			if wsjson.Read(ctx, producer, &r) != nil {
				return
			}
			if r["id"] == nil {
				continue
			}
			method := stringValue(r, "method")
			result := map[string]any{}
			switch method {
			case "initialize":
				result["userAgent"] = "codex_cli_rs/" + initializedVersion
			case "thread/loaded/list":
				result["data"] = []string{runtimeID}
			case "thread/read":
				result["thread"] = map[string]any{"id": runtimeID, "turns": []any{}}
			case "thread/resume":
				params, _ := r["params"].(map[string]any)
				subscriptions.resume(stringValue(params, "threadId"))
			case "thread/inject_items":
			default:
				rpcErrors <- method
			}
			if writeApp(map[string]any{"id": r["id"], "result": result}) != nil {
				return
			}
			if method == "thread/loaded/list" {
				readyOnce.Do(func() { close(ready) })
			}
		}
	}()
	bridgeDone := make(chan error, 1)
	go func() { bridgeDone <- b.serveApp(app) }()
	defer func() { cancel(); app.CloseNow(); producer.CloseNow(); <-bridgeDone; <-rpcDone }()
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal("bridge initialization timeout")
	}
	admitted := make(chan peer.Event, 8)
	reg.ObserveEvents(func(e peer.Event) {
		if e.Type == proto.ActivityEvent {
			admitted <- e
		}
	})
	send := func(method string, item map[string]any) {
		t.Helper()
		if !subscriptions.delivers(runtimeID) {
			return
		}
		if err := writeApp(map[string]any{"method": method, "params": map[string]any{"threadId": runtimeID, "turnId": "fixture-turn", "item": item}}); err != nil {
			t.Fatal(err)
		}
	}
	next := func() peer.Event {
		t.Helper()
		select {
		case e := <-admitted:
			return e
		case <-ctx.Done():
			t.Fatal("hub did not persist activity")
			return peer.Event{}
		}
	}
	item := map[string]any{"id": "fixture-item", "type": "commandExecution", "command": "PRIVATE_COMMAND_SENTINEL", "status": "inProgress"}
	positiveLabels := []string{"PRIVATE_COMMAND_SENTINEL", "PRIVATE_OUTPUT_SENTINEL"}
	expectedOutcome := "succeeded"
	if kind != "command" {
		item = map[string]any{"id": "fixture-item", "tool": "PRIVATE_TOOL_SENTINEL", "status": "inProgress", "arguments": map[string]any{"secret": "ARGUMENT_BODY_SENTINEL"}}
		if kind == "mcp" {
			item["type"] = "mcpToolCall"
			item["server"] = "PRIVATE_SERVER_SENTINEL"
			item["error"] = nil
			item["result"] = nil
			positiveLabels = []string{"PRIVATE_SERVER_SENTINEL", "PRIVATE_TOOL_SENTINEL"}
			expectedOutcome = "unknown"
		} else {
			item["type"] = "dynamicToolCall"
			item["namespace"] = "PRIVATE_NAMESPACE_SENTINEL"
			item["success"] = nil
			item["contentItems"] = nil
			positiveLabels = []string{"PRIVATE_NAMESPACE_SENTINEL", "PRIVATE_TOOL_SENTINEL"}
		}
	}

	// Existing loaded threads are not subscribed by initialize/list/read. The
	// fixture withholds notifications, matching the pinned upstream sender.
	send("item/started", item)
	if _, err := b.call(ctx, "thread/read", map[string]any{"threadId": runtimeID}); err != nil {
		t.Fatal(err)
	}
	if subscriptions.delivers(runtimeID) {
		t.Fatal("read unexpectedly subscribed")
	}
	select {
	case <-admitted:
		t.Fatal("unsubscribed activity admitted")
	default:
	}
	if kind == "command" {
		// TEST ONLY: resume is the supported attaching operation, but is NOT a
		// passive observer API. Production does not issue it for telemetry.
		if _, err := b.call(ctx, "thread/resume", map[string]any{"threadId": runtimeID, "excludeTurns": true}); err != nil {
			t.Fatal(err)
		}
		if !subscriptions.delivers(runtimeID) || subscriptions.attributionChanges != 1 {
			t.Fatal("resume model did not attach/change attribution")
		}

	} else {
		// Source-derived new-thread autoattachment model on this initialized
		// normal connection. Peer/binding ownership is independently seeded
		// above; this is NOT upstream Rust/new-thread discovery certification.
		// Unlike the historical command fixture, no resume RPC is issued.
		subscriptions.created(runtimeID)
		if !subscriptions.delivers(runtimeID) || subscriptions.attributionChanges != 0 {
			t.Fatal("new-thread model did not attach without resume")
		}
	}

	if !commandProfileSupported("codex_cli_rs/" + initializedVersion) {
		send("item/started", item)
		item["status"] = "completed"
		item["exitCode"] = 0
		send("item/completed", item)
		// A real supported RPC barrier follows both notifications on the same
		// AppServer reader. Unknown initialization must never enqueue telemetry.
		if _, err := b.call(ctx, "thread/loaded/list", map[string]any{}); err != nil {
			t.Fatal(err)
		}
		public("PUBLIC_UNSUPPORTED_AFTER")
		waitLine(owner, "PUBLIC_UNSUPPORTED_AFTER")
		waitLine(anon, "PUBLIC_UNSUPPORTED_AFTER")
		select {
		case <-admitted:
			t.Fatal("unsupported initialize version admitted activity")
		default:
		}
		rows, err := store.LoadRecentEvents(ctx, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row["type"] == proto.ActivityEvent {
				t.Fatal("unsupported initialize persisted activity")
			}
		}
		if b.commandActivity.Load() {
			t.Fatal("unsupported initialize enabled capture")
		}
		return
	}
	send("item/started", item)
	start := next()
	waitLine(owner, start.EventID)
	rows, err := store.LoadRecentEvents(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row["type"] == "chat_turn" {
			t.Fatal("tool-only activity required assistant prose")
		}
	}
	// Real turn completion clears activeTurn before a late command result is
	// sent. No fake final assistant text, and nothing injected after the turn.
	if err = writeApp(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": runtimeID, "turn": map[string]any{"id": "fixture-turn", "items": []any{}}}}); err != nil {
		t.Fatal(err)
	}
	for {
		p.mu.Lock()
		active := p.activeTurn
		p.mu.Unlock()
		if active == "" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("turn not cleared")
		case <-time.After(5 * time.Millisecond):
		}
	}
	item["status"] = "completed"
	if kind == "command" {
		item["aggregatedOutput"] = "PRIVATE_OUTPUT_SENTINEL"
		item["exitCode"] = 0
	} else if kind == "mcp" {
		item["result"] = map[string]any{"content": []any{map[string]any{"type": "text", "text": "RESULT_BODY_SENTINEL"}}, "structuredContent": map[string]any{"secret": "STRUCTURED_BODY_SENTINEL"}}
	} else {
		item["success"] = true
		item["contentItems"] = []any{map[string]any{"type": "inputText", "text": "RESULT_BODY_SENTINEL"}, map[string]any{"type": "inputImage", "imageUrl": "data:MEDIA_BODY_SENTINEL"}}
	}
	if kind != "command" {
		positiveLabels = append(positiveLabels, "RESULT_BODY_SENTINEL")
	}
	send("item/completed", item)
	end := next()
	waitLine(owner, end.EventID)
	if end.Payload["state"] != (proto.CommandState{Lifecycle: "ended", Outcome: expectedOutcome}) {
		t.Fatal("late completion lost exit outcome", end.Payload["state"])
	}
	if start.Payload["subject_id"] != end.Payload["subject_id"] {
		t.Fatal("late result identity drift")
	}
	if kind == "command" {
		item["aggregatedOutput"] = "CONFLICTING_SECRET_SENTINEL"
	} else {
		if kind == "mcp" {
			item["result"] = map[string]any{"content": []any{map[string]any{"type": "text", "text": "CONFLICTING_SECRET_SENTINEL"}}}
		} else {
			item["contentItems"] = []any{map[string]any{"type": "inputText", "text": "CONFLICTING_SECRET_SENTINEL"}}
		}
	}
	send("item/completed", item)
	marker := next()
	waitLine(owner, marker.EventID)
	if marker.EventID != end.EventID+"-conflict" {
		t.Fatal("missing durable conflict marker")
	}
	public("PUBLIC_AFTER")
	waitLine(owner, "PUBLIC_AFTER")
	waitLine(anon, "PUBLIC_AFTER")
	owner.mu.Lock()
	private := owner.body.String()
	owner.mu.Unlock()
	for _, label := range positiveLabels {
		if !strings.Contains(private, label) {
			t.Fatal("private SSE omitted expected label")
		}
	}
	if strings.Contains(private, "CONFLICTING_SECRET_SENTINEL") {
		t.Fatal("private SSE conflicting label retained")
	}
	if kind != "command" {
		// Result-only typed text is private; arguments and nontext fields stay omitted.
		// This does not change or redact legacy final chat.
		for _, body := range []string{"ARGUMENT_BODY_SENTINEL", "STRUCTURED_BODY_SENTINEL", "MEDIA_BODY_SENTINEL"} {
			if strings.Contains(private, body) {
				t.Fatal("new typed path leaked body")
			}
		}
	}
	anon.mu.Lock()
	anonymous := anon.body.String()
	anon.mu.Unlock()
	for _, secret := range append(append([]string{}, positiveLabels...), "CONFLICTING_SECRET_SENTINEL", start.EventID, end.EventID, marker.EventID) {
		if strings.Contains(anonymous, secret) {
			t.Fatalf("anonymous leak %s", secret)
		}
	}
	get := request("GET", local.URL+"/events", token, nil)
	var events []map[string]any
	err = json.NewDecoder(get.Body).Decode(&events)
	get.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(events)
	for _, value := range append([]string{start.EventID, end.EventID, marker.EventID}, positiveLabels...) {
		if !bytes.Contains(raw, []byte(value)) {
			t.Fatalf("GET omitted %s", value)
		}
	}
	if bytes.Contains(raw, []byte("CONFLICTING_SECRET_SENTINEL")) {
		t.Fatal("conflict raw secret persisted")
	}
	rows, err = store.LoadRecentEvents(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(rows)
	for _, value := range []string{start.EventID, end.EventID, marker.EventID} {
		if !bytes.Contains(raw, []byte(value)) {
			t.Fatalf("DB omitted %s", value)
		}
	}
	if bytes.Contains(raw, []byte("CONFLICTING_SECRET_SENTINEL")) {
		t.Fatal("DB leaked conflicting preview")
	}
	replay := open("/events/stream?since="+start.EventID, key)
	waitLine(replay, marker.EventID)
	waitLine(replay, "PUBLIC_AFTER")
	replay.mu.Lock()
	replayBytes := replay.body.String()
	replay.mu.Unlock()
	merged := proto.CommandState{}
	for _, line := range strings.Split(replayBytes, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var event struct {
			Type  string             `json:"type"`
			State proto.CommandState `json:"state"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event); err != nil {
			t.Fatal(err)
		}
		if event.Type == proto.ActivityEvent {
			merged = proto.MergeCommandState(merged, event.State)
		}
	}
	if merged.Lifecycle != "ended" || merged.Outcome != "unknown" || !merged.Conflict {
		t.Fatal("replay did not preserve sticky conflict", merged)
	}
	cancel()
	<-replay.done
	select {
	case method := <-rpcErrors:
		t.Fatalf("unexpected fake AppServer RPC %s", method)
	default:
	}
}
