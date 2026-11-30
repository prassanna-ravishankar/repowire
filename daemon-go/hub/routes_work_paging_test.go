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

	"github.com/repowire/repowire/daemon-go/state"
)

var allWorkStates = []string{"queued", "dispatching", "delivered", "running", "awaiting_input", "completed", "failed", "cancelled", "blocked", "expired", "unavailable"}

// pagingFixture seeds one work row per state, two rows per state for ties, and
// three calendar entries (active, paused, cancelled). Timestamps are fixed.
func pagingFixture(t *testing.T) *httptest.Server {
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
			ts := fmt.Sprintf("2026-11-30T%02d:00:00.000000+00:00", i)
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
	return srv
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
