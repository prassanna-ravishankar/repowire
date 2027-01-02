package codexbridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/repowire/repowire/daemon-go/hooks"
	"github.com/repowire/repowire/daemon-go/proto"
)

func TestDeliveryUsesNativeThreadState(t *testing.T) {
	for _, test := range []struct{ name, activeTurn, want string }{
		{"active", "turn-1", "turn/steer"},
		{"idle", "", "turn/start"},
	} {
		t.Run(test.name, func(t *testing.T) { testDeliveryMethod(t, test.activeTurn, test.want) })
	}
}

func testDeliveryMethod(t *testing.T, activeTurn, want string) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	method := make(chan string, 1)
	appServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		var request map[string]any
		if wsjson.Read(ctx, conn, &request) == nil {
			method <- stringValue(request, "method")
			_ = wsjson.Write(ctx, conn, map[string]any{"id": request["id"], "result": map[string]any{"turnId": "turn-1"}})
		}
	}))
	defer appServer.Close()
	appConn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(appServer.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	b := &Bridge{ctx: ctx, app: appConn, pending: map[int64]chan rpcReply{}, threads: map[string]*threadPeer{}}
	go b.readApp(appConn)

	meshConn := make(chan *websocket.Conn, 1)
	meshServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err == nil {
			meshConn <- conn
		}
	}))
	defer meshServer.Close()
	meshClient, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(meshServer.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	serverConn := <-meshConn
	defer serverConn.CloseNow()

	p := &threadPeer{bridge: b, id: "thread-1", activeTurn: activeTurn}
	p.inject(ctx, meshClient, map[string]any{"type": "ask", "delivery_id": "delivery-1", "text": "review this"})
	select {
	case got := <-method:
		if got != want {
			t.Fatalf("method = %q, want %s", got, want)
		}
	case <-time.After(time.Second):
		t.Fatal("App Server received no delivery")
	}
	var ack map[string]any
	if err := wsjson.Read(ctx, serverConn, &ack); err != nil {
		t.Fatal(err)
	}
	if stringValue(ack, "status") != "accepted" || stringValue(ack, "delivery_id") != "delivery-1" {
		t.Fatalf("ack = %#v", ack)
	}
}

func TestThreadHelpers(t *testing.T) {
	thread := map[string]any{"turns": []any{map[string]any{"id": "done", "status": "completed"}, map[string]any{"id": "live", "status": "inProgress"}}}
	if got := activeTurn(thread); got != "live" {
		t.Fatalf("activeTurn = %q", got)
	}
	if got := safeName("a project/name"); got != "a-project-name" {
		t.Fatalf("safeName = %q", got)
	}
}

// The scan reads the server of the pane it finds (#1497).
func TestTheTmuxScanReadsItsPanesServer(t *testing.T) {
	const sock = "/tmp/tmux-1/default"
	out := "/work/repo\tmesh\t@7\t%1\t100\t" + sock + "\n"
	if got := parseTmuxPlacement(out, "100 1 /opt/codex\n", "/work/repo", proto.CircleBoundarySession); got.paneID != "%1" || got.socket != proto.CanonicalSocket(sock) {
		t.Fatalf("placement with its server = %+v", got)
	}
}

func TestTmuxPlacementRequiresOneMatchingCircle(t *testing.T) {
	out := "/work/repo\tmesh\t@7\t%1\t100\n/work/other\tother\t@8\t%2\t200\n"
	processes := "100 1 zsh\n101 100 node /usr/local/bin/codex\n200 1 zsh\n"
	if got := parseTmuxPlacement(out, processes, "/work/repo", proto.CircleBoundarySession); got.circle != "mesh" || got.paneID != "%1" {
		t.Fatalf("placement = %+v", got)
	}
	out += "/work/repo\tmesh\t@9\t%3\t300\n"
	processes += "300 1 /opt/codex\n"
	if got := parseTmuxPlacement(out, processes, "/work/repo", proto.CircleBoundarySession); got.circle != "mesh" || got.paneID != "" {
		t.Fatalf("same-circle placement = %+v", got)
	}
	out += "/work/repo\tother-mesh\t@10\t%4\t400\n"
	processes += "400 1 /opt/codex\n"
	if got := parseTmuxPlacement(out, processes, "/work/repo", proto.CircleBoundarySession); got.circle != "" || got.err == nil {
		t.Fatalf("ambiguous placement should fail loud, got %+v", got)
	}
}

func TestNativeDeliveryPreservesProvenanceAndImage(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	imagePath := home + "/.repowire/attachments/review.png"
	if err := os.MkdirAll(filepath.Dir(imagePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imagePath, []byte("image"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	requestCh := make(chan map[string]any, 1)
	appServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _ := websocket.Accept(w, r, nil)
		defer conn.CloseNow()
		var request map[string]any
		if wsjson.Read(ctx, conn, &request) == nil {
			requestCh <- request
			_ = wsjson.Write(ctx, conn, map[string]any{"id": request["id"], "result": map[string]any{}})
		}
	}))
	defer appServer.Close()
	appConn, _, _ := websocket.Dial(ctx, "ws"+strings.TrimPrefix(appServer.URL, "http"), nil)
	b := &Bridge{ctx: ctx, app: appConn, pending: map[int64]chan rpcReply{}, threads: map[string]*threadPeer{}}
	go b.readApp(appConn)
	p := &threadPeer{bridge: b, id: "thread-1"}
	p.inject(ctx, nil, map[string]any{
		"type": "ask", "from_peer": "reviewer", "to_peer": "owner", "correlation_id": "ask-1", "text": "review this\n↳ ack(\"ask-1\") or ack(\"ask-1\", \"reply\")",
		"attachments": []any{
			map[string]any{"path": imagePath, "filename": "review.png", "content_type": "image/png"},
			map[string]any{"path": "/etc/passwd", "filename": "unsafe.png", "content_type": "image/png"},
			map[string]any{"url": "https://example.test/image.png", "filename": "remote.png", "content_type": "image/png"},
		},
	})
	request := <-requestCh
	params, _ := request["params"].(map[string]any)
	input, _ := params["input"].([]any)
	if len(input) != 2 {
		t.Fatalf("native input count = %d, want trusted text + one daemon-owned image", len(input))
	}
	textInput, _ := input[0].(map[string]any)
	text := stringValue(textInput, "text")
	if !strings.Contains(text, `<peer-message from="@reviewer" to="@owner" type="ask" correlation-id="ask-1">`) || !strings.Contains(text, `ack(&#34;ask-1&#34;)`) || strings.Count(text, "ack(") != 2 {
		t.Fatalf("delivery text = %q", text)
	}
	imageInput, _ := input[1].(map[string]any)
	if stringValue(imageInput, "type") != "localImage" || stringValue(imageInput, "path") != imagePath {
		t.Fatalf("image input = %#v", imageInput)
	}
}

func TestCompletedToolCallSummary(t *testing.T) {
	call := completedToolCall(map[string]any{"type": "mcpToolCall", "server": "repowire", "tool": "ack", "arguments": map[string]any{"correlation_id": "ask-1"}})
	if call["name"] != "repowire__ack" || !strings.Contains(call["input"], "ask-1") {
		t.Fatalf("tool call = %#v", call)
	}
}

func TestTurnCompletedBackfillsItemsWithoutDuplicates(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	posted := make(chan map[string]any, 3)
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "peer-1", "description": "testing turn capture"})
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		posted <- body
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer daemon.Close()
	b := &Bridge{ctx: context.Background(), pending: map[int64]chan rpcReply{}, threads: map[string]*threadPeer{}, daemonHTTP: daemon.URL}
	p := &threadPeer{
		bridge: b, id: "thread-1", cwd: cwd, peerID: "peer-1", displayName: "repo",
		toolCalls: map[string][]map[string]string{}, seenItems: map[string]map[string]bool{},
	}
	b.threads[p.id] = p
	user := map[string]any{"id": "user-1", "type": "userMessage", "content": []any{map[string]any{"type": "text", "text": "check identity"}}}
	b.handleNotification("item/completed", map[string]any{"threadId": p.id, "turnId": "turn-1", "item": user})
	b.handleNotification("turn/completed", map[string]any{"threadId": p.id, "turn": map[string]any{
		"id": "turn-1", "items": []any{
			user,
			map[string]any{"id": "tool-1", "type": "mcpToolCall", "server": "repowire", "tool": "whoami", "arguments": map[string]any{}},
			map[string]any{"id": "agent-1", "type": "agentMessage", "text": "peer-1"},
		},
	}})
	first, second := <-posted, <-posted
	if first["role"] != "user" || second["role"] != "assistant" {
		t.Fatalf("posted roles = %v, %v", first["role"], second["role"])
	}
	calls, _ := second["tool_calls"].([]any)
	if len(calls) != 1 {
		t.Fatalf("assistant tool calls = %#v", second["tool_calls"])
	}
	select {
	case duplicate := <-posted:
		t.Fatalf("duplicate chat item: %#v", duplicate)
	case <-time.After(50 * time.Millisecond):
	}
	if matches, _ := filepath.Glob(filepath.Join(os.Getenv("HOME"), ".cache", "repowire", "handoffs", "*.json")); len(matches) != 0 {
		t.Fatalf("a finished turn wrote a handoff: %v", matches)
	}
}

func TestMeshContextUsesHistoryInjectionOnce(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	requests := make(chan map[string]any, 2)
	appServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _ := websocket.Accept(w, r, nil)
		defer conn.CloseNow()
		for {
			var request map[string]any
			if wsjson.Read(ctx, conn, &request) != nil {
				return
			}
			requests <- request
			_ = wsjson.Write(ctx, conn, map[string]any{"id": request["id"], "result": map[string]any{}})
		}
	}))
	defer appServer.Close()
	appConn, _, _ := websocket.Dial(ctx, "ws"+strings.TrimPrefix(appServer.URL, "http"), nil)
	peerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"peers": []any{map[string]any{
			"peer_id": "repow-native", "display_name": "repo", "circle": "mesh", "backend": "codex", "role": "agent", "path": "/work/repo", "status": "online",
		}}})
	}))
	defer peerServer.Close()
	b := &Bridge{ctx: ctx, app: appConn, pending: map[int64]chan rpcReply{}, threads: map[string]*threadPeer{}, daemonHTTP: peerServer.URL}
	go b.readApp(appConn)
	p := &threadPeer{bridge: b, id: "thread-context", cwd: "/work/repo", circle: "mesh", circleSrc: "fallback", role: "agent", peerID: "repow-native", displayName: "repo"}
	if err := p.ensureContext(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.ensureContext(ctx); err != nil {
		t.Fatal(err)
	}
	request := <-requests
	if stringValue(request, "method") != "thread/inject_items" {
		t.Fatalf("method = %q", stringValue(request, "method"))
	}
	params, _ := request["params"].(map[string]any)
	items, _ := params["items"].([]any)
	item, _ := items[0].(map[string]any)
	if stringValue(item, "role") != "developer" {
		t.Fatalf("injected item = %#v", item)
	}
	select {
	case duplicate := <-requests:
		t.Fatalf("duplicate context injection: %#v", duplicate)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestAppServerResponseOverDefaultWebSocketLimit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	appServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _ := websocket.Accept(w, r, nil)
		defer conn.CloseNow()
		var request map[string]any
		if wsjson.Read(ctx, conn, &request) == nil {
			_ = wsjson.Write(ctx, conn, map[string]any{
				"id": request["id"], "result": map[string]any{"payload": strings.Repeat("x", 64<<10)},
			})
		}
	}))
	defer appServer.Close()
	appConn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(appServer.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer appConn.CloseNow()
	b := &Bridge{ctx: ctx, app: appConn, pending: map[int64]chan rpcReply{}, threads: map[string]*threadPeer{}}
	go b.readApp(appConn)
	result, err := b.call(ctx, "thread/read", map[string]any{"threadId": "large"})
	if err != nil || len(result) < 64<<10 {
		t.Fatalf("large App Server response: bytes=%d err=%v", len(result), err)
	}
}

func TestStatusChangeDiscoversResumedThread(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	read := make(chan map[string]any, 1)
	appServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _ := websocket.Accept(w, r, nil)
		defer conn.CloseNow()
		var request map[string]any
		if wsjson.Read(ctx, conn, &request) == nil {
			params, _ := request["params"].(map[string]any)
			read <- params
			_ = wsjson.Write(ctx, conn, map[string]any{"id": request["id"], "result": map[string]any{"thread": map[string]any{
				"id": "thread-resumed", "cwd": "/missing/thread-worktree", "status": map[string]any{"type": "idle"},
			}}})
		}
	}))
	defer appServer.Close()
	appConn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(appServer.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	b := &Bridge{ctx: ctx, app: appConn, pending: map[int64]chan rpcReply{}, threads: map[string]*threadPeer{}}
	go b.readApp(appConn)
	b.handleNotification("thread/status/changed", map[string]any{"threadId": "thread-resumed", "status": map[string]any{"type": "idle"}})

	var params map[string]any
	select {
	case params = <-read:
	case <-time.After(time.Second):
		t.Fatal("thread/status/changed did not trigger thread/read")
	}
	if params["threadId"] != "thread-resumed" || params["includeTurns"] != nil {
		t.Fatalf("thread/read params = %#v", params)
	}
	deadline := time.Now().Add(time.Second)
	for b.thread("thread-resumed") == nil && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if b.thread("thread-resumed") == nil {
		t.Fatal("resumed thread was not discovered")
	}
}

func TestRegisterRestoresThreadIdentityFromBirthCertificate(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	threadID, cwd := "thread-resumed", t.TempDir()
	cert := map[string]any{
		"nonce": "proof", "peer_id": "repow-stable", "display_name": "repo-codex",
		"backend": "codex", "project_path": cwd, "runtime_session_id": threadID,
		"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano),
	}
	if err := hooks.WriteRuntimeIdentity("codex", threadID, map[string]any{"birth_certificate": cert}); err != nil {
		t.Fatal(err)
	}
	cached := cachedBirthCertificate("codex", threadID)
	if cached == nil {
		t.Fatal("valid thread certificate was not loaded")
	}

	var registered map[string]any
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/peers/identity/validate":
			_ = json.NewEncoder(w).Encode(map[string]any{"peer": map[string]any{
				"peer_id": "repow-stable", "display_name": "repo-codex", "circle": "correct", "role": "orchestrator",
			}})
		case "/peers":
			_ = json.NewDecoder(r.Body).Decode(&registered)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"peer_id": "repow-stable", "display_name": "repo-codex", "circle": "correct", "role": "orchestrator",
				"birth_certificate": cert,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer daemon.Close()

	p := &threadPeer{
		bridge: &Bridge{daemonHTTP: daemon.URL}, id: threadID, cwd: cwd,
		circle: "guessed", role: "agent", hintedID: "repow-stale", birthCert: cached,
	}
	if err := p.register(context.Background()); err != nil {
		t.Fatal(err)
	}
	if registered["peer_id"] != "repow-stable" || registered["circle"] != "correct" || registered["role"] != "orchestrator" {
		t.Fatalf("registration did not use validated identity: %#v", registered)
	}
}

func TestRegisterKeepsFreshTmuxCircleWhenRestoringIdentity(t *testing.T) {
	threadID, cwd := "thread-moved", t.TempDir()
	cert := map[string]any{
		"nonce": "proof", "peer_id": "repow-stable", "display_name": "repo-codex",
		"backend": "codex", "project_path": cwd, "runtime_session_id": threadID,
		"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano),
	}
	var registered map[string]any
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/peers/identity/validate":
			_ = json.NewEncoder(w).Encode(map[string]any{"peer": map[string]any{
				"peer_id": "repow-stable", "display_name": "repo-codex", "circle": "old", "role": "agent",
			}})
		case "/peers":
			_ = json.NewDecoder(r.Body).Decode(&registered)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"peer_id": "repow-stable", "display_name": "repo-codex", "circle": "new", "role": "agent",
			})
		}
	}))
	defer daemon.Close()
	p := &threadPeer{
		bridge: &Bridge{daemonHTTP: daemon.URL}, id: threadID, cwd: cwd,
		circle: "new", circleSrc: "tmux", role: "agent", hintedPane: "%42", birthCert: cert,
	}
	if err := p.register(context.Background()); err != nil {
		t.Fatal(err)
	}
	if registered["circle"] != "new" || registered["circle_source"] != "tmux" {
		t.Fatalf("registration placement = %#v", registered)
	}
	if registered["pane_id"] != "%42" {
		t.Fatalf("registration pane_id = %#v, want %%42", registered["pane_id"])
	}
}

func TestRegisterRetiredClaimFallsBackToBirthCertificate(t *testing.T) {
	threadID, cwd := "thread-live", t.TempDir()
	cert := map[string]any{
		"nonce": "proof", "peer_id": "repow-stable", "display_name": "repo-codex",
		"backend": "codex", "project_path": cwd, "runtime_session_id": threadID,
		"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano),
	}
	registerCalls := 0
	validateCalls := 0
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/peers/identity/validate":
			validateCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{"peer": map[string]any{
				"peer_id": "repow-stable", "display_name": "repo-codex", "circle": "0", "role": "agent",
			}})
		case "/peers":
			registerCalls++
			if registerCalls == 1 {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"detail": "peer: retired peer_id cannot be reclaimed without a live agent"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"peer_id": "repow-stable", "display_name": "repo-codex", "circle": "0", "role": "agent",
				"birth_certificate": cert,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer daemon.Close()

	p := &threadPeer{
		bridge: &Bridge{daemonHTTP: daemon.URL}, id: threadID, cwd: cwd,
		circle: "0", role: "agent", peerID: "repow-stable", displayName: "repo-codex", birthCert: cert,
	}
	if err := p.register(context.Background()); err == nil {
		t.Fatal("first retired registration unexpectedly succeeded")
	}
	if p.peerID != "" {
		t.Fatalf("retired in-memory claim was not cleared: %q", p.peerID)
	}
	if err := p.register(context.Background()); err != nil {
		t.Fatalf("certified retry: %v", err)
	}
	if validateCalls != 1 || registerCalls != 2 {
		t.Fatalf("validate calls=%d register calls=%d, want 1 and 2", validateCalls, registerCalls)
	}
	if p.peerID != "repow-stable" {
		t.Fatalf("recovered peer_id = %q", p.peerID)
	}
}

func TestBridgeWaitsForSharedAppServerAndReconnects(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	connections := make(chan int32, 2)
	var accepted atomic.Int32
	appServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _ := websocket.Accept(w, r, nil)
		defer conn.CloseNow()
		n := accepted.Add(1)
		connections <- n
		for {
			var request map[string]any
			if wsjson.Read(ctx, conn, &request) != nil {
				return
			}
			id, hasID := request["id"]
			if !hasID {
				continue
			}
			result := map[string]any{}
			if stringValue(request, "method") == "thread/loaded/list" {
				result["data"] = []string{}
			}
			_ = wsjson.Write(ctx, conn, map[string]any{"id": id, "result": result})
			if n == 1 && stringValue(request, "method") == "thread/loaded/list" {
				_ = conn.Close(websocket.StatusInternalError, "test bridge failure")
				return
			}
		}
	}))
	defer appServer.Close()

	var connects atomic.Int32
	connect := func(ctx context.Context) (*websocket.Conn, error) {
		if connects.Add(1) == 1 {
			return nil, errors.New("no shared App Server yet")
		}
		conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(appServer.URL, "http"), nil)
		return conn, err
	}
	b := &Bridge{ctx: ctx, version: "test", pending: map[int64]chan rpcReply{}, threads: map[string]*threadPeer{}}
	done := make(chan error, 1)
	go func() { done <- b.runAppServer(connect) }()
	for range 2 {
		select {
		case <-connections:
		case <-time.After(2 * time.Second):
			t.Fatal("bridge did not reconnect")
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("bridge did not stop")
	}
}

// writeRestartHint queues the spawn hint a peer restart leaves for peerID.
func writeRestartHint(t *testing.T, cwd, peerID, pane string, server ...string) {
	t.Helper()
	abs, _ := filepath.EvalSymlinks(cwd) // the daemon keys hints by the resolved path
	sum := sha256.Sum256([]byte(abs + "::codex"))
	dir := filepath.Join(os.Getenv("HOME"), ".cache", "repowire", "spawn-hints")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, hex.EncodeToString(sum[:])[:16]+".json")
	var queue []map[string]any
	if raw, err := os.ReadFile(target); err == nil {
		_ = json.Unmarshal(raw, &queue)
	}
	raw, _ := json.Marshal(append(queue, map[string]any{
		"path": abs, "backend": "codex", "circle": "mesh", "pane_id": pane, "peer_id": peerID,
		"ts": float64(time.Now().Unix()), "tmux_socket": strings.Join(server, ""),
	}))
	if err := os.WriteFile(target, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// paneCheckingDaemon rejects a dead pane the way verifiedPaneIdentity does and
// records each registration body.
func paneCheckingDaemon(t *testing.T, deadPane string, bodies *[]map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/peers" {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		*bodies = append(*bodies, body)
		if body["pane_id"] == deadPane {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"detail":"pane-backed runtime registration rejected: pane_not_live"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-stable", "display_name": "repo-codex", "circle": "mesh", "role": "agent"})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Smoke step 9: after a restart the bridge re-registers the still-loaded
// thread. It must use the restart's spawn hint (the new pane), not the pane
// the thread was born in.
func TestRegisterMovesToTheRestartHintPane(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	writeRestartHint(t, cwd, "repow-other", "%77")
	writeRestartHint(t, cwd, "repow-stable", "%92")
	var bodies []map[string]any
	daemon := paneCheckingDaemon(t, "%91", &bodies)
	stubTmuxPlacement(t, tmuxPlacement{session: "1", windowID: "@65", paneID: "%92", panePID: 4242})
	p := &threadPeer{bridge: &Bridge{daemonHTTP: daemon.URL}, id: "thread-1", cwd: cwd, circle: "mesh", role: "agent", peerID: "repow-stable", hintedPane: "%91", tmux: map[string]any{"pane_id": "%91"}}

	if err := p.register(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 1 || bodies[0]["pane_id"] != "%92" {
		t.Fatalf("registrations = %#v, want one with the hint's pane %%92", bodies)
	}
	if evidence := registeredTmuxEvidence(bodies[0]); stringValue(evidence, "pane_id") != "%92" {
		t.Fatalf("tmux_evidence = %#v, want the new pane's", evidence)
	}
	if left := hooks.ConsumeSpawnHintFor(cwd, "codex", "repow-other"); stringValue(left, "pane_id") != "%77" {
		t.Fatalf("the hint addressed to another peer must stay queued, got %#v", left)
	}
}

// Without a hint, a dead pane is dropped after one rejection instead of being
// retried forever.
func TestRegisterDropsADeadPaneInsteadOfRetryingIt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var bodies []map[string]any
	daemon := paneCheckingDaemon(t, "%91", &bodies)
	stubTmuxPlacement(t, tmuxPlacement{})
	p := &threadPeer{bridge: &Bridge{daemonHTTP: daemon.URL}, id: "thread-1", cwd: t.TempDir(), circle: "mesh", role: "agent", peerID: "repow-stable", hintedPane: "%91", hintedServer: "/tmp/tmux-1/default", tmux: map[string]any{"pane_id": "%91"}}

	if err := p.register(context.Background()); err == nil {
		t.Fatal("the first attempt with the dead pane must fail")
	}
	if err := p.register(context.Background()); err != nil {
		t.Fatalf("second attempt: %v", err)
	}
	if len(bodies) != 2 || bodies[1]["pane_id"] != nil || bodies[1]["tmux_socket"] != nil {
		t.Fatalf("registrations = %#v, want the retry without a pane or its server", bodies)
	}
	if evidence := registeredTmuxEvidence(bodies[1]); evidence != nil {
		t.Fatalf("the retry still carries the dead pane's tmux_evidence %#v", evidence)
	}
}

func stubTmuxPlacement(t *testing.T, placement tmuxPlacement) {
	t.Helper()
	previous := threadTmuxPlacement
	threadTmuxPlacement = func(string, proto.CircleBoundary) tmuxPlacement { return placement }
	t.Cleanup(func() { threadTmuxPlacement = previous })
}

func registeredTmuxEvidence(body map[string]any) map[string]any {
	metadata, _ := body["metadata"].(map[string]any)
	evidence, _ := metadata["tmux_evidence"].(map[string]any)
	return evidence
}

// #494: a connected thread never re-registers, so its birth certificate is
// renewed at turn start once past half its lifetime, including after it has
// expired. A fresh certificate is left alone.
func TestTurnStartRenewsAgedBirthCertificate(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	threadID, cwd := "thread-long-lived", t.TempDir()
	certAt := func(issued time.Time) map[string]any {
		return map[string]any{
			"nonce": "n-" + issued.Format(time.RFC3339Nano), "peer_id": "repow-stable", "display_name": "repo-codex",
			"backend": "codex", "project_path": cwd, "runtime_session_id": threadID,
			"issued_at":  issued.UTC().Format(time.RFC3339Nano),
			"expires_at": issued.Add(24 * time.Hour).UTC().Format(time.RFC3339Nano),
		}
	}
	fresh := certAt(time.Now())
	var (
		mu       sync.Mutex
		renewals []map[string]any
	)
	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(renewals)
	}
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/peers/identity/renew" {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		renewals = append(renewals, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "birth_certificate": fresh})
	}))
	defer daemon.Close()

	b := &Bridge{ctx: context.Background(), daemonHTTP: daemon.URL, threads: map[string]*threadPeer{}}
	old := certAt(time.Now().Add(-25 * time.Hour))
	p := &threadPeer{bridge: b, id: threadID, cwd: cwd, birthCert: old, peerID: "repow-stable"}
	b.threads[threadID] = p

	p.renewCertificate() // the turn/started handler runs this asynchronously
	if count() != 1 {
		t.Fatalf("expired certificate: %d renew requests, want 1", count())
	}
	sent, _ := renewals[0]["birth_certificate"].(map[string]any)
	if sent["nonce"] != old["nonce"] || renewals[0]["backend"] != "codex" || renewals[0]["path"] != cwd {
		t.Fatalf("renew request = %#v", renewals[0])
	}
	if got := cachedBirthCertificate("codex", threadID); got == nil || got["nonce"] != fresh["nonce"] {
		t.Fatalf("renewed certificate not persisted for the MCP shim: %#v", got)
	}
	p.mu.Lock()
	inMemory := p.birthCert["nonce"]
	p.mu.Unlock()
	if inMemory != fresh["nonce"] {
		t.Fatalf("bridge kept the old certificate in memory: %v", inMemory)
	}

	p.renewCertificate()
	if count() != 1 {
		t.Fatalf("fresh certificate was renewed again (%d requests)", count())
	}

	// The notification path triggers it.
	p.mu.Lock()
	p.birthCert = certAt(time.Now().Add(-13 * time.Hour))
	p.mu.Unlock()
	b.handleNotification("turn/started", map[string]any{"threadId": threadID, "turn": map[string]any{"id": "turn-1"}})
	deadline := time.Now().Add(2 * time.Second)
	for count() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := count(); n != 2 {
		t.Fatalf("turn/started past half-life: %d renew requests, want 2", n)
	}
}

// A renewed certificate that cannot be cached for the shim is not adopted, so
// the next turn retries instead of waiting out another half-life.
func TestRenewalRetriesWhenCacheWriteFails(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	threadID, cwd := "thread-unwritable", t.TempDir()
	issued := time.Now().Add(-25 * time.Hour)
	old := map[string]any{"nonce": "old", "peer_id": "repow-stable", "backend": "codex", "project_path": cwd,
		"runtime_session_id": threadID, "issued_at": issued.UTC().Format(time.RFC3339Nano),
		"expires_at": issued.Add(24 * time.Hour).UTC().Format(time.RFC3339Nano)}
	var renewals atomic.Int32
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		renewals.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "birth_certificate": map[string]any{"nonce": "new",
			"issued_at": time.Now().UTC().Format(time.RFC3339Nano), "expires_at": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339Nano)}})
	}))
	defer daemon.Close()
	cache := filepath.Join(home, ".cache", "repowire", "runtime-identities")
	if err := os.MkdirAll(cache, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cache, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cache, 0o700) })

	p := &threadPeer{bridge: &Bridge{ctx: context.Background(), daemonHTTP: daemon.URL}, id: threadID, cwd: cwd, birthCert: old}
	p.renewCertificate()
	if p.birthCert["nonce"] != "old" {
		t.Fatalf("adopted a certificate the shim cannot read: %v", p.birthCert["nonce"])
	}
	if err := os.Chmod(cache, 0o700); err != nil {
		t.Fatal(err)
	}
	p.renewCertificate()
	if renewals.Load() != 2 || p.birthCert["nonce"] != "new" {
		t.Fatalf("retry: renewals=%d nonce=%v", renewals.Load(), p.birthCert["nonce"])
	}
}

// #530: a thread whose peer was killed stays off the mesh. The daemon refuses
// its claim with peer_closed; the bridge interrupts the thread's turn,
// unsubscribes, and ignores rediscovery until the thread is resumed (goes active
// again), when it rejoins under a fresh identity instead of the closed one.
func TestKilledThreadIsEndedAndNotReRegistered(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubTmuxPlacement(t, tmuxPlacement{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	threadID, cwd := "thread-killed", t.TempDir()
	cert := map[string]any{
		"nonce": "proof", "peer_id": "repow-closed", "display_name": "repo-codex",
		"backend": "codex", "project_path": cwd, "runtime_session_id": threadID,
		"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano),
	}
	if err := hooks.WriteRuntimeIdentity("codex", threadID, map[string]any{"birth_certificate": cert, "mesh_context_injected": true}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var appCalls []string
	var registrations []map[string]any
	var failNextRead atomic.Bool
	appServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _ := websocket.Accept(w, r, nil)
		defer conn.CloseNow()
		for {
			var request map[string]any
			if wsjson.Read(ctx, conn, &request) != nil {
				return
			}
			method, _ := request["method"].(string)
			params, _ := request["params"].(map[string]any)
			mu.Lock()
			appCalls = append(appCalls, method+" "+stringValue(params, "turnId"))
			mu.Unlock()
			result := map[string]any{}
			if method == "thread/read" && failNextRead.CompareAndSwap(true, false) {
				_ = wsjson.Write(ctx, conn, map[string]any{"id": request["id"], "error": map[string]any{"code": -32603, "message": "transient"}})
				continue
			}
			if method == "thread/read" {
				result["thread"] = map[string]any{"id": threadID, "cwd": cwd, "status": map[string]any{"type": "active"}}
			}
			_ = wsjson.Write(ctx, conn, map[string]any{"id": request["id"], "result": result})
		}
	}))
	defer appServer.Close()
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/peers/identity/validate":
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"detail": "Runtime identity certificate could not rehydrate peer: peer: peer_closed: an operator closed this peer_id"})
		case "/peers":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			registrations = append(registrations, body)
			mu.Unlock()
			if body["peer_id"] != nil {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"detail": "peer: peer_closed: an operator closed this peer_id"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-fresh", "display_name": "repo-codex", "circle": "0", "role": "agent"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer daemon.Close()

	appConn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(appServer.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	b := &Bridge{ctx: ctx, app: appConn, pending: map[int64]chan rpcReply{}, threads: map[string]*threadPeer{}, daemonHTTP: daemon.URL}
	go b.readApp(appConn)
	b.ensureThread(map[string]any{"id": threadID, "cwd": cwd, "status": map[string]any{"type": "active"},
		"turns": []any{map[string]any{"id": "turn-1", "status": "inProgress"}}})

	waitFor := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				mu.Lock()
				defer mu.Unlock()
				t.Fatalf("%s; app calls %v, registrations %v", what, appCalls, registrations)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	called := func(call string) bool {
		mu.Lock()
		defer mu.Unlock()
		return slicesContains(appCalls, call)
	}
	waitFor("killed thread was not interrupted and unsubscribed", func() bool {
		return called("turn/interrupt turn-1") && called("thread/unsubscribe ") && b.thread(threadID) == nil
	})

	b.handleNotification("thread/status/changed", map[string]any{"threadId": threadID, "status": map[string]any{"type": "idle"}})
	time.Sleep(100 * time.Millisecond)
	if called("thread/read ") || b.thread(threadID) != nil {
		t.Fatal("an idle status change rediscovered the killed thread")
	}

	// The resumed thread's first read fails; the idle notification that follows
	// must still register it fresh, not through the closed identity.
	failNextRead.Store(true)
	b.handleNotification("thread/status/changed", map[string]any{"threadId": threadID, "status": map[string]any{"type": "active"}})
	waitFor("the failed read was not attempted", func() bool { return !failNextRead.Load() })
	b.handleNotification("thread/status/changed", map[string]any{"threadId": threadID, "status": map[string]any{"type": "idle"}})
	waitFor("a resumed thread did not rejoin under a fresh identity", func() bool {
		p := b.thread(threadID)
		if p == nil {
			return false
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.peerID == "repow-fresh"
	})
	mu.Lock()
	unsubscribes := 0
	for _, call := range appCalls {
		if call == "thread/unsubscribe " {
			unsubscribes++
		}
	}
	mu.Unlock()
	if unsubscribes != 1 {
		t.Fatalf("thread ended %d times; the resumed runtime must not be ended again", unsubscribes)
	}
	if closed, _ := hooks.ReadRuntimeIdentity("codex", threadID)["mesh_closed"].(bool); closed {
		t.Fatal("the closed marker survived the thread's fresh registration")
	}
}

func slicesContains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// #530: the closed marker is durable, so a restarted bridge keeps a killed
// thread off the mesh even once its birth certificate has expired.
func TestRestartedBridgeKeepsKilledThreadOffTheMesh(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubTmuxPlacement(t, tmuxPlacement{})
	threadID, cwd := "thread-killed-earlier", t.TempDir()
	if err := hooks.WriteRuntimeIdentity("codex", threadID, map[string]any{"mesh_closed": true}); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-resurrected", "display_name": "repo-codex", "circle": "0", "role": "agent"})
	}))
	defer daemon.Close()
	b := &Bridge{ctx: context.Background(), pending: map[int64]chan rpcReply{}, threads: map[string]*threadPeer{}, daemonHTTP: daemon.URL}
	b.ensureThread(map[string]any{"id": threadID, "cwd": cwd, "status": map[string]any{"type": "idle"}})
	time.Sleep(100 * time.Millisecond)
	if b.thread(threadID) != nil || calls.Load() != 0 {
		t.Fatalf("killed thread came back after a bridge restart (daemon calls %d)", calls.Load())
	}
	if fresh, ok := b.reopenClosed(threadID, false); ok || fresh {
		t.Fatal("an idle status change reopened a killed thread")
	}
}

// #530: a resume seen while a killed thread is still being torn down waits for
// the teardown, so the old teardown's marker and unsubscribe cannot land on the
// resumed registration.
func TestResumeDuringTeardownWaitsForIt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stubTmuxPlacement(t, tmuxPlacement{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	threadID, cwd := "thread-resumed-mid-kill", t.TempDir()
	// The cached certificate names the closed peer, so its claim is refused.
	if err := hooks.WriteRuntimeIdentity("codex", threadID, map[string]any{"mesh_context_injected": true, "birth_certificate": map[string]any{
		"nonce": "proof", "peer_id": "repow-closed", "runtime_session_id": threadID,
		"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano),
	}}); err != nil {
		t.Fatal(err)
	}
	unsubscribing, release := make(chan struct{}), make(chan struct{})
	var reads atomic.Int32
	appServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _ := websocket.Accept(w, r, nil)
		defer conn.CloseNow()
		var writeMu sync.Mutex
		for {
			var request map[string]any
			if wsjson.Read(ctx, conn, &request) != nil {
				return
			}
			go func(request map[string]any) {
				result := map[string]any{}
				switch request["method"] {
				case "thread/unsubscribe":
					close(unsubscribing)
					<-release
				case "thread/read":
					reads.Add(1)
					result["thread"] = map[string]any{"id": threadID, "cwd": cwd, "status": map[string]any{"type": "active"}}
				}
				writeMu.Lock()
				defer writeMu.Unlock()
				_ = wsjson.Write(ctx, conn, map[string]any{"id": request["id"], "result": result})
			}(request)
		}
	}))
	defer appServer.Close()
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["peer_id"] != nil || r.URL.Path == "/peers/identity/validate" {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"detail": "peer: peer_closed: an operator closed this peer_id"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-fresh", "display_name": "repo-codex", "circle": "0", "role": "agent"})
	}))
	defer daemon.Close()
	appConn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(appServer.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	b := &Bridge{ctx: ctx, app: appConn, pending: map[int64]chan rpcReply{}, threads: map[string]*threadPeer{}, daemonHTTP: daemon.URL}
	go b.readApp(appConn)
	b.ensureThread(map[string]any{"id": threadID, "cwd": cwd, "status": map[string]any{"type": "idle"}})

	select {
	case <-unsubscribing:
	case <-time.After(2 * time.Second):
		t.Fatal("teardown never unsubscribed")
	}
	b.handleNotification("thread/status/changed", map[string]any{"threadId": threadID, "status": map[string]any{"type": "active"}})
	time.Sleep(100 * time.Millisecond)
	if reads.Load() != 0 || b.thread(threadID) != nil {
		t.Fatal("the resume was acted on before the teardown finished")
	}
	close(release)

	deadline := time.Now().Add(2 * time.Second)
	for {
		if p := b.thread(threadID); p != nil {
			p.mu.Lock()
			id := p.peerID
			p.mu.Unlock()
			if id == "repow-fresh" {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the resumed thread did not rejoin after the teardown")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if closed, _ := hooks.ReadRuntimeIdentity("codex", threadID)["mesh_closed"].(bool); closed {
		t.Fatal("the old teardown's closed marker outlived the resumed registration")
	}
}

// A multi-agent v2 sub-agent refuses direct input. Once refused, the bridge
// stops injecting into it: a reconnect sends nothing (#981), and a later
// explicit runtime verdict that it accepts input lets the context through.
func TestMeshContextSkipsThreadsThatRefuseDirectInput(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	requests := make(chan map[string]any, 4)
	var deny atomic.Bool
	deny.Store(true)
	appServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _ := websocket.Accept(w, r, nil)
		defer conn.CloseNow()
		for {
			var request map[string]any
			if wsjson.Read(ctx, conn, &request) != nil {
				return
			}
			requests <- request
			if deny.Load() {
				_ = wsjson.Write(ctx, conn, map[string]any{"id": request["id"], "error": map[string]any{"code": -32600, "message": directInputDenied}})
				continue
			}
			_ = wsjson.Write(ctx, conn, map[string]any{"id": request["id"], "result": map[string]any{}})
		}
	}))
	defer appServer.Close()
	appConn, _, _ := websocket.Dial(ctx, "ws"+strings.TrimPrefix(appServer.URL, "http"), nil)
	peerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"peers": []any{map[string]any{"peer_id": "repow-sub", "display_name": "sub", "status": "online"}}})
	}))
	defer peerServer.Close()
	b := &Bridge{ctx: ctx, app: appConn, pending: map[int64]chan rpcReply{}, threads: map[string]*threadPeer{}, daemonHTTP: peerServer.URL}
	go b.readApp(appConn)
	p := &threadPeer{bridge: b, id: "thread-sub", cwd: "/work/repo", circle: "mesh", circleSrc: "fallback", role: "agent", peerID: "repow-sub", displayName: "sub"}

	// First connect: the runtime refuses, and the thread is demoted.
	err := p.ensureContext(ctx)
	if err == nil || !strings.Contains(err.Error(), directInputDenied) {
		t.Fatalf("first inject err = %v", err)
	}
	<-requests
	p.demoteIfDenied(ctx, err)

	// Reconnects: nothing is sent to a refusing thread.
	for i := 0; i < 3; i++ {
		if err := p.ensureContext(ctx); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case again := <-requests:
		t.Fatalf("injected into a refusing thread: %#v", again)
	case <-time.After(50 * time.Millisecond):
	}

	// The runtime later says it accepts input: the context goes in once.
	deny.Store(false)
	p.reclassify(map[string]any{"canAcceptDirectInput": true})
	if err := p.ensureContext(ctx); err != nil {
		t.Fatal(err)
	}
	if request := <-requests; stringValue(request, "method") != "thread/inject_items" {
		t.Fatalf("method = %q", stringValue(request, "method"))
	}
}

// A thread's turn is reported the same way on every (re)connect and every
// change: a daemon that restarted mid-turn hears working and reminds at the
// turn's end (#1019).
func TestTurnReport(t *testing.T) {
	if got := turnReport(true); got["status"] != "busy" || got["turn_state"] != "working" || got["type"] != "status" {
		t.Fatalf("busy = %v", got)
	}
	if got := turnReport(false); got["status"] != "online" || got["turn_state"] != "idle" {
		t.Fatalf("idle = %v", got)
	}
}

// A spawn hint names its place's server (a rex endpoint here), and the
// bridge registers the place on it: destructive proof finds a place only on
// a known server.
func TestRegisterNamesTheHintedPlacesServer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	const block, server = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac", "unix:///run/rex/server.sock"
	writeRestartHint(t, cwd, "repow-stable", block, server)
	var bodies []map[string]any
	daemon := paneCheckingDaemon(t, "%91", &bodies)
	stubTmuxPlacement(t, tmuxPlacement{})
	p := &threadPeer{bridge: &Bridge{daemonHTTP: daemon.URL}, id: "thread-1", cwd: cwd, circle: "mesh", role: "agent", peerID: "repow-stable"}
	if err := p.register(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 1 || bodies[0]["pane_id"] != block || bodies[0]["tmux_socket"] != server {
		t.Fatalf("registrations = %#v, want the block on its server", bodies)
	}
}

// writeSpawnHint queues a fresh spawn's hint (no peer id) for pane on server.
func writeSpawnHint(t *testing.T, cwd, pane, circle string, server ...string) {
	t.Helper()
	abs, _ := filepath.EvalSymlinks(cwd) // the daemon keys hints by the resolved path
	sum := sha256.Sum256([]byte(abs + "::codex"))
	target := filepath.Join(os.Getenv("HOME"), ".cache", "repowire", "spawn-hints", hex.EncodeToString(sum[:])[:16]+".json")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	var queue []map[string]any
	if raw, err := os.ReadFile(target); err == nil {
		_ = json.Unmarshal(raw, &queue)
	}
	raw, _ := json.Marshal(append(queue, map[string]any{
		"path": abs, "backend": "codex", "circle": circle, "pane_id": pane, "pending_first_turn": true, "ts": float64(time.Now().Unix()),
		"tmux_socket": strings.Join(server, ""),
	}))
	if err := os.WriteFile(target, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// discoveredThread runs addThread on a bridge whose context is already over,
// so the thread's mesh loop ends at once and only discovery is observed.
func discoveredThread(t *testing.T, id, cwd string) *threadPeer {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b := &Bridge{ctx: ctx, pending: map[int64]chan rpcReply{}, threads: map[string]*threadPeer{}}
	b.addThread(map[string]any{"id": id, "cwd": cwd, "threadSource": "user"}, false)
	p := b.thread(id)
	if p == nil {
		t.Fatalf("thread %s was not discovered", id)
	}
	return p
}

// #1531: two spawns into one path within the hints' lifetime. The first
// spawn's pane is gone; the thread in the second spawn's pane takes that
// pane's hint, so it registers from its pane and its opening message (held by
// pane) reaches it. Before, it took the oldest hint, whose pane the daemon
// refused, and registered with no pane at all.
func TestADiscoveredThreadTakesItsOwnPanesSpawnHint(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	writeSpawnHint(t, cwd, "%22", "first", "/tmp/tmux-1/default")
	writeSpawnHint(t, cwd, "%24", "second", "/tmp/tmux-1/default")
	stubTmuxPlacement(t, tmuxPlacement{circle: "tmux-circle", session: "1", windowID: "@9", paneID: "%24", panePID: 4242, socket: "/tmp/tmux-1/default"})

	p := discoveredThread(t, "thread-rexmux", cwd)
	p.mu.Lock()
	pane, server, circle, source := p.hintedPane, p.hintedServer, p.circle, p.circleSrc
	p.mu.Unlock()
	if pane != "%24" || circle != "second" || source != "spawn_hint" {
		t.Fatalf("pane %q circle %q (%s), want %%24 from its own spawn's hint", pane, circle, source)
	}
	// A codex process in that pane is not evidence that this thread runs
	// there, so the pane registers on no server: kill cannot prove it (#1497).
	if server != "" {
		t.Fatalf("a tmux pane registers on server %q; only thread-specific evidence could name it", server)
	}
	if left := hooks.ConsumeSpawnHint(cwd, "codex", proto.Pane{ID: "%22"}); stringValue(left, "circle") != "first" {
		t.Fatalf("the other spawn's hint must stay queued, got %#v", left)
	}
}

// writeResumeHint queues the hint of a restart that resumes threadID.
func writeResumeHint(t *testing.T, cwd, peerID, threadID, pane string, server ...string) {
	t.Helper()
	abs, _ := filepath.EvalSymlinks(cwd)
	sum := sha256.Sum256([]byte(abs + "::codex"))
	target := filepath.Join(os.Getenv("HOME"), ".cache", "repowire", "spawn-hints", hex.EncodeToString(sum[:])[:16]+".json")
	writeRestartHint(t, cwd, peerID, pane, server...)
	var queue []map[string]any
	raw, err := os.ReadFile(target)
	if err != nil || json.Unmarshal(raw, &queue) != nil {
		t.Fatalf("read queue: %v", err)
	}
	queue[len(queue)-1]["resume_id"] = threadID
	raw, _ = json.Marshal(queue)
	if err := os.WriteFile(target, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func hintedPeer(p *threadPeer) (peerID, pane string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hintedID, p.hintedPane
}

// #1568: a peer restarts while a fresh spawn comes up in the same path. The
// restart's hint is the older one, but it names the thread it resumes, so the
// spawn's thread leaves it, whatever the scan or the hint's place. The resumed
// thread still takes it without a certificate, as one that expired is none.
func TestANewThreadLeavesTheHintOfARestartThatResumesAnother(t *testing.T) {
	const restarted, spawned = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac", "block:02b38fc0-9b1c-7bfd-a451-19f8447bbcbd"
	for name, tc := range map[string]struct {
		scan                   tmuxPlacement
		restartPane, spawnPane string
		newPane                string
	}{
		"the scan is ambiguous":              {restartPane: "%77", spawnPane: "%92", newPane: "%92"},
		"the scan finds the restarted pane":  {scan: tmuxPlacement{paneID: "%77"}, restartPane: "%77", spawnPane: "%92"},
		"both are rex blocks":                {restartPane: restarted, spawnPane: spawned, newPane: spawned},
		"both are blocks, with a tmux codex": {scan: tmuxPlacement{paneID: "%40"}, restartPane: restarted, spawnPane: spawned, newPane: spawned},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			cwd := t.TempDir()
			writeResumeHint(t, cwd, "repow-x", "thread-x", tc.restartPane)
			writeSpawnHint(t, cwd, tc.spawnPane, "mesh")
			stubTmuxPlacement(t, tc.scan)

			if peerID, pane := hintedPeer(discoveredThread(t, "thread-new", cwd)); peerID != "" || pane != tc.newPane {
				t.Fatalf("the new thread claims peer %q on %q, want no peer on %q", peerID, pane, tc.newPane)
			}
			if peerID, pane := hintedPeer(discoveredThread(t, "thread-x", cwd)); peerID != "repow-x" || pane != tc.restartPane {
				t.Fatalf("the resumed thread claims peer %q on %q, want its own restart's hint", peerID, pane)
			}
		})
	}
}

// A restart into a new session names no thread: the new thread is that peer.
func TestANewThreadTakesTheHintOfARestartIntoANewSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	writeRestartHint(t, cwd, "repow-x", "%77")
	stubTmuxPlacement(t, tmuxPlacement{})
	if peerID, pane := hintedPeer(discoveredThread(t, "thread-new", cwd)); peerID != "repow-x" || pane != "%77" {
		t.Fatalf("the new thread claims peer %q on %q, want the restarted peer on its pane", peerID, pane)
	}
}

// A thread already on the mesh without its pane (the incident's, whose
// opening message was then resent by hand) is found again by its birth
// certificate and never takes its pane's hint, so the held copy is not
// delivered late on top of the hand-sent one: it expires and is dropped
// loudly, as the spawner was told.
func TestARegisteredThreadNeverTakesAHintLater(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	if err := hooks.WriteRuntimeIdentity("codex", "thread-resent", map[string]any{"birth_certificate": map[string]any{
		"runtime_session_id": "thread-resent", "peer_id": "repow-0-9ffc5037", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339Nano),
	}}); err != nil {
		t.Fatal(err)
	}
	writeSpawnHint(t, cwd, "%24", "second")
	stubTmuxPlacement(t, tmuxPlacement{circle: "tmux-circle", session: "1", windowID: "@9", paneID: "%24", panePID: 4242})

	p := discoveredThread(t, "thread-resent", cwd)
	p.mu.Lock()
	pane := p.hintedPane
	p.mu.Unlock()
	if pane != "" {
		t.Fatalf("a registered thread took pane %q from a hint", pane)
	}
	if left := hooks.ConsumeSpawnHint(cwd, "codex", proto.Pane{ID: "%24"}); stringValue(left, "circle") != "second" {
		t.Fatalf("the hint must stay queued, got %#v", left)
	}
}

// A Codex TUI already open in a tmux pane of the project makes the scan find
// that pane, but the thread is a rex spawn's: it still takes the block's
// hint, which the scan cannot see, and registers the block on its server.
func TestADiscoveredThreadTakesARexHintTheScanCannotSee(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	const block, rex = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac", "unix:///run/rex/server.sock"
	writeSpawnHint(t, cwd, block, "rex-circle", rex)
	stubTmuxPlacement(t, tmuxPlacement{circle: "tmux-circle", session: "1", windowID: "@9", paneID: "%40", panePID: 4242})

	p := discoveredThread(t, "thread-in-block", cwd)
	p.mu.Lock()
	pane, server, circle := p.hintedPane, p.hintedServer, p.circle
	p.mu.Unlock()
	if pane != block || server != rex || circle != "rex-circle" {
		t.Fatalf("pane %q on %q circle %q, want the block on its server", pane, server, circle)
	}
}

// The scan's pane on another tmux server than the hint's is not the hint's
// pane, however its id reads: the hint stays queued for its own (#1497).
func TestADiscoveredThreadSkipsAHintForTheSameIdOnAnotherServer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	writeSpawnHint(t, cwd, "%24", "daemons", "/tmp/tmux-1/default")
	stubTmuxPlacement(t, tmuxPlacement{circle: "tmux-circle", session: "1", windowID: "@9", paneID: "%24", panePID: 4242, socket: "/tmp/tmux-1/other"})

	p := discoveredThread(t, "thread-elsewhere", cwd)
	p.mu.Lock()
	pane, server := p.hintedPane, p.hintedServer
	p.mu.Unlock()
	if pane != "" || server != "" {
		t.Fatalf("took pane %q on %q from another server's hint", pane, server)
	}
	if left := hooks.ConsumeSpawnHint(cwd, "codex", proto.Pane{ID: "%24"}); stringValue(left, "circle") != "daemons" {
		t.Fatalf("the hint must stay queued, got %#v", left)
	}
}

// A registration refused because rex (or tmux) did not answer for the hinted
// block is retryable: the thread keeps its placement and the retry registers
// into the same block, so an unanswered probe never drops the thread's circle
// and proof (#1500). Only pane_not_live, rex saying the block is gone, drops
// it.
func TestRegisterKeepsARexBlockItsServerDidNotAnswerFor(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const block, server = "block:01a27fb9-8a0b-7afc-9340-08e7336abbac", "unix:///run/rex/server.sock"
	var bodies []map[string]any
	answered := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		if !answered {
			answered = true
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"detail":"pane-backed runtime registration rejected: tmux_unavailable: tmux did not answer (request timed out); nothing was decided about the pane. Retry once tmux answers."}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"peer_id": "repow-stable", "display_name": "repo-codex", "circle": "mesh", "role": "agent"})
	}))
	t.Cleanup(srv.Close)
	stubTmuxPlacement(t, tmuxPlacement{})
	p := &threadPeer{bridge: &Bridge{daemonHTTP: srv.URL}, id: "thread-1", cwd: t.TempDir(), circle: "mesh", role: "agent", peerID: "repow-stable", hintedPane: block, hintedServer: server, tmux: map[string]any{"pane_id": block}}

	if err := p.register(context.Background()); err == nil {
		t.Fatal("the unanswered attempt must fail")
	}
	if err := p.register(context.Background()); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if len(bodies) != 2 || bodies[1]["pane_id"] != block || bodies[1]["tmux_socket"] != server {
		t.Fatalf("registrations = %#v, want the retry in the same block on its server", bodies)
	}
}

func TestProcessTreeHasCodexMatchesTheProgramOnly(t *testing.T) {
	for _, tc := range []struct {
		name, command string
		want          bool
	}{
		{"native binary", "/opt/homebrew/bin/codex --yolo", true},
		{"started by name", "codex", true},
		{"npm install", "node /usr/local/bin/codex resume", true},
		{"npm script with node flags", "/usr/bin/node --no-warnings /lib/node_modules/@openai/codex/bin/codex.js", true},
		{"release binary on macOS", "/opt/bin/codex-aarch64-apple-darwin --yolo", true},
		{"release binary on Linux", "codex-x86_64-unknown-linux-musl", true},
		{"codex's own helper", "/opt/bin/codex-code-mode-host --listen grpc+stdio://", false},
		{"a file named after codex", "vim /work/codex-notes.md", false},
		{"test binary", "/tmp/go-build1/b001/codexbridge.test -test.timeout=10m", false},
		{"go test", "go test ./codexbridge", false},
		{"editor", "vim daemon-go/codexbridge/bridge.go", false},
		{"editor on the binary's path", "less /usr/local/bin/codex", false},
		{"npm script after a preload", "node --require /work/hook.js /usr/local/bin/codex", true},
		{"a preload named codex", "node --require /work/codex.js server.js", false},
		{"a short preload named codex", "node -r /work/codex.js server.js", false},
		{"an imported module named codex", "node --import /work/codex.js server.js", false},
		{"a title of codex", "node --title codex server.js", false},
		{"code given to node", "node -e run() /usr/local/bin/codex", false},
		{"code given to node with =", "node --eval=run() codex", false},
		{"code for node to print with =", "node --print=run() codex", false},
		{"another node script", "node /src/server.js /usr/local/bin/codex", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output := "100 1 -zsh\n101 100 " + tc.command + "\n200 1 /usr/local/bin/codex\n"
			if got := processTreeHasCodex(output, 100); got != tc.want {
				t.Fatalf("processTreeHasCodex(%q) = %v, want %v", tc.command, got, tc.want)
			}
		})
	}
}

// ps prints a path with a space as it prints two arguments: the file that
// exists tells them apart.
func TestProcessTreeHasCodexUnderAPathWithASpace(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "CLI Tools")
	file := func(name string) string {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	codex, node, vim := file("codex"), file("node"), file("vim")
	script, server := file("lib/codex.js"), file("lib/server.js")
	for _, path := range []string{script, server, file("With")} {
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	spaced := file("With Space/codex")
	app := file("ChatGPT.app/Codex Framework.framework/Codex (Renderer)")
	for name, tc := range map[string]struct {
		command string
		want    bool
	}{
		"codex":                                 {codex + " resume work", true},
		"codex no longer on disk":               {"/Applications/CLI Tools/codex --yolo", true},
		"node and its script":                   {node + " " + codex + " resume", true},
		"node's script alone":                   {"node " + codex, true},
		"codex beside a plain file":             {spaced + " resume", true},
		"a script that is not executable":       {"node " + script + " resume", true},
		"another script, relative argument":     {"node " + server + " work/codex", false},
		"an editor with a relative argument":    {vim + " work/codex", false},
		"an editor with an absolute argument":   {vim + " " + codex, false},
		"a directory whose name starts with it": {app + " --type=renderer", false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := processTreeHasCodex("100 1 "+tc.command+"\n", 100); got != tc.want {
				t.Fatalf("processTreeHasCodex(%q) = %v, want %v", tc.command, got, tc.want)
			}
		})
	}
}

// The scan of a long command line costs no more than that of the longest path
// it could start with.
func TestRunsCodexCostDoesNotGrowWithThePrompt(t *testing.T) {
	prompt := strings.Fields(strings.Repeat("word ", 50_000))
	for _, program := range []string{"/gone/CLI Tools/codex", "/gone/CLI Tools/other", "node /gone/CLI Tools/codex"} {
		command := append(strings.Fields(program), prompt...)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		got := runsCodex(command)
		runtime.ReadMemStats(&after)
		if want := strings.HasSuffix(program, "codex"); got != want {
			t.Errorf("%s: runsCodex = %v, want %v", program, got, want)
		}
		if used := after.TotalAlloc - before.TotalAlloc; used > 2<<20 {
			t.Errorf("%s: allocated %d KiB", program, used>>10)
		}
	}
}
