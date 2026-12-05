package codexbridge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestActivityDiagnosticsSanitizedAndBounded(t *testing.T) {
	for raw, want := range map[string]string{"codex/0.172.0 platform-secret": "0.172.0", "codex/9.12.300": "9.12.300", "codex/secret-host-token": "unrecognized", "codex/0.172.0-alpha": "unrecognized", strings.Repeat("x", 1000) + "/0.172.0": "unrecognized"} {
		if got := normalizedActivityVersion(raw); got != want {
			t.Fatalf("normalized version %q", got)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	var lines []string
	reported := make(chan struct{}, 3)
	r := newActivityDiagnosticReporter(ctx, func(line string) { mu.Lock(); lines = append(lines, line); mu.Unlock(); reported <- struct{}{} })
	defer func() { cancel(); <-r.done }()
	d := &activityConnectionDiagnostics{version: "unrecognized", reporter: r}
	d.report(-1, -1)
	for range 10000 {
		d.noteKind("SECRET-token-host-preview", "started")
		d.noteReason(diagProfileDisabled)
	}
	for range 3 {
		select {
		case <-reported:
		case <-time.After(time.Second):
			t.Fatal("expected bounded positive reports")
		}
	}
	cancel()
	<-r.done
	if d.kinds[5].Load() != 10000 || d.reasons[diagProfileDisabled].Load() != 10000 {
		t.Fatal("counter loss")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(lines) > 3 {
		t.Fatal("diagnostic log flood", len(lines))
	}
	for _, line := range lines {
		if strings.Contains(line, "SECRET") || len(line) > 256 {
			t.Fatal("unsafe diagnostic output")
		}
	}
}

func TestActivityDiagnosticsBlockedLogDoesNotBlockReadApp(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	reporter := newActivityDiagnosticReporter(ctx, func(string) { once.Do(func() { close(entered); <-release }) })
	// Release the injected slow sink before joining its sole worker, even on fail.
	defer func() { close(release); cancel(); <-reporter.done }()
	accepted := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, e := websocket.Accept(w, r, nil)
		if e == nil {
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
	b := &Bridge{ctx: ctx, threads: map[string]*threadPeer{}, pending: map[int64]chan rpcReply{77: pending}, activityReporter: reporter}
	b.initializeActivityDiagnostics("codex/0.171.0 SECRET-raw-ua")
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("log worker not reached")
	}
	readerDone := make(chan struct{})
	go func() { _ = b.readApp(app); close(readerDone) }()
	defer func() { app.CloseNow(); <-readerDone }()
	for range 100 {
		if err := wsjson.Write(ctx, producer, map[string]any{"method": "item/started", "params": map[string]any{"threadId": "SECRET-native-id", "turnId": "SECRET-turn", "item": map[string]any{"type": "dynamicToolCall", "arguments": "SECRET-payload"}}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := wsjson.Write(ctx, producer, map[string]any{"id": 77, "result": map[string]any{"barrier": true}}); err != nil {
		t.Fatal(err)
	}
	select {
	case reply := <-pending:
		if reply.err != nil {
			t.Fatal(reply.err)
		}
	case <-ctx.Done():
		t.Fatal("slow log blocked RPC reader")
	}
	d := b.activityDiagnostics.Load()
	if d.kinds[2].Load() != 100 || d.reasons[diagProfileDisabled].Load() != 100 {
		t.Fatal("live notification counters incorrect")
	}
	if len(reporter.queue) > 16 {
		t.Fatal("unbounded reports")
	}
	// Backfill bypasses live notification telemetry and must not inflate coverage.
	b.postChatItem(map[string]any{"threadId": "not-tracked", "item": map[string]any{"type": "dynamicToolCall"}})
	if d.kinds[2].Load() != 100 {
		t.Fatal("backfill counted as live")
	}
}
