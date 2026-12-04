package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/state"
)

func runHistoryFixture(t *testing.T) (*Hub, *state.Store, *state.CalendarEntry) {
	t.Helper()
	store := newWorkTestStore(t)
	entry, err := store.CreateCalendarEntry(context.Background(), &state.CalendarEntry{Title: "Same title", Kind: "general", Cron: "0 9 * * *", NextDueAt: "2026-12-06T09:00:00Z", Visibility: "private"})
	if err != nil {
		t.Fatal(err)
	}
	return &Hub{work: &workRoutes{store: store}, authToken: "sandbox-token"}, store, entry
}

func historyGet(t *testing.T, h *Hub, path, token string) (int, map[string]any) {
	t.Helper()
	mux := http.NewServeMux()
	h.registerWorkRoutes(mux)
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err, rec.Body.String())
	}
	return rec.Code, body
}

func historyWork(t *testing.T, store *state.Store, calendarID, sourceKind, due string) *state.TrackedWork {
	t.Helper()
	w, err := store.CreateWork(context.Background(), state.WorkCreate{Title: "Same title", SourceKind: &sourceKind, SourceID: &calendarID, Visibility: "private", Request: map[string]any{"execution": map[string]any{"schedule": map[string]any{"due_at": due}, "prompt": map[string]any{"body": "private long prompt"}}}, Provenance: map[string]any{"runner": map[string]any{"attempts": []any{"first", "retry"}}}})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestJobRunsHTTPIdentityPagingAndSummary(t *testing.T) {
	h, store, entry := runHistoryFixture(t)
	for _, due := range []string{"2026-12-04T12:00:00+02:00", "2026-12-04T10:00:00Z", "not-a-date"} {
		historyWork(t, store, entry.CalendarID, "calendar", due)
	}
	historyWork(t, store, "cal-other", "calendar", "2026-12-05T10:00:00Z")
	historyWork(t, store, entry.CalendarID, "ask", "2026-12-05T10:00:00Z")
	path := "/jobs/" + entry.CalendarID + "/runs"
	if code, _ := historyGet(t, h, path, ""); code != 401 {
		t.Fatalf("unauthorized %d", code)
	}
	code, body := historyGet(t, h, path+"?limit=1", "sandbox-token")
	if code != 200 {
		t.Fatal(code, body)
	}
	seen := map[string]bool{}
	for {
		rows := body["work"].([]any)
		if len(rows) != 1 {
			t.Fatal(body)
		}
		row := rows[0].(map[string]any)
		id := row["work_id"].(string)
		if seen[id] {
			t.Fatalf("duplicate %s", id)
		}
		seen[id] = true
		if row["source_id"] != entry.CalendarID || row["source_kind"] != "calendar" || row["visibility"] != "private" {
			t.Fatal(row)
		}
		if _, ok := row["runner"]; ok {
			t.Fatal("full runner on summary", row)
		}
		if _, ok := row["provenance"]; ok {
			t.Fatal("provenance on summary", row)
		}
		if exec, ok := row["execution"].(map[string]any); ok && exec["prompt"] != nil {
			t.Fatal("prompt on summary", row)
		}
		if row["timestamp_basis"] == "scheduled" && row["scheduled_due_at"] != "2026-12-04T10:00:00Z" {
			t.Fatal(row)
		}
		cursor, more := body["next_cursor"].(string)
		if !more {
			break
		}
		code, body = historyGet(t, h, path+"?limit=1&cursor="+cursor, "sandbox-token")
		if code != 200 {
			t.Fatal(code, body)
		}
	}
	if len(seen) != 3 {
		t.Fatalf("got %d runs", len(seen))
	}
	// Cancellation doesn't erase the configuration identity or its retained runs.
	if _, err := store.CancelCalendarEntry(context.Background(), entry.CalendarID, ""); err != nil {
		t.Fatal(err)
	}
	if code, body := historyGet(t, h, path, "sandbox-token"); code != 200 || len(body["work"].([]any)) != 3 {
		t.Fatal(code, body)
	}
	if code, _ := historyGet(t, h, "/jobs/cal-missing/runs", "sandbox-token"); code != 404 {
		t.Fatal(code)
	}
}

func TestJobRunsCursorAndLimitContract(t *testing.T) {
	h, store, entry := runHistoryFixture(t)
	for range 14 {
		historyWork(t, store, entry.CalendarID, "calendar", "2026-12-04T10:00:00Z")
	}
	path := "/jobs/" + entry.CalendarID + "/runs"
	for _, tc := range []struct {
		query string
		n     int
	}{{"", 12}, {"?limit=garbage", 12}, {"?limit=99999999999999999999999999", 12}, {"?limit=-1", 1}, {"?limit=0", 1}, {"?limit=101", 14}} {
		code, body := historyGet(t, h, path+tc.query, "sandbox-token")
		if code != 200 || len(body["work"].([]any)) != tc.n {
			t.Fatal(tc, code, body)
		}
	}
	_, body := historyGet(t, h, path+"?limit=1", "sandbox-token")
	cursor := body["next_cursor"].(string)
	decoded, err := decodeRunCursor(cursor, entry.CalendarID)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*workRunCursor){func(c *workRunCursor) { c.Version = 2 }, func(c *workRunCursor) { c.CalendarID = "cal-other" }, func(c *workRunCursor) { c.Basis = "unknown" }, func(c *workRunCursor) { c.At = "" }, func(c *workRunCursor) { c.Basis = "created" }, func(c *workRunCursor) { c.At = "2025-01-01T00:00:00.000000000Z" }} {
		bad := decoded
		change(&bad)
		if code, _ := historyGet(t, h, path+"?cursor="+encodeRunCursor(bad), "sandbox-token"); code != 400 {
			t.Fatal("accepted", bad, code)
		}
	}
	for _, bad := range []string{"invalid", "e30", strings.Repeat("x", 2049)} {
		if code, _ := historyGet(t, h, path+"?cursor="+bad, "sandbox-token"); code != 400 {
			t.Fatal(code)
		}
	}
}

func TestJobRunsPageBoundedAndUnavailable(t *testing.T) {
	h, _, entry := runHistoryFixture(t)
	old := jobListMaxBytes
	jobListMaxBytes = 10
	defer func() { jobListMaxBytes = old }()
	if code, _ := historyGet(t, h, "/jobs/"+entry.CalendarID+"/runs", "sandbox-token"); code != 413 {
		t.Fatal(code)
	}
	h.work = nil
	if code, _ := historyGet(t, h, "/jobs/"+entry.CalendarID+"/runs", "sandbox-token"); code != 503 {
		t.Fatal(code)
	}
}
