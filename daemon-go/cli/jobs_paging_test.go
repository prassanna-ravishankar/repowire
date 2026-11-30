package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestDecodeResponseFailsLoudly(t *testing.T) {
	if _, err := decodeResponse([]byte(strings.Repeat("x", maxResponse+1))); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("oversized: err = %v, want a size error", err)
	}
	if _, err := decodeResponse([]byte(`{"work": [`)); err == nil {
		t.Fatal("truncated JSON must be an error, not an empty result")
	}
	if m, err := decodeResponse([]byte(`[{"share_id":"s1"}]`)); err != nil || len(m["items"].([]any)) != 1 {
		t.Fatalf("list: %v, %v; want it under items", m, err)
	}
	if m, err := decodeResponse([]byte("  ")); err != nil || len(m) != 0 {
		t.Fatalf("empty body: %v, %v; want an empty result", m, err)
	}
}

// fakeJobs serves /jobs from pages keyed by cursor; legacy answers like a
// daemon that does not page.
func fakeJobs(t *testing.T, legacy bool) (*client, *[]url.Values) {
	t.Helper()
	var seen []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		seen = append(seen, q)
		var body map[string]any
		switch {
		case legacy:
			body = map[string]any{"work": []any{map[string]any{"job_id": "a"}, map[string]any{"job_id": "b"}, map[string]any{"job_id": "c"}}, "recurring": []any{}}
		case q.Get("cursor") == "":
			body = map[string]any{"work": []any{map[string]any{"job_id": "a"}, map[string]any{"job_id": "b"}}, "recurring": []any{map[string]any{"calendar_id": "cal-1"}}, "next_cursor": "p2"}
		default:
			body = map[string]any{"work": []any{map[string]any{"job_id": "c"}}, "recurring": []any{}, "next_cursor": nil}
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	return &client{base: srv.URL, http: srv.Client()}, &seen
}

func TestWalkJobsFollowsTheCursor(t *testing.T) {
	c, seen := fakeJobs(t, false)
	all, err := walkJobs(c, url.Values{"view": {"summary"}})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(all["work"].([]any)); n != 3 || all["next_cursor"] != nil || len(all["recurring"].([]any)) != 1 {
		t.Fatalf("merged: %v", all)
	}
	if len(*seen) != 2 || (*seen)[0].Get("limit") != "500" || (*seen)[1].Get("cursor") != "p2" {
		t.Fatalf("requests: %v", *seen)
	}
}

func TestWalkJobsOnAnOlderDaemon(t *testing.T) {
	c, _ := fakeJobs(t, true)
	all, err := walkJobs(c, url.Values{})
	if err != nil || len(all["work"].([]any)) != 3 {
		t.Fatalf("legacy --all: %v, %v; want its complete list", all, err)
	}
	if _, err := walkJobs(c, url.Values{"group": {"attention"}}); err == nil || !strings.Contains(err.Error(), "--group") {
		t.Fatalf("legacy --group: err = %v, want a refusal (the daemon never applied it)", err)
	}
	if _, err := jobsPage(c, url.Values{"limit": {"2"}, "group": {"active"}}); err == nil {
		t.Fatal("legacy --limit --group must be refused too")
	}
}
