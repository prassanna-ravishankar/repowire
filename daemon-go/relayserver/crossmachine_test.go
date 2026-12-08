package relayserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/repowire/repowire/daemon-go/relay"
)

func connectMachine(t *testing.T, ctx context.Context, f *authFixture, id string, handler http.Handler) *relay.Client {
	t.Helper()
	unused := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(unused.Close)
	c := relay.NewClient("ws"+strings.TrimPrefix(f.http.URL, "http"), f.key, id, unused.URL).WithRemoteHandler(handler)
	c.Start(ctx)
	t.Cleanup(c.Stop)
	waitForDaemon(t, f.http.URL, f.key, id)
	// Registry insertion can precede the client publishing its live session.
	// Wait for that lifecycle predicate, never retry the business request.
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !c.Status().Connected {
		select {
		case <-ctx.Done():
			t.Fatalf("client %s not ready: %v", id, ctx.Err())
		case <-tick.C:
		}
	}
	return c
}

// The target sees the source machine the relay names, never one the source
// claims, and only /remote/ paths cross.
func TestMachineRequestCrossesWithRelayNamedSource(t *testing.T) {
	f := newAuthFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	echo := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.NewEncoder(w).Encode(map[string]string{"from": relay.RemoteMachine(r.Context()), "path": r.URL.Path, "body": string(body)})
	})
	a := connectMachine(t, ctx, f, "alpha", echo)
	connectMachine(t, ctx, f, "beta", echo)

	status, body, err := a.MachineRequest(ctx, "beta", http.MethodPost, "/remote/ask", []byte(`{"x":1}`))
	if err != nil || status != 200 {
		t.Fatalf("status %d err %v body %s", status, err, body)
	}
	var got map[string]string
	_ = json.Unmarshal(body, &got)
	if got["from"] != "alpha" || got["path"] != "/remote/ask" || got["body"] != `{"x":1}` {
		t.Fatalf("got %v", got)
	}

	for _, tc := range []struct {
		machine, path string
		status        int
	}{
		{"beta", "/ask", http.StatusForbidden},
		{"beta", "/remote/../ask", http.StatusForbidden},
		{"beta", "/remote/%61sk", http.StatusForbidden},
		{"alpha", "/remote/ask", http.StatusBadRequest},
		{"gamma", "/remote/ask", http.StatusNotFound},
	} {
		status, _, err := a.MachineRequest(ctx, tc.machine, http.MethodPost, tc.path, nil)
		if err != nil || status != tc.status {
			t.Fatalf("%s %s: status %d err %v, want %d", tc.machine, tc.path, status, err, tc.status)
		}
	}

	// The fixture also registers "laptop"; the caller is never listed.
	machines, err := a.Machines(ctx)
	if err != nil || strings.Join(machines, ",") != "beta,laptop" {
		t.Fatalf("machines %v err %v", machines, err)
	}
}

// A response from a connection the request was not sent to is ignored.
func TestRelayResponsesBindToTheirTargetConnection(t *testing.T) {
	f := newAuthFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	entered, exited, slow := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(slow) }) }
	defer release()
	connectMachine(t, ctx, f, "beta", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		defer close(exited)
		<-slow
		_, _ = io.WriteString(w, `{"from":"beta"}`)
	}))
	a := connectMachine(t, ctx, f, "alpha", http.NotFoundHandler())
	owner, _ := f.s.tokens.validate(f.key)
	beta := f.s.daemon(owner.UserID, "beta")
	impostor, _, err := websocket.Dial(ctx, relayWebSocketURL(f.http.URL, "impostor"), keyHeader(f.key))
	if err != nil {
		t.Fatal(err)
	}
	defer impostor.CloseNow()
	type result struct {
		status int
		body   []byte
		err    error
	}
	done := make(chan result, 1)
	requestJoined := make(chan struct{})
	go func() {
		defer close(requestJoined)
		status, body, err := a.MachineRequest(ctx, "beta", http.MethodPost, "/remote/peers", nil)
		done <- result{status, body, err}
	}()
	defer func() {
		release()
		cancel()
		select {
		case <-requestJoined:
		case <-time.After(2 * time.Second):
			t.Errorf("request did not join")
		}
		select {
		case <-entered:
			select {
			case <-exited:
			case <-time.After(2 * time.Second):
				t.Errorf("started target handler did not join")
			}
		default:
		}
	}()
	select {
	case <-entered:
	case got := <-done:
		t.Fatalf("request ended before target arrival: status=%d err=%v", got.status, got.err)
	case <-ctx.Done():
		t.Fatal("target handler never entered")
	}
	// One actual target arrival, one exact pending connection. No sleep-based
	// guesses or unrelated request IDs can satisfy the impostor oracle.
	f.s.mu.Lock()
	var id string
	var pending *pendingRequest
	for candidate, p := range f.s.pending {
		if p.conn == beta {
			if pending != nil {
				f.s.mu.Unlock()
				t.Fatal("multiple target requests")
			}
			id, pending = candidate, p
		}
	}
	count := len(f.s.pending)
	f.s.mu.Unlock()
	if beta == nil || pending == nil || count != 1 {
		t.Fatalf("pending target missing: beta=%v pending=%v count=%d", beta != nil, pending != nil, count)
	}
	if err := wsjson.Write(ctx, impostor, map[string]any{"type": "http_response", "request_id": id, "status": 200, "body": "eyJmcm9tIjoiaW1wb3N0b3IifQ=="}); err != nil {
		t.Fatal(err)
	}
	// The relay processes frames synchronously on this socket. Its machine_list
	// response proves the earlier impostor response was examined before beta
	// is released. If accepted, that response is first in the pending FIFO.
	const barrier = "binding-proof-barrier"
	if err := wsjson.Write(ctx, impostor, map[string]any{"type": "machine_list", "id": barrier}); err != nil {
		t.Fatal(err)
	}
	var ack map[string]any
	if err := wsjson.Read(ctx, impostor, &ack); err != nil {
		t.Fatal(err)
	}
	if ack["type"] != "machine_response" || ack["id"] != barrier || intValue(ack["status"], 0) != 200 {
		t.Fatal("impostor processing barrier missing")
	}
	select {
	case got := <-done:
		t.Fatalf("impostor completed target request: status=%d err=%v", got.status, got.err)
	default:
	}
	f.s.mu.Lock()
	same := f.s.pending[id] == pending && pending.conn == beta
	f.s.mu.Unlock()
	if !same {
		t.Fatal("pending target changed before release")
	}
	release()
	select {
	case got := <-done:
		if got.err != nil || got.status != 200 || !strings.Contains(string(got.body), "beta") {
			t.Fatalf("target result: status=%d err=%v body=%s", got.status, got.err, got.body)
		}
	case <-ctx.Done():
		t.Fatal("target response deadline")
	}
	select {
	case <-exited:
	case <-ctx.Done():
		t.Fatal("target handler did not exit")
	}
}

// A target whose socket another writer holds cannot keep a request, or its
// pending entry, past the deadline.
func TestMachineRequestDeadlineBoundsABlockedWrite(t *testing.T) {
	f := newAuthFixture(t)
	f.s.timeout = 300 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a := connectMachine(t, ctx, f, "alpha", http.NotFoundHandler())
	connectMachine(t, ctx, f, "beta", http.NotFoundHandler())
	owner, _ := f.s.tokens.validate(f.key)
	beta := f.s.daemon(owner.UserID, "beta")
	beta.init()
	beta.writeSlot <- struct{}{}
	defer func() { <-beta.writeSlot }()

	started := time.Now()
	status, _, err := a.MachineRequest(ctx, "beta", http.MethodPost, "/remote/ask", nil)
	if err != nil || status != http.StatusGatewayTimeout || time.Since(started) > 2*time.Second {
		t.Fatalf("blocked write: %d %v after %v", status, err, time.Since(started))
	}
	f.s.mu.Lock()
	pending := len(f.s.pending)
	f.s.mu.Unlock()
	if pending != 0 {
		t.Fatalf("%d pending entries left behind", pending)
	}
}

// Replacing the target connection fails its in-flight requests at once
// instead of leaving them to the deadline.
func TestMachineRequestFailsWhenTheTargetIsReplaced(t *testing.T) {
	f := newAuthFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	a := connectMachine(t, ctx, f, "alpha", http.NotFoundHandler())
	arrived := make(chan struct{}, 1)
	connectMachine(t, ctx, f, "beta", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-r.Context().Done()
	}))
	done := make(chan int, 1)
	go func() {
		status, _, _ := a.MachineRequest(ctx, "beta", http.MethodPost, "/remote/ask", nil)
		done <- status
	}()
	<-arrived
	started := time.Now()
	connectMachine(t, ctx, f, "beta", http.NotFoundHandler())
	select {
	case status := <-done:
		if status != http.StatusBadGateway || time.Since(started) > 3*time.Second {
			t.Fatalf("replaced target answered %d after %v", status, time.Since(started))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the request outlived its replaced target")
	}
}

// Replacing the target fails a request still waiting for the target's write
// slot at once, as a disconnect, not at its deadline.
func TestMachineRequestBlockedInWriteFailsWhenTheTargetIsReplaced(t *testing.T) {
	f := newAuthFixture(t)
	f.s.timeout = 10 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	a := connectMachine(t, ctx, f, "alpha", http.NotFoundHandler())
	connectMachine(t, ctx, f, "beta", http.NotFoundHandler())
	owner, _ := f.s.tokens.validate(f.key)
	beta := f.s.daemon(owner.UserID, "beta")
	beta.init()
	beta.writeSlot <- struct{}{} // a backpressured socket: the write cannot start
	defer func() { <-beta.writeSlot }()

	done := make(chan int, 1)
	go func() {
		status, _, _ := a.MachineRequest(ctx, "beta", http.MethodPost, "/remote/ask", nil)
		done <- status
	}()
	time.Sleep(100 * time.Millisecond) // the request is now waiting for beta's slot
	started := time.Now()
	connectMachine(t, ctx, f, "beta", http.NotFoundHandler())
	select {
	case status := <-done:
		if status != http.StatusBadGateway || time.Since(started) > 3*time.Second {
			t.Fatalf("replaced target answered %d after %v", status, time.Since(started))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a request blocked in write outlived its replaced target")
	}
}
