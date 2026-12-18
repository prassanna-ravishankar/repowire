package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
)

type fakeMachinesRelay struct {
	rows []map[string]any
	home string
	seen string
	err  error
}

func (f fakeMachinesRelay) Install() string { return "" }

func (f fakeMachinesRelay) MachineDescriptors(context.Context) ([]map[string]any, string, string, error) {
	return f.rows, f.home, f.seen, f.err
}

// GET /machines is this machine plus the relay's registry, its own row
// marked self; with the relay off this machine is alone and home.
func TestMachinesRoute(t *testing.T) {
	self := func() map[string]any {
		return map[string]any{"id": "laptop", "kind": "daemon", "capabilities": map[string]bool{"inbox": true}}
	}
	get := func(relay machinesLink) map[string]any {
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

// installRelay is a machines relay that knows this machine's install.
type installRelay struct {
	fakeMachinesRelay
	install string
}

func (r installRelay) Install() string { return r.install }

// PUT /machines/home naming this machine sends its install, so a reinstalled
// machine whose dial is refused takes home back over HTTP (#1582); naming
// another machine sends none.
func TestSetHomeSendsThisMachinesInstallOnlyForItself(t *testing.T) {
	var bodies []map[string]any
	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		bodies = append(bodies, b)
		_, _ = w.Write([]byte(`{"ok":true,"home_id":"desk"}`))
	}))
	t.Cleanup(relaySrv.Close)
	h := newTestHub(t)
	h.WithShares(&RelayConfig{Enabled: true, URL: "ws" + strings.TrimPrefix(relaySrv.URL, "http"), APIKey: "rw_test-key"})
	h.WithMachines(func() map[string]any { return map[string]any{"id": "desk"} }, installRelay{install: "install-new"})
	mux := http.NewServeMux()
	h.registerMachineRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	for _, id := range []string{"desk", "laptop"} {
		req, _ := http.NewRequest(http.MethodPut, srv.URL+"/machines/home", strings.NewReader(`{"id":"`+id+`"}`))
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("PUT %s = %v %v", id, resp, err)
		}
		resp.Body.Close()
	}
	if len(bodies) != 2 || bodies[0]["install"] != "install-new" || bodies[0]["id"] != "desk" || bodies[1]["install"] != nil || bodies[1]["id"] != "laptop" {
		t.Fatalf("relay saw %+v", bodies)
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

// GET /peers?machines=all is every machine's agents: this one's, then each
// other online machine's read through the relay as the web reads them. Rows
// name the machine by the relay's id; another machine's carry name@machine.
// One that went offline gives no rows and no error; one that fails is named.
func TestPeersOnEveryMachine(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		machine := r.Header.Get("X-Repowire-Machine")
		mu.Lock()
		asked = append(asked, machine+" "+r.URL.RawQuery)
		mu.Unlock()
		if r.Header.Get("X-API-Key") != "owner-key" || r.URL.Path != "/peers" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch machine {
		case "vm":
			// vm's daemon labels its agent for a viewer elsewhere and, as every
			// daemon does, not its human; a daemon before #832 publishes neither.
			_ = json.NewEncoder(w).Encode(map[string]any{"peers": []any{
				map[string]any{"peer_id": "p-gpu", "display_name": "trainer", "label": "Trainer", "remote_label": "Trainer on vm", "remote_name": "trainer@vm", "machine": "vm-container", "circle": "team"},
				map[string]any{"peer_id": "p-human", "display_name": "human", "role": "human", "remote_name": "human@vm", "machine": "vm-container", "circle": "team"},
				map[string]any{"peer_id": "p-old", "display_name": "legacy", "machine": "vm-container", "circle": "team"},
			}})
		case "gone":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "machine_offline"})
		default:
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	defer relaySrv.Close()
	h := newTestHub(t)
	path, pane := "/work/a", "%1"
	registerTestPeer(t, h, peer.AllocateParams{Circle: "team", Backend: proto.AgentClaudeCode, Role: proto.RoleAgent, Path: &path, PaneID: &pane, Machine: "laptop-hostname"})
	h.WithShares(&RelayConfig{Enabled: true, URL: "ws" + strings.TrimPrefix(relaySrv.URL, "http"), APIKey: "owner-key"})
	h.WithMachines(func() map[string]any { return map[string]any{"id": "laptop", "kind": "daemon"} },
		fakeMachinesRelay{home: "laptop", rows: []map[string]any{{"id": "laptop"}, {"id": "vm"}, {"id": "gone"}, {"id": "broken"}}})
	mux := http.NewServeMux()
	h.Routes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	out := decodeBody(t, httpGet(t, srv.URL+"/peers?machines=all&circle=team"))
	rows := anyList(out["peers"])
	if len(rows) != 4 {
		t.Fatalf("rows = %+v", out)
	}
	mine, _ := rows[0].(map[string]any)
	theirs, _ := rows[1].(map[string]any)
	if mine["machine"] != "laptop" || out["self"] != "laptop" {
		t.Fatalf("this machine's row = %+v, want machine laptop", mine)
	}
	if theirs["machine"] != "vm" || theirs["address"] != "p-gpu@vm" || theirs["display_name"] != "trainer@vm" || theirs["peer_id"] != "p-gpu" || theirs["label"] != "Trainer on vm" {
		t.Fatalf("vm's row = %+v", theirs)
	}
	// The human anywhere has no label: only rows their own machine labelled
	// are labelled across machines.
	if human, _ := rows[2].(map[string]any); human["role"] != "human" || human["label"] != nil || human["display_name"] != "human@vm" {
		t.Fatalf("vm's human = %+v", human)
	}
	if old, _ := rows[3].(map[string]any); old["display_name"] != "legacy@vm" || old["label"] != nil {
		t.Fatalf("an older daemon's row = %+v", old)
	}
	if partial := anyList(out["partial"]); len(partial) != 1 || partial[0] != "broken" {
		t.Fatalf("partial = %+v, want only broken", out["partial"])
	}
	mu.Lock()
	defer mu.Unlock()
	for _, a := range asked {
		if !strings.HasSuffix(a, " circle=team") {
			t.Fatalf("relay read %q, want the query without machines", a)
		}
	}
	// Without machines=all, /peers is this machine's, unchanged.
	if plain := decodeBody(t, httpGet(t, srv.URL+"/peers")); len(anyList(plain["peers"])) != 1 || plain["partial"] != nil {
		t.Fatalf("plain /peers = %+v", plain)
	}
}

// countingRelay answers MachineDescriptors once released, counting calls.
type countingRelay struct {
	fakeMachinesRelay
	calls   atomic.Int32
	release chan struct{}
}

func (c *countingRelay) MachineDescriptors(ctx context.Context) ([]map[string]any, string, string, error) {
	c.calls.Add(1)
	<-c.release
	return c.fakeMachinesRelay.MachineDescriptors(ctx)
}

// Concurrent machine reads share one relay round trip (#865), and each gets
// its own rows: one caller marking its row never touches another's.
func TestConcurrentMachineReadsShareOneRoundTrip(t *testing.T) {
	relay := &countingRelay{fakeMachinesRelay: fakeMachinesRelay{home: "laptop", rows: []map[string]any{{"id": "laptop"}, {"id": "vm"}}}, release: make(chan struct{})}
	h := newTestHub(t)
	var entered atomic.Int32 // machinesAnswer reads self just before the shared call
	h.WithMachines(func() map[string]any { entered.Add(1); return map[string]any{"id": "laptop", "kind": "daemon"} }, relay)
	const n = 10
	answers := make([]map[string]any, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			answers[i], _ = h.machinesAnswer(context.Background())
		}()
	}
	for entered.Load() < n || relay.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // from self() into the call in flight
	close(relay.release)
	wg.Wait()
	if got := relay.calls.Load(); got != 1 {
		t.Fatalf("relay round trips = %d, want 1", got)
	}
	first := answers[0]["machines"].([]map[string]any)
	first[0]["mutated"] = true
	for i, a := range answers[1:] {
		rows := a["machines"].([]map[string]any)
		if rows[0]["mutated"] != nil || rows[0]["self"] != true || len(rows) != 2 {
			t.Fatalf("answer %d shares rows or lost its marks: %+v", i+1, rows)
		}
	}
	// Once it returned, the next read asks the relay again: nothing is kept.
	relay.release = make(chan struct{})
	close(relay.release)
	h.machinesAnswer(context.Background())
	if got := relay.calls.Load(); got != 2 {
		t.Fatalf("a later read must ask again (no cache): %d round trips", got)
	}
}
