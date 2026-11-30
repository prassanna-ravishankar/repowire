package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

var overLimit = strings.Repeat("x", service.MessageTextLimit+1)

// expect413 checks the refusal a sender can act on: the limit and the size.
func expect413(t *testing.T, what string, resp *http.Response) {
	t.Helper()
	defer resp.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("%s: status %d (%v), want 413", what, resp.StatusCode, body)
	}
	if body["limit"] != float64(service.MessageTextLimit) || body["size"] == nil || !strings.Contains(body["detail"].(string), "Split it") {
		t.Fatalf("%s: body %v, want detail, limit and size", what, body)
	}
}

// Every message route refuses a long text with 413 before anything happens:
// no ask is opened, no inbox reply is recorded.
func TestMessageRoutesRefuseLongText(t *testing.T) {
	s := newInboxStack(t)
	ctx := context.Background()
	item := &state.InboxItem{Kind: "notify", FromName: "alpha", Text: "hello"}
	if err := s.store.InsertInboxItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	u := s.srv.URL
	for path, body := range map[string]map[string]any{
		"/notify":                      {"from_peer": "alpha", "to_peer": "nobody", "text": overLimit},
		"/broadcast":                   {"from_peer": "alpha", "text": overLimit},
		"/ask":                         {"from_peer": "alpha", "to_peer": "nobody", "text": overLimit},
		"/ack":                         {"from_peer": "alpha", "correlation_id": "ask-x", "message": overLimit},
		"/answer":                      {"from_peer": "alpha", "correlation_id": "ask-x", "text": overLimit},
		"/decline":                     {"from_peer": "alpha", "correlation_id": "ask-x", "reason": overLimit},
		"/ask-many":                    {"from_peer": "alpha", "to_peers": []string{"a", "b"}, "text": overLimit},
		"/asks/ask-x/delegate":         {"from_peer": "alpha", "to_peer": "beta", "note": overLimit},
		"/inbox/" + item.ID + "/reply": {"text": overLimit},
	} {
		expect413(t, path, postJSON(t, u+path, body))
	}
	// A question's parts count with the text: small options that add up.
	options := []map[string]any{}
	for i := 0; i < 300; i++ {
		options = append(options, map[string]any{"id": "o", "title": strings.Repeat("t", 250)})
	}
	expect413(t, "/ask with a long question", postJSON(t, u+"/ask", map[string]any{"from_peer": "alpha", "to_peer": "nobody", "text": "pick", "question": map[string]any{"kind": "choice", "options": options}}))
	// Nothing was traced: a refusal happens before the first record.
	if rows, err := s.store.TracesWithStage(ctx, "created", time.Time{}); err != nil || len(rows) != 0 {
		t.Fatalf("a refused message left trace rows: %d (%v)", len(rows), err)
	}
	if pending, _ := s.asks.PendingForPeer(ctx, "alpha", -1, "both"); len(pending) != 0 {
		t.Fatalf("a refused ask was opened: %v", pending)
	}
	if got, _ := s.store.InboxItem(ctx, item.ID); got.RepliedAt != "" {
		t.Fatal("a refused inbox reply was recorded")
	}
	// A body over 1 MiB is 413 too, not the 400 a decode error gives.
	resp, err := http.Post(u+"/ask", "application/json", bytes.NewReader(append([]byte(`{"text":"`), bytes.Repeat([]byte("y"), maxJSONBody+10)...)))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body: %d, want 413", resp.StatusCode)
	}
	resp.Body.Close()
	// At the limit is accepted (the ask then fails on its unknown target, not on length).
	resp = postJSON(t, u+"/notify", map[string]any{"from_peer": "alpha", "to_peer": "nobody", "text": strings.Repeat("x", service.MessageTextLimit)})
	if resp.StatusCode == http.StatusRequestEntityTooLarge {
		t.Fatal("text at the limit was refused")
	}
	resp.Body.Close()
}

func TestJobsAndSchedulesRefuseLongText(t *testing.T) {
	store := newWorkTestStore(t)
	h := &Hub{work: &workRoutes{store: store}}
	h.WithSchedules(store, nil)
	mux := http.NewServeMux()
	h.registerWorkRoutes(mux)
	h.registerScheduleRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	file := filepath.Join(t.TempDir(), "prompt.md")
	if err := os.WriteFile(file, []byte(overLimit), 0o600); err != nil {
		t.Fatal(err)
	}
	expect413(t, "job inline prompt", postJSON(t, srv.URL+"/jobs", map[string]any{"title": "t", "prompt": overLimit}))
	expect413(t, "job prompt_file", postJSON(t, srv.URL+"/jobs", map[string]any{"title": "t", "prompt_file": file}))
	expect413(t, "job title as prompt", postJSON(t, srv.URL+"/jobs", map[string]any{"title": overLimit}))
	expect413(t, "recurring job", postJSON(t, srv.URL+"/jobs", map[string]any{"title": "t", "prompt": overLimit, "cron": "0 9 * * *"}))
	if rows, _ := store.ListWork(context.Background(), state.WorkFilter{}); len(rows) != 0 {
		t.Fatalf("a refused job was stored: %d rows", len(rows))
	}
	expect413(t, "schedule", postJSON(t, srv.URL+"/schedules", map[string]any{"from_peer": "alpha", "to_peer": "beta", "text": overLimit, "delay_seconds": 60}))
	if rows, _ := store.ListSchedules(context.Background()); len(rows) != 0 {
		t.Fatalf("a refused schedule was stored: %d rows", len(rows))
	}
}

func TestRemoteCreateRefusesLongTextBeforeStoring(t *testing.T) {
	h := newTestHub(t)
	rec := httptest.NewRecorder()
	body, _ := json.Marshal(map[string]any{"id": "ask-whatever", "to_peer": "repow-x", "text": overLimit})
	h.remoteCreate("ask")(rec, httptest.NewRequest(http.MethodPost, "/remote/ask", bytes.NewReader(body)))
	expect413(t, "/remote/ask", rec.Result())
}

func TestMCPMessageToolsRefuseLongText(t *testing.T) {
	h, _ := newMCPTestHub(t, config.MCPHTTPConfig{Enabled: true, RequireAuth: false, AllowUnauthenticatedLocalhost: true})
	mux := http.NewServeMux()
	h.Routes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	for name, args := range map[string]map[string]any{
		"notify_peer": {"peer_name": "beta", "message": overLimit},
		"broadcast":   {"message": overLimit},
		"ask":         {"peer_name": "beta", "query": overLimit},
	} {
		status, envelope := mcpRPC(t, srv.URL+"/mcp", map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": name, "arguments": args},
		}, nil)
		if status != http.StatusOK {
			t.Fatalf("%s: status %d", name, status)
		}
		var result mcpToolCallResult
		decodeResult(t, envelope, &result)
		if !result.IsError || len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, "the limit is 64000") {
			t.Fatalf("%s: %+v, want a tool error naming the limit", name, result)
		}
	}
	// The /mcp body is limited like the HTTP routes.
	big := map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": map[string]any{"name": "notify_peer", "arguments": map[string]any{"peer_name": "beta", "message": strings.Repeat("z", maxJSONBody+10)}}}
	if status, _ := mcpRPC(t, srv.URL+"/mcp", big, nil); status != http.StatusRequestEntityTooLarge {
		t.Fatalf("/mcp oversized body: %d, want 413", status)
	}
}

func TestSpawnRefusesALongOpeningMessage(t *testing.T) {
	h := newTestHub(t)
	msg := overLimit
	_, err := h.spawnPeer(context.Background(), SpawnRequest{Message: &msg})
	var tooLong *service.TextTooLongError
	if !errors.As(err, &tooLong) {
		t.Fatalf("spawnPeer: %v, want the text limit before anything else", err)
	}
	rec := httptest.NewRecorder()
	h.writeSpawnError(rec, err)
	expect413(t, "spawn error", rec.Result())
}

// The paths that reach the service without the shared helpers refuse too.
func TestDirectPathsRefuseLongText(t *testing.T) {
	s := newInboxStack(t)
	u := s.srv.URL
	for path, body := range map[string]map[string]any{
		"/query":                  {"from_peer": "alpha", "to_peer": "beta", "text": overLimit},
		"/questions/ask-blocking": {"from_peer": "alpha", "prompt": overLimit},
	} {
		expect413(t, path, postJSON(t, u+path, body))
	}
	options := []map[string]any{}
	for i := 0; i < 300; i++ {
		options = append(options, map[string]any{"id": "o", "title": strings.Repeat("t", 250)})
	}
	controls := http.NewServeMux()
	s.h.registerSessionControlRoutes(controls)
	ctl := httptest.NewServer(controls)
	defer ctl.Close()
	expect413(t, "session notify", postJSON(t, ctl.URL+"/sessions/rs-1/controls/notify", map[string]any{"text": overLimit}))
	expect413(t, "session resume", postJSON(t, ctl.URL+"/sessions/resume", map[string]any{"repowire_session_id": "rs-1", "message": overLimit}))
	expect413(t, "blocking question with many options", postJSON(t, u+"/questions/ask-blocking", map[string]any{"from_peer": "alpha", "prompt": "pick", "options": options}))

	h := newTestHub(t)
	msg := overLimit
	if _, err := h.restartPeer(context.Background(), "anyone", RestartPeerRequest{Message: &msg}); !errors.As(err, new(*service.TextTooLongError)) {
		t.Fatalf("restartPeer: %v, want the text limit before anything else", err)
	}
}

// The body limit covers the whole body, not just its first JSON value.
func TestJSONBodyIsOneValueWithinTheLimit(t *testing.T) {
	s := newInboxStack(t)
	small := []byte(`{"from_peer":"alpha","to_peer":"nobody","text":"hi"}`)
	resp, err := http.Post(s.srv.URL+"/ask", "application/json", bytes.NewReader(append(small, bytes.Repeat([]byte(" "), maxJSONBody+10)...)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("trailing whitespace past the limit: %d, want 413", resp.StatusCode)
	}
	resp, err = http.Post(s.srv.URL+"/ask", "application/json", bytes.NewReader(append(small, []byte(` {"text":"again"}`)...)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("a second JSON value: %d, want 400", resp.StatusCode)
	}
	resp, err = http.Post(s.srv.URL+"/notify", "application/json", bytes.NewReader(append(small, '\n')))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusRequestEntityTooLarge {
		t.Fatalf("one value and a newline must decode: %d", resp.StatusCode)
	}
}

// A permission decision whose message is too long is refused, and the
// permission ask stays open for a decision that fits.
func TestACPPermissionDecisionRefusesALongMessage(t *testing.T) {
	h := newTestHub(t)
	asks := service.NewAskTracker(time.Hour)
	h.asks = asks
	cid := "ask-acp-1"
	if _, err := asks.Register(context.Background(), service.RegisterAskParams{
		FromPeerID: "repow-acp", FromPeerName: "acp", ToPeerID: "__repowire_control__", ToPeerName: "__repowire_control__",
		Text: "Allow Write?", CorrelationID: cid, ReplyDelivery: "pull",
		Question: map[string]any{"kind": "choice", "prompt": "Allow Write?", "scope": "tool_permission", "options": []any{map[string]any{"id": "allow_once", "title": "Allow once"}}},
	}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h.registerACPPermissionRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	expect413(t, "ACP decision", postJSON(t, srv.URL+"/acp/permissions/"+cid+"/decision", map[string]any{"outcome": "denied", "message": overLimit}))
	if ask, ok := asks.Get(cid); !ok || ask.Closed {
		t.Fatal("a refused decision closed the permission ask")
	}
}
