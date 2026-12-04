package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// A bare `jobs list` reads summaries, a page per group, active first then
// attention, and says how to ask for the rest; it never asks for the
// unpaged full list (24 MB on a store of 1,600 finished jobs).
func TestBareJobsListIsASummary(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.RawQuery)
		mu.Unlock()
		q := r.URL.Query()
		page := map[string]any{"work": []any{map[string]any{"work_id": "w-" + q.Get("group")}}, "recurring": []any{}, "next_cursor": nil}
		if q.Get("group") == "attention" {
			page["next_cursor"] = "c2"
		}
		_ = json.NewEncoder(w).Encode(page)
	}))
	defer server.Close()
	c := &client{base: server.URL, http: server.Client()}
	out := captureStdout(t, func() {
		if code := listJobsSummary(c); code != 0 {
			t.Fatalf("exit %d", code)
		}
	})
	if len(asked) != 2 || !strings.Contains(asked[0], "group=active") || !strings.Contains(asked[1], "group=attention") {
		t.Fatalf("asked %v", asked)
	}
	for _, q := range asked {
		if !strings.Contains(q, "view=summary") || !strings.Contains(q, "limit=50") {
			t.Fatalf("not a summary page: %q", q)
		}
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	more, _ := got["more"].([]any)
	if got["active"] == nil || got["attention"] == nil || len(more) != 2 || !strings.Contains(more[0].(string), "--cursor c2") {
		t.Fatalf("output = %v", got)
	}
}
