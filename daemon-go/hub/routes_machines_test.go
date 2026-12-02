package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeMachinesRelay struct {
	rows []map[string]any
	home string
	seen string
	err  error
}

func (f fakeMachinesRelay) MachineDescriptors(context.Context) ([]map[string]any, string, string, error) {
	return f.rows, f.home, f.seen, f.err
}

// GET /machines is this machine plus the relay's registry, its own row
// marked self; with the relay off this machine is alone and home.
func TestMachinesRoute(t *testing.T) {
	self := func() map[string]any {
		return map[string]any{"id": "laptop", "kind": "daemon", "capabilities": map[string]bool{"inbox": true}}
	}
	get := func(relay machinesRelay) map[string]any {
		t.Helper()
		h := newTestHub(t)
		if relay == nil {
			h.WithMachines(self, nil)
		} else {
			h.WithMachines(self, relay)
		}
		mux := http.NewServeMux()
		h.registerMachineRoutes(mux)
		srv := httptest.NewServer(mux)
		t.Cleanup(srv.Close)
		resp, err := http.Get(srv.URL + "/machines")
		if err != nil {
			t.Fatal(err)
		}
		return decodeBody(t, resp)
	}
	alone := get(nil)
	rows := anyList(alone["machines"])
	if row, _ := rows[0].(map[string]any); len(rows) != 1 || alone["home_id"] != "laptop" || row["self"] != true || row["home"] != true {
		t.Fatalf("relay off = %+v", alone)
	}
	both := get(fakeMachinesRelay{home: "vm", rows: []map[string]any{{"id": "laptop", "home": false}, {"id": "vm", "home": true}}})
	rows = anyList(both["machines"])
	first, _ := rows[0].(map[string]any)
	second, _ := rows[1].(map[string]any)
	if len(rows) != 2 || both["home_id"] != "vm" || both["self"] != "laptop" || first["self"] != true || second["self"] != nil || both["home_seen_at"] != nil {
		t.Fatalf("with the relay = %+v", both)
	}
	offline := get(fakeMachinesRelay{home: "vm", seen: "2026-12-02T17:00:00Z", rows: []map[string]any{{"id": "laptop", "home": false}}})
	if offline["home_id"] != "vm" || offline["home_seen_at"] != "2026-12-02T17:00:00Z" {
		t.Fatalf("home offline = %+v", offline)
	}
	down := get(fakeMachinesRelay{err: errors.New("relay down")})
	if row, _ := anyList(down["machines"])[0].(map[string]any); down["home_id"] != "" || down["relay_error"] == nil || row["home"] != nil {
		t.Fatalf("relay not answering = %+v (claims nothing about home)", down)
	}
}

// PUT /machines/home forwards the human's choice to the relay with the relay
// key; with the relay off this machine is home and there is nothing to move.
func TestSetHomeForwardsToTheRelay(t *testing.T) {
	var got struct {
		method, path, key string
		body              map[string]any
	}
	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.method, got.path, got.key = r.Method, r.URL.Path, r.Header.Get("X-API-Key")
		_ = json.NewDecoder(r.Body).Decode(&got.body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"home_id":"vm"}`))
	}))
	t.Cleanup(relaySrv.Close)
	h := newTestHub(t)
	h.WithShares(&RelayConfig{Enabled: true, URL: "ws" + strings.TrimPrefix(relaySrv.URL, "http"), APIKey: "rw_test-key"})
	mux := http.NewServeMux()
	h.registerMachineRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	req, _ := http.NewRequest(http.MethodPut, srv.URL+"/machines/home", strings.NewReader(`{"id":"vm"}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	out := decodeBody(t, resp)
	if resp.StatusCode != 200 || out["home_id"] != "vm" || got.method != http.MethodPut || got.path != "/api/v1/machines/home" || got.key != "rw_test-key" || got.body["id"] != "vm" {
		t.Fatalf("set home = %d %+v; relay saw %+v", resp.StatusCode, out, got)
	}
	off := newTestHub(t)
	mux = http.NewServeMux()
	off.registerMachineRoutes(mux)
	srv2 := httptest.NewServer(mux)
	t.Cleanup(srv2.Close)
	req, _ = http.NewRequest(http.MethodPut, srv2.URL+"/machines/home", strings.NewReader(`{"id":"vm"}`))
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("relay off = %v %v", resp, err)
	}
}

// list_peers says why a reserved circle has no other machine's agents, only
// while circles span machines, after the rows.
func TestReservedCircleNote(t *testing.T) {
	want := "\n# circle 1 is local only: its agents don't share it with your other machines. Name the tmux session to share it (tmux rename-session team)."
	if got := reservedCircleNote(true, "1"); got != want {
		t.Fatalf("note = %q", got)
	}
	for _, c := range []struct {
		cross  bool
		circle string
	}{{false, "1"}, {true, "team"}, {true, "*"}, {true, ""}} {
		if got := reservedCircleNote(c.cross, c.circle); got != "" {
			t.Fatalf("note(%v, %q) = %q, want none", c.cross, c.circle, got)
		}
	}
	if got := reservedCircleNote(true, "default"); !strings.HasPrefix(got, "\n# circle default is local only") {
		t.Fatalf("default = %q", got)
	}
}
