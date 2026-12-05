package codexbridge

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

func TestActivitySourceContractMapping(t *testing.T) {
	raw, err := os.ReadFile("testdata/command-0.172.0.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err = json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	var subject string
	for i, f := range fixtures {
		phase := "started"
		if i == 1 {
			phase = "completed"
		}
		o, ok := mapCommandObservation(stringValue(f.Params, "threadId"), stringValue(f.Params, "turnId"), f.Params["item"].(map[string]any), phase)
		if !ok {
			t.Fatal("source-contract example rejected", i)
		}
		encoded, _ := json.Marshal(o)
		if _, err = proto.DecodeCommandObservation(encoded); err != nil {
			t.Fatal(err)
		}
		id := o.SubjectID("machine", "session")
		if i == 0 {
			subject = id
		} else if id != subject || o.Output == nil || *o.Output != "test" || o.State().Outcome != "succeeded" {
			t.Fatal(o)
		}
	}
	// Missing exit is unknown, not implicit zero. Unknown item kinds are legacy.
	item := map[string]any{"type": "commandExecution", "id": "item", "command": "false", "status": "completed"}
	o, ok := mapCommandObservation("thread", "turn", item, "completed")
	if !ok || o.State().Outcome != "unknown" {
		t.Fatal(o, ok)
	}
	item["exitCode"] = float64(1)
	o, _ = mapCommandObservation("thread", "turn", item, "completed")
	if o.State().Outcome != "failed" {
		t.Fatal(o)
	}
	item["type"] = "mcpToolCall"
	if _, ok = mapCommandObservation("thread", "turn", item, "completed"); ok {
		t.Fatal("noncommand captured")
	}
	item["type"] = "commandExecution"
	item["id"] = ""
	if _, ok = mapCommandObservation("thread", "turn", item, "completed"); ok {
		t.Fatal("missing ID captured")
	}
}
func TestActivityVersionGate(t *testing.T) {
	for _, ua := range []string{"codex_cli_rs/0.172.0 (platform)", "codex_vscode/0.172.0", "codex_cli_rs/0.174.0 (platform)", "codex_vscode/0.174.0"} {
		if !commandProfileSupported(ua) {
			t.Fatal(ua)
		}
	}
	for _, ua := range []string{"", "0.172.0", "codex/0.171.0", "codex/0.172.0-alpha.1", "codex/0.172.00", "codex/0.173.0", "codex/0.174.1", "codex/0.175.0", "codex/0.174.0-alpha.1", "codex/0.174.00"} {
		if commandProfileSupported(ua) {
			t.Fatal("unsupported profile", ua)
		}
	}
}

func TestActivityLiveOnlyFakeTransport(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	frames := make(chan map[string]any, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			var frame map[string]any
			if wsjson.Read(ctx, c, &frame) != nil {
				return
			}
			frames <- frame
		}
	}))
	defer srv.Close()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	b := &Bridge{ctx: ctx, threads: map[string]*threadPeer{}}
	p := &threadPeer{bridge: b, id: "thread", activeTurn: "turn", conn: conn, toolCalls: map[string][]map[string]string{}, seenItems: map[string]map[string]bool{}}
	b.threads[p.id] = p
	p.commandSender = p.startCommandSender(ctx, conn)
	b.commandActivity.Store(true)
	item := map[string]any{"type": "commandExecution", "id": "item", "command": "printf test", "status": "inProgress"}
	params := map[string]any{"threadId": p.id, "turnId": "turn", "item": item}
	b.handleNotification("item/started", params)
	select {
	case frame := <-frames:
		if frame["type"] != string(proto.FrameActivity) {
			t.Fatal(frame)
		}
	case <-ctx.Done():
		t.Fatal("missing start")
	}
	// Final chat/turn completion must not fence the matching live tool result.
	p.mu.Lock()
	p.activeTurn = ""
	p.mu.Unlock()
	item["status"] = "completed"
	item["aggregatedOutput"] = "test"
	item["exitCode"] = float64(0)
	b.handleNotification("item/completed", params)
	for i := 0; i < 1; i++ {
		select {
		case frame := <-frames:
			if frame["type"] != string(proto.FrameActivity) {
				t.Fatal(frame)
			}
		case <-ctx.Done():
			t.Fatal("missing live activity")
		}
	}
	// This is the exact function used by completed-turn/thread-read backfill.
	// It still builds legacy summaries; it must not emit typed activity.
	b.postChatItem(params)
	if err = wsjson.Write(ctx, conn, map[string]any{"type": "test_barrier"}); err != nil {
		t.Fatal(err)
	}
	select {
	case frame := <-frames:
		if frame["type"] != "test_barrier" {
			t.Fatal("backfill emitted activity", frame)
		}
	case <-ctx.Done():
		t.Fatal("barrier absent")
	}
}

func TestActivityBlockedWriterDoesNotBlockReadApp(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	accepted := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err == nil {
			accepted <- c
		}
	}))
	defer srv.Close()
	app, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer app.CloseNow()
	producer := <-accepted
	defer producer.CloseNow()
	pending := make(chan rpcReply, 1)
	b := &Bridge{ctx: ctx, threads: map[string]*threadPeer{}, pending: map[int64]chan rpcReply{77: pending}}
	entered, release := make(chan struct{}), make(chan struct{})
	senderCtx, stop := context.WithCancel(ctx)
	defer stop()
	var writes atomic.Int32
	sender := newCommandSender(senderCtx, func(queuedCommand) {
		if writes.Add(1) == 1 {
			close(entered)
			<-release
		}
	})
	// This immutable dummy socket is never used by the injected fake writer.
	p := &threadPeer{bridge: b, id: "thread", activeTurn: "turn", conn: &websocket.Conn{}, commandSender: sender}
	b.threads[p.id] = p
	b.commandActivity.Store(true)
	readerDone := make(chan struct{})
	go func() { _ = b.readApp(app); close(readerDone) }()
	sequence := 0
	sendStart := func(item string) {
		t.Helper()
		source := map[string]any{"type": "commandExecution", "id": item, "command": "test", "status": "inProgress"}
		if sequence%3 == 1 {
			source = map[string]any{"type": "mcpToolCall", "id": item, "server": "fixture", "tool": "test", "status": "inProgress", "error": nil}
		}
		if sequence%3 == 2 {
			source = map[string]any{"type": "dynamicToolCall", "id": item, "tool": "test", "status": "inProgress", "namespace": nil, "success": nil}
		}
		sequence++
		err := wsjson.Write(ctx, producer, map[string]any{"method": "item/started", "params": map[string]any{"threadId": "thread", "turnId": "turn", "item": source}})
		if err != nil {
			t.Fatal(err)
		}
	}
	sendStart("one")
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("writer not reached")
	}
	for i := 0; i < 16; i++ {
		sendStart(fmt.Sprintf("item-%d", i))
	}
	if err = wsjson.Write(ctx, producer, map[string]any{"id": 77, "result": map[string]any{"barrier": true}}); err != nil {
		t.Fatal(err)
	}
	select {
	case reply := <-pending:
		if reply.err != nil {
			t.Fatal(reply.err)
		}
	case <-ctx.Done():
		t.Fatal("blocked telemetry stalled actual RPC read loop")
	}
	if len(sender.queue) > 1 || writes.Load() != 1 {
		t.Fatal("unbounded telemetry admission")
	}
	// Stop an old connection worker while blocked. Its one queued item must not
	// be delivered after replacement, and no queued value is retargeted.
	stop()
	close(release)
	select {
	case <-sender.done:
	case <-ctx.Done():
		t.Fatal("old worker did not stop")
	}
	if writes.Load() != 1 {
		t.Fatal("old pending telemetry sent after connection lifetime")
	}
	app.CloseNow()
	select {
	case <-readerDone:
	case <-ctx.Done():
		t.Fatal("fake provider reader leak")
	}
}

func TestActivity174PreservesLogicalContractAndIdentity(t *testing.T) {
	var normalized [2][]proto.CommandObservation
	for i, path := range []string{"testdata/command-0.172.0.json", "testdata/command-0.174.0.json"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var fixtures []struct {
			Params map[string]any `json:"params"`
		}
		if err = json.Unmarshal(raw, &fixtures); err != nil {
			t.Fatal(err)
		}
		for n, f := range fixtures {
			phase := "started"
			if n == 1 {
				phase = "completed"
			}
			o, ok := mapCommandObservation(stringValue(f.Params, "threadId"), stringValue(f.Params, "turnId"), f.Params["item"].(map[string]any), phase)
			if !ok || o.Profile != "codex-command-0.172.0-v1" {
				t.Fatal("logical profile drift")
			}
			normalized[i] = append(normalized[i], o)
		}
	}
	if len(normalized[0]) != 2 || len(normalized[1]) != 2 {
		t.Fatal("missing source fixtures")
	}
	for n, a := range normalized[0] {
		b := normalized[1][n]
		aJSON, _ := json.Marshal(a)
		bJSON, _ := json.Marshal(b)
		if string(aJSON) != string(bJSON) || a.SubjectID("machine", "durable") != b.SubjectID("machine", "durable") || a.EventID("machine", "durable") != b.EventID("machine", "durable") {
			t.Fatal("0.174 changed command wire or canonical identity")
		}
	}
	// Optional completion output/exit remains unknown, never coerced to exit0.
	item := map[string]any{"type": "commandExecution", "id": "nullable", "command": "fixture", "status": "completed", "aggregatedOutput": nil, "exitCode": nil}
	o, ok := mapCommandObservation("thread", "turn", item, "completed")
	if !ok || o.Output != nil || o.ExitCode != nil || o.State().Outcome != "unknown" {
		t.Fatal("nullable source fields changed semantics")
	}
}
