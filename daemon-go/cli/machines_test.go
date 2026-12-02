package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// repowire machines lists the daemon's GET /machines; machines home moves
// home through PUT /machines/home.
func TestMachinesCommand(t *testing.T) {
	var got []string
	var homeBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodPut {
			_ = json.NewDecoder(r.Body).Decode(&homeBody)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "home_id": "vm"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"home_id": "laptop", "self": "laptop", "machines": []any{
			map[string]any{"id": "laptop", "self": true, "home": true, "kind": "daemon", "backends": []any{"claude-code"}, "capabilities": map[string]any{"spawn": true, "inbox": true}},
		}})
	}))
	defer server.Close()
	c := &client{base: server.URL, http: server.Client()}
	for _, argv := range [][]string{nil, {"list", "--json"}, {"home", "vm"}} {
		if code := machinesCommand(c, argv); code != 0 {
			t.Fatalf("machines %v exited %d", argv, code)
		}
	}
	if joined := strings.Join(got, ","); joined != "GET /machines,GET /machines,PUT /machines/home" || homeBody["id"] != "vm" {
		t.Fatalf("requests = %s, home body %+v", joined, homeBody)
	}
	if code := machinesCommand(c, []string{"home"}); code != 2 {
		t.Fatalf("machines home without an id exited %d, want usage", code)
	}
	if names := flagNames(map[string]any{"spawn": true, "inbox": true, "push": false}); strings.Join(names, ",") != "inbox,spawn" {
		t.Fatalf("flags = %v", names)
	}
}
