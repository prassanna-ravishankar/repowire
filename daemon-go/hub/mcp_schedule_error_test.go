package hub

import (
	"context"
	"errors"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/repowire/repowire/daemon-go/state"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/config"
)

func TestMCPScheduleSelfReturnsConfigurationError(t *testing.T) {
	h, _ := newMCPTestHub(t, config.MCPHTTPConfig{Enabled: true, AllowUnauthenticatedLocalhost: true, AllowDangerousTools: true})
	mux := http.NewServeMux()
	h.Routes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	status, env := mcpRPC(t, srv.URL+"/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "schedule_self", "arguments": map[string]any{"text": "offline fixture", "fire_at": "2099-01-01T00:00:00Z"}}}, nil)
	var got mcpToolCallResult
	decodeResult(t, env, &got)
	if status != 200 || !got.IsError || len(got.Content) == 0 || !strings.Contains(got.Content[0].Text, "schedules not configured") {
		t.Fatalf("tool error not preserved: status=%d result=%+v", status, got)
	}
}

// Use the actual registered MCP callbacks/SDK error envelope over owned loopback,
// with only the existing in-memory schedule store/waker seams. No scheduler runs.
func scheduleMCPFixture(t *testing.T, h *Hub, allow bool) *httptest.Server {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	registerMCPParityTools(server, h, config.MCPHTTPConfig{AllowDangerousTools: allow})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	httpServer := httptest.NewServer(handler)
	t.Cleanup(httpServer.Close)
	return httpServer
}
func callScheduleMCP(t *testing.T, url, name string, args map[string]any) mcpToolCallResult {
	t.Helper()
	status, env := mcpRPC(t, url, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}}, nil)
	if status != 200 {
		t.Fatalf("MCP HTTP status %d", status)
	}
	var got mcpToolCallResult
	decodeResult(t, env, &got)
	return got
}

type failingMCPScheduleStore struct {
	*fakeScheduleStore
	calls int
}

func (s *failingMCPScheduleStore) CreateSchedule(context.Context, state.ScheduleEnd, state.ScheduleEnd, string, time.Time, string, *string, *string) (*state.Schedule, error) {
	s.calls++
	return nil, errors.New("fixture schedule storage failure")
}
func TestMCPScheduleToolsPreserveErrorsAndSuccess(t *testing.T) {
	for _, tool := range []string{"schedule_self", "schedule_create", "schedule_cron"} {
		t.Run(tool, func(t *testing.T) {
			for _, scenario := range []string{"configuration", "invalid time", "store failure", "target refusal", "message limit", "success", "admin refusal"} {
				t.Run(scenario, func(t *testing.T) {
					store, waker := newFakeScheduleStore(), &fakeWaker{}
					h := &Hub{}
					if scenario == "target refusal" {
						h.reg = newTestHub(t).reg
					}
					if scenario != "configuration" {
						h.WithSchedules(store, waker)
					}
					failing := &failingMCPScheduleStore{fakeScheduleStore: store}
					if scenario == "store failure" {
						h.scheduleStore = failing
					}
					srv := scheduleMCPFixture(t, h, scenario != "admin refusal")
					args := map[string]any{"text": "offline fixture"}
					if tool != "schedule_self" {
						args["to_peer"] = "fixture-target"
					}
					if scenario == "message limit" {
						args["text"] = strings.Repeat("x", 64001)
					}
					if tool == "schedule_cron" {
						args["cron"] = "0 0 * * *"
					} else {
						args["fire_at"] = "2099-01-01T00:00:00Z"
					}
					if scenario == "invalid time" {
						if tool == "schedule_cron" {
							args["cron"] = "not a cron"
						} else {
							args["fire_at"] = "not a date"
						}
					}
					got := callScheduleMCP(t, srv.URL, tool, args)
					if len(got.Content) == 0 {
						t.Fatal("missing tool content")
					}
					text := got.Content[0].Text
					if scenario == "success" {
						if got.IsError || !strings.HasPrefix(text, "sched-") || store.count() != 1 || waker.count() != 1 {
							t.Fatalf("success contract changed: %+v stored=%d wakes=%d", got, store.count(), waker.count())
						}
						rows, _ := store.ListSchedules(context.Background())
						if rows[0].ScheduleID != text || rows[0].FromPeer != mcpDefaultIdentity {
							t.Fatal("success ID/sender changed")
						}
						wantTo := "fixture-target"
						if tool == "schedule_self" {
							wantTo = mcpDefaultIdentity
						}
						if rows[0].ToPeer != wantTo {
							t.Fatal("recipient changed")
						}
					} else {
						if !got.IsError || store.count() != 0 || waker.count() != 0 || strings.HasPrefix(text, "sched-") {
							t.Fatalf("error created schedule/wake/ID: %+v stored=%d wakes=%d", got, store.count(), waker.count())
						}
						want := ""
						switch scenario {
						case "configuration":
							want = "schedules not configured"
						case "store failure":
							want = "fixture schedule storage failure"
						case "admin refusal":
							want = "disabled for anonymous"
						case "target refusal":
							want = "Unknown peer"
						case "message limit":
							want = "64000"
						case "invalid time":
							if tool != "schedule_cron" {
								want = "fire_at must be ISO-8601"
							} else {
								want = "cron must have 5 fields"
							}
						}
						if want != "" && !strings.Contains(text, want) {
							t.Fatalf("error not propagated: %q want %q", text, want)
						}
						if scenario == "store failure" && failing.calls != 1 {
							t.Fatal("store failure path not exercised")
						}
					}
				})
			}
		})
	}
}
