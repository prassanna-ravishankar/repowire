package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/state"
)

// MCP uses the same domain seam and template-bound cursors as HTTP.
func TestMCPJobRunsSharesDaemonPaging(t *testing.T) {
	h, _ := newMCPTestHub(t, config.MCPHTTPConfig{Enabled: true, RequireAuth: false, AllowUnauthenticatedLocalhost: true})
	store := newWorkTestStore(t)
	h.work = &workRoutes{store: store}
	ctx := context.Background()
	template, err := store.CreateCalendarEntry(ctx, &state.CalendarEntry{Title: "Recurring", Kind: "general", Cron: "0 9 * * *", NextDueAt: "2026-12-01T09:00:00Z", Visibility: "circle"})
	if err != nil {
		t.Fatal(err)
	}
	sourceKind := "calendar"
	for range 3 {
		if _, err := store.CreateWork(ctx, state.WorkCreate{Title: "Same title", Kind: "general", Visibility: "circle", SourceKind: &sourceKind, SourceID: &template.CalendarID}); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	h.Routes(mux)
	server := httptest.NewServer(mux)
	defer server.Close()
	call := func(arguments map[string]any) mcpToolCallResult {
		t.Helper()
		status, envelope := mcpRPC(t, server.URL+"/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "job_runs", "arguments": arguments}}, nil)
		if status != http.StatusOK {
			t.Fatalf("status = %d", status)
		}
		var result mcpToolCallResult
		decodeResult(t, envelope, &result)
		return result
	}
	first := call(map[string]any{"calendar_id": template.CalendarID, "limit": 2})
	if first.IsError || len(first.Content) != 1 {
		t.Fatalf("first = %+v", first)
	}
	var page map[string]any
	if err := json.Unmarshal([]byte(first.Content[0].Text), &page); err != nil {
		t.Fatal(err)
	}
	cursor, ok := page["next_cursor"].(string)
	if !ok || cursor == "" || len(page["work"].([]any)) != 2 {
		t.Fatalf("page = %v", page)
	}
	last := call(map[string]any{"calendar_id": template.CalendarID, "limit": 2, "cursor": cursor})
	if last.IsError || len(last.Content) != 1 {
		t.Fatalf("last = %+v", last)
	}
	if err := json.Unmarshal([]byte(last.Content[0].Text), &page); err != nil {
		t.Fatal(err)
	}
	if len(page["work"].([]any)) != 1 || page["next_cursor"] != nil {
		t.Fatalf("last page = %v", page)
	}
	if result := call(map[string]any{}); !result.IsError {
		t.Fatalf("missing identity accepted: %+v", result)
	}
	if result := call(map[string]any{"calendar_id": template.CalendarID, "cursor": "malformed"}); !result.IsError {
		t.Fatalf("malformed cursor accepted: %+v", result)
	}
}
