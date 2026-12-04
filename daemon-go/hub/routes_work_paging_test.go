package hub

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/state"
)

var allWorkStates = []string{"queued", "dispatching", "delivered", "running", "awaiting_input", "completed", "failed", "cancelled", "blocked", "expired", "unavailable"}

// pagingFixture seeds one work row per state, two rows per state for ties, and
// three calendar entries (active, paused, cancelled). Timestamps are fixed.
func pagingFixture(t *testing.T) *httptest.Server {
	t.Helper()
	srv, _ := pagingFixtureDB(t)
	return srv
}

// pagingFixtureDB is pagingFixture with the database, so a test can age rows.
func pagingFixtureDB(t *testing.T) (*httptest.Server, *sql.DB) {
	t.Helper()
	srv, raw, _ := pagingFixtureHub(t)
	return srv, raw
}

func pagingFixtureHub(t *testing.T) (*httptest.Server, *sql.DB, *Hub) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	seed, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Exec(workSchemaDDL); err != nil {
		t.Fatal(err)
	}
	seed.Close()
	store, err := state.NewStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	raw, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	for i, st := range allWorkStates {
		for k := 0; k < 2; k++ {
			w, err := store.CreateWork(ctx, state.WorkCreate{Title: st, Kind: "general", Visibility: "circle"})
			if err != nil {
				t.Fatal(err)
			}
			// Relative to now: failed work older than a week leaves Attention.
			ts := time.Now().UTC().Add(-time.Duration(len(allWorkStates)-i) * time.Hour).Format("2006-01-02T15:04:05.000000+00:00")
			if _, err := raw.Exec(`UPDATE tracked_work SET state = ?, updated_at = ? WHERE work_id = ?`, st, ts, w.WorkID); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, st := range []string{"active", "paused", "cancelled"} {
		e, err := store.CreateCalendarEntry(ctx, &state.CalendarEntry{Title: st, Kind: "general", Cron: "0 9 * * *", NextDueAt: "2026-12-01T09:00:00.000000+00:00", Visibility: "circle"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := raw.Exec(`UPDATE calendar_entries SET state = ? WHERE calendar_id = ?`, st, e.CalendarID); err != nil {
			t.Fatal(err)
		}
	}
	h := &Hub{work: &workRoutes{store: store}}
	mux := http.NewServeMux()
	h.registerWorkRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, raw, h
}

func getJobs(t *testing.T, srv *httptest.Server, path string) (int, map[string]any) {
	t.Helper()
	resp, err := http.Get(srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body
}

func states(items any) []string {
	var out []string
	for _, it := range items.([]any) {
		out = append(out, it.(map[string]any)["state"].(string))
	}
	sort.Strings(out)
	return out
}

// walk follows next_cursor and returns every work state and the recurring
// states, checking that recurring entries come on the first page only.
func walk(t *testing.T, srv *httptest.Server, query string) (work, recurring []string) {
	t.Helper()
	q, _ := url.ParseQuery(query)
	for page := 0; ; page++ {
		code, body := getJobs(t, srv, "/jobs?"+q.Encode())
		if code != http.StatusOK {
			t.Fatalf("%s page %d: %d %v", query, page, code, body)
		}
		next, hasNext := body["next_cursor"]
		if !hasNext {
			t.Fatalf("%s: a paged response must carry next_cursor", query)
		}
		work = append(work, states(body["work"])...)
		if page == 0 {
			recurring = states(body["recurring"])
		} else if len(body["recurring"].([]any)) != 0 {
			t.Fatalf("%s: recurring entries on page %d", query, page)
		}
		if next == nil {
			break
		}
		q.Set("cursor", next.(string))
	}
	sort.Strings(work)
	return work, recurring
}

// The groups are the dashboard's tabs: these predicates are JobsView.tsx's
// isAttentionItem, isActiveItem and matchesFilter.
func TestJobsGroupsMatchTheDashboardTabs(t *testing.T) {
	srv := pagingFixture(t)
	terminal := map[string]bool{"completed": true, "failed": true, "cancelled": true, "expired": true, "unavailable": true}
	attention := func(st string) bool { return st == "failed" || st == "unavailable" }
	activeWork := func(st string) bool { return !terminal[st] }
	activeCal := func(st string) bool { return st != "cancelled" }
	tabs := map[string]struct{ work, cal func(string) bool }{
		"all":       {func(string) bool { return true }, func(string) bool { return true }},
		"attention": {attention, func(string) bool { return false }},
		"active":    {activeWork, activeCal},
		"recurring": {func(string) bool { return false }, func(string) bool { return true }},
		"closed":    {func(st string) bool { return !activeWork(st) && !attention(st) }, func(st string) bool { return !activeCal(st) }},
	}
	for group, tab := range tabs {
		var wantWork, wantCal []string
		for _, st := range allWorkStates {
			if tab.work(st) {
				wantWork = append(wantWork, st, st)
			}
		}
		for _, st := range []string{"active", "paused", "cancelled"} {
			if tab.cal(st) {
				wantCal = append(wantCal, st)
			}
		}
		sort.Strings(wantWork)
		sort.Strings(wantCal)
		gotWork, gotCal := walk(t, srv, "view=summary&limit=3&group="+group)
		if strings.Join(gotWork, ",") != strings.Join(wantWork, ",") || strings.Join(gotCal, ",") != strings.Join(wantCal, ",") {
			t.Errorf("group %s: work %v recurring %v; want %v %v", group, gotWork, gotCal, wantWork, wantCal)
		}
	}
}

// Without limit or cursor the list is complete and shaped as before; the
// state rules (and their 400s) are unchanged.
func TestJobsUnpagedIsUnchanged(t *testing.T) {
	srv := pagingFixture(t)
	for _, tc := range []struct {
		query    string
		code     int
		work     int
		calendar int
	}{
		{"", 200, 22, 3},
		{"?view=summary", 200, 22, 3},
		{"?state=cancelled", 200, 2, 1},
		{"?state=failed", 200, 2, 0},
		{"?state=active", 400, 0, 0},
		{"?state=bogus", 400, 0, 0},
		{"?circle=nowhere", 200, 0, 0},
	} {
		code, body := getJobs(t, srv, "/jobs"+tc.query)
		if code != tc.code {
			t.Fatalf("%q: status %d, want %d (%v)", tc.query, code, tc.code, body)
		}
		if code != 200 {
			continue
		}
		if _, ok := body["next_cursor"]; ok || len(body) != 2 {
			t.Fatalf("%q: keys %v, want only work and recurring", tc.query, body)
		}
		if n, c := len(body["work"].([]any)), len(body["recurring"].([]any)); n != tc.work || c != tc.calendar {
			t.Fatalf("%q: %d work, %d recurring; want %d, %d", tc.query, n, c, tc.work, tc.calendar)
		}
	}
}

func TestJobsPagedRequests(t *testing.T) {
	srv := pagingFixture(t)
	for _, tc := range []struct {
		query string
		code  int
		work  int
	}{
		{"limit=0", 200, 1},
		{"limit=abc", 200, 22},
		{"limit=99999", 200, 22},
		{"cursor=not-a-cursor", 400, 0},
		{"cursor=bnVsbA", 400, 0}, // base64url of "null"
		{"limit=5&group=active&state=failed", 400, 0},
		{"group=active", 400, 0},
		{"limit=5&group=bogus", 400, 0},
		{"limit=50&state=cancelled", 200, 2},
		{"limit=50&state=active", 400, 0},
	} {
		code, body := getJobs(t, srv, "/jobs?"+tc.query)
		if code != tc.code {
			t.Fatalf("%q: status %d, want %d (%v)", tc.query, code, tc.code, body)
		}
		if code == 200 && len(body["work"].([]any)) != tc.work {
			t.Fatalf("%q: %d work, want %d", tc.query, len(body["work"].([]any)), tc.work)
		}
	}
	// state on a paged request keeps the complete list's calendar rule.
	_, body := getJobs(t, srv, "/jobs?limit=50&state=cancelled")
	if len(body["recurring"].([]any)) != 1 {
		t.Fatalf("paged state=cancelled: recurring %v, want the cancelled entry", body["recurring"])
	}
	// /work is the same route.
	if code, body := getJobs(t, srv, "/work?limit=1"); code != 200 || body["next_cursor"] == nil {
		t.Fatalf("/work?limit=1: %d %v", code, body)
	}
}

// job_list over real MCP: an omitted limit is the complete list; any given
// limit, 0 and negative included, pages (clamped to at least 1).
func TestMCPJobListLimitIsOptIn(t *testing.T) {
	h, _ := newMCPTestHub(t, config.MCPHTTPConfig{Enabled: true, RequireAuth: false, AllowUnauthenticatedLocalhost: true})
	store := newWorkTestStore(t)
	h.work = &workRoutes{store: store}
	for i := 0; i < 3; i++ {
		if _, err := store.CreateWork(context.Background(), state.WorkCreate{Title: fmt.Sprint(i), Kind: "general", Visibility: "circle"}); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	h.Routes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	call := func(args map[string]any) map[string]any {
		t.Helper()
		status, envelope := mcpRPC(t, srv.URL+"/mcp", map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": "job_list", "arguments": args},
		}, nil)
		if status != http.StatusOK {
			t.Fatalf("%v: status %d", args, status)
		}
		var result mcpToolCallResult
		decodeResult(t, envelope, &result)
		if result.IsError || len(result.Content) != 1 {
			t.Fatalf("%v: %+v", args, result.Content)
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(result.Content[0].Text), &body); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return body
	}
	for _, tc := range []struct {
		args  map[string]any
		work  int
		paged bool
	}{
		{map[string]any{}, 3, false},
		{map[string]any{"limit": 0}, 1, true},
		{map[string]any{"limit": -4}, 1, true},
		{map[string]any{"limit": 2}, 2, true},
		{map[string]any{"limit": 2, "view": "summary", "group": "attention"}, 0, true},
	} {
		body := call(tc.args)
		_, paged := body["next_cursor"]
		if len(body["work"].([]any)) != tc.work || paged != tc.paged {
			t.Fatalf("%v: %d work, paged %v; want %d, %v", tc.args, len(body["work"].([]any)), paged, tc.work, tc.paged)
		}
	}
}

// Failed or unavailable work older than a week is not in Attention ("needs
// you now") but in Closed; nothing is deleted.
func TestOldFailuresLeaveAttention(t *testing.T) {
	srv, raw := pagingFixtureDB(t)
	_, page := getJobs(t, srv, "/jobs?view=summary&limit=100&group=attention")
	before := len(anyList(page["work"]))
	old := time.Now().UTC().Add(-30 * 24 * time.Hour).Format("2006-01-02T15:04:05.000000+00:00")
	if _, err := raw.Exec(`UPDATE tracked_work SET updated_at = ? WHERE state = 'failed'`, old); err != nil {
		t.Fatal(err)
	}
	_, page = getJobs(t, srv, "/jobs?view=summary&limit=100&group=attention")
	if got := len(anyList(page["work"])); got != before-2 {
		t.Fatalf("attention after aging the failed work: %d, want %d", got, before-2)
	}
	gotWork, _ := walk(t, srv, "view=summary&limit=3&group=closed")
	failed := 0
	for _, st := range gotWork {
		if st == "failed" {
			failed++
		}
	}
	if failed != 2 {
		t.Fatalf("closed holds %d old failed, want 2 (%v)", failed, gotWork)
	}
}

// An unpaged list too large for its readers is refused with a flat 413 that
// says how to ask for less, rather than built.
func TestUnpagedJobsTooLargeIs413(t *testing.T) {
	srv := pagingFixture(t)
	saved := jobListMaxBytes
	jobListMaxBytes = 100
	t.Cleanup(func() { jobListMaxBytes = saved })
	code, body := getJobs(t, srv, "/jobs")
	detail, _ := body["detail"].(string)
	if code != http.StatusRequestEntityTooLarge || body["error"] != "list_too_large" || !strings.Contains(detail, "limit and cursor") {
		t.Fatalf("unpaged = %d %v", code, body)
	}
	if code, _ := getJobs(t, srv, "/jobs?view=summary&limit=3"); code != http.StatusOK {
		t.Fatalf("a page is still answered: %d", code)
	}
}

// Every row names its list view (group), by the same rule as the group
// queries, so a client grouping the default view itself agrees with them
// (old failures under closed, not attention).
func TestRowsCarryTheirGroup(t *testing.T) {
	srv, raw := pagingFixtureDB(t)
	old := time.Now().UTC().Add(-30 * 24 * time.Hour).Format("2006-01-02T15:04:05.000000+00:00")
	if _, err := raw.Exec(`UPDATE tracked_work SET updated_at = ? WHERE state = 'unavailable'`, old); err != nil {
		t.Fatal(err)
	}
	for _, group := range []string{"active", "attention", "closed"} {
		_, page := getJobs(t, srv, "/jobs?view=summary&limit=500&group="+group)
		for _, raw := range anyList(page["work"]) {
			if row := raw.(map[string]any); row["group"] != group {
				t.Errorf("group %s lists a %v row marked %v", group, row["state"], row["group"])
			}
		}
		for _, raw := range anyList(page["recurring"]) {
			row := raw.(map[string]any)
			if want := map[bool]string{true: "closed", false: "active"}[row["state"] == "cancelled"]; row["group"] != want {
				t.Errorf("recurring %v marked %v", row["state"], row["group"])
			}
		}
	}
	_, all := getJobs(t, srv, "/jobs?view=summary")
	for _, raw := range anyList(all["work"]) {
		if row := raw.(map[string]any); row["state"] == "unavailable" && row["group"] != "closed" {
			t.Errorf("an old unavailable row in the unpaged list is %v", row["group"])
		}
	}
}

// A failure exactly seven days old is included in Attention. Filtering and
// serialization must use that same instant even when real time is later.
func TestJobsRequestClockAtAttentionBoundary(t *testing.T) {
	_, raw, h := pagingFixtureHub(t)
	now := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	cut := now.Add(-attentionWindow).Format(time.RFC3339)
	if _, err := raw.Exec(`UPDATE tracked_work SET updated_at = ? WHERE state IN ('failed', 'unavailable')`, cut); err != nil {
		t.Fatal(err)
	}
	limit := 100
	for _, elapsed := range []time.Duration{0, time.Second} {
		at := now.Add(elapsed)
		wantGroup := "attention"
		if elapsed > 0 {
			wantGroup = "closed"
		}
		for _, summary := range []bool{false, true} {
			view := "full"
			if summary {
				view = "summary"
			}
			for _, group := range []string{"attention", "closed", "all", "unpaged"} {
				req := workListRequest{View: view, Group: group, Limit: &limit}
				if group == "unpaged" {
					req.Group, req.Limit = "", nil
				}
				body, err := h.jobListAt(context.Background(), req, at)
				if err != nil {
					t.Fatal(err)
				}
				failures := 0
				for _, row := range body["work"].([]map[string]any) {
					if row["state"] != "failed" && row["state"] != "unavailable" {
						continue
					}
					failures++
					if row["group"] != wantGroup {
						t.Errorf("at %s view %s group %s: failure labelled %v, want %s", at, view, group, row["group"], wantGroup)
					}
				}
				wantCount := 4
				if (group == "attention" || group == "closed") && group != wantGroup {
					wantCount = 0
				}
				if failures != wantCount {
					t.Errorf("at %s view %s group %s: %d failures, want %d", at, view, group, failures, wantCount)
				}
			}
		}
	}
}
