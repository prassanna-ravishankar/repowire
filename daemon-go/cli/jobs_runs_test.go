package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

// Forward the identity and opaque cursor, without fetching all recorded runs.
func TestJobsRunsForwardsOnePage(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodGet || r.URL.Path != "/jobs/cal-one/runs" || r.URL.Query().Get("limit") != "2" || r.URL.Query().Get("cursor") != "opaque+/=" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"work": []any{map[string]any{"work_id": "work-one", "timestamp_basis": "scheduled"}}, "next_cursor": "next-page"})
	}))
	defer server.Close()
	endpoint, _ := url.Parse(server.URL)
	pinDaemon(t, endpoint)
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("REPOWIRE_CONFIG", configPath)
	if err := os.WriteFile(configPath, []byte(fmt.Sprintf("daemon:\n  host: %s\n  port: %s\n", endpoint.Hostname(), endpoint.Port())), 0o600); err != nil {
		t.Fatal(err)
	}
	output := captureStdout(t, func() {
		if code := executeRoot([]string{"jobs", "runs", "cal-one", "--limit", "2", "--cursor", "opaque+/=", "--json"}); code != 0 {
			t.Fatalf("exit = %d", code)
		}
	})
	var page map[string]any
	if err := json.Unmarshal([]byte(output), &page); err != nil {
		t.Fatal(err)
	}
	if requests != 1 || page["next_cursor"] != "next-page" || len(page["work"].([]any)) != 1 {
		t.Fatalf("requests=%d page=%v", requests, page)
	}
}
