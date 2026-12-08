package relayserver

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/repowire/repowire/daemon-go/relay"
)

// fakeMachine is a daemon on the relay: it says hello, keeps the relay's
// answers, and answers every tunneled request with its own id, the path and
// the query it was sent, so a test sees where a request landed.
type fakeMachine struct {
	id   string
	conn *websocket.Conn
	acks chan map[string]any
}

func dialMachine(t *testing.T, serverURL, key, id, install string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	url := relayWebSocketURL(serverURL, id)
	if install != "" {
		url += "&install=" + install
	}
	return websocket.Dial(ctx, url, keyHeader(key))
}

func startMachine(t *testing.T, serverURL, key, id, install string, hello map[string]any) *fakeMachine {
	t.Helper()
	conn, _, err := dialMachine(t, serverURL, key, id, install)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	waitForDaemon(t, serverURL, key, id)
	m := &fakeMachine{id: id, conn: conn, acks: make(chan map[string]any, 8)}
	go func() {
		for {
			var msg map[string]any
			if wsjson.Read(context.Background(), conn, &msg) != nil {
				return
			}
			switch msg["type"] {
			case "machine_hello_ack":
				m.acks <- msg
			case "http_request":
				body, _ := json.Marshal(map[string]any{"machine": id, "path": msg["path"], "query": msg["query_string"]})
				_ = wsjson.Write(context.Background(), conn, map[string]any{"type": "http_response", "request_id": msg["request_id"], "status": 200,
					"headers": map[string]string{"Content-Type": "application/json"}, "body": base64.StdEncoding.EncodeToString(body)})
			}
		}
	}()
	if hello != nil {
		frame := map[string]any{"type": "machine_hello"}
		for k, v := range hello {
			frame[k] = v
		}
		if err := wsjson.Write(context.Background(), conn, frame); err != nil {
			t.Fatal(err)
		}
		m.ack(t)
	}
	return m
}

func (m *fakeMachine) ack(t *testing.T) map[string]any {
	t.Helper()
	select {
	case ack := <-m.acks:
		return ack
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: no machine_hello_ack", m.id)
		return nil
	}
}

func inboxHello(backends ...string) map[string]any {
	list := []any{}
	for _, b := range backends {
		list = append(list, b)
	}
	return map[string]any{"kind": "daemon", "backends": list, "version": "0.22.0", "schema": 24,
		"capabilities": map[string]any{"inbox": true, "spawn": true, "conversation": true}}
}

func getJSON(t *testing.T, req *http.Request) (int, map[string]any) {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

// A machine describes itself; the first with an inbox becomes home and
// stays home; GET /api/v1/machines lists the descriptors.
func TestMachinesRegistryAndHome(t *testing.T) {
	server := httptest.NewServer(New("").Handler())
	t.Cleanup(server.Close)
	key := "rw_test-machines-key"
	laptop := startMachine(t, server.URL, key, "laptop", "inst-laptop", inboxHello("claude-code", "codex"))
	_ = laptop
	vm := startMachine(t, server.URL, key, "vm", "inst-vm", inboxHello("pi"))
	ack := laptop.acks
	_ = ack
	// vm's own ack came first in startMachine; read it again from the list.
	code, list := getJSON(t, cookieRequest(t, http.MethodGet, server.URL+"/api/v1/machines", key, nil))
	if code != 200 || list["home_id"] != "laptop" {
		t.Fatalf("machines = %d %+v", code, list)
	}
	rows, _ := list["machines"].([]any)
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	first, _ := rows[0].(map[string]any)
	caps, _ := first["capabilities"].(map[string]any)
	if first["id"] != "laptop" || first["home"] != true || first["kind"] != "daemon" || caps["spawn"] != true || caps["inbox"] != true || first["version"] != "0.22.0" {
		t.Fatalf("laptop row = %+v", first)
	}
	if backends, _ := first["backends"].([]any); len(backends) != 2 || backends[0] != "claude-code" {
		t.Fatalf("laptop backends = %+v", first["backends"])
	}
	if second, _ := rows[1].(map[string]any); second["id"] != "vm" || second["home"] != false {
		t.Fatalf("vm row = %+v", second)
	}
	_ = vm

	// The human moves home on purpose; both machines hear it.
	req := cookieRequest(t, http.MethodPut, server.URL+"/api/v1/machines/home", key, putBody(t, map[string]any{"id": "vm"}))
	if code, out := getJSON(t, req); code != 200 || out["home_id"] != "vm" {
		t.Fatalf("set home = %d %+v", code, out)
	}
	if a := laptop.ack(t); a["home"] != false || a["home_id"] != "vm" {
		t.Fatalf("laptop told %+v", a)
	}
	if a := vm.ack(t); a["home"] != true {
		t.Fatalf("vm told %+v", a)
	}
	// A machine without an inbox cannot be home; an offline one is 404.
	startMachine(t, server.URL, key, "ci", "inst-ci", map[string]any{"kind": "daemon", "capabilities": map[string]any{"spawn": true}})
	if code, _ := getJSON(t, cookieRequest(t, http.MethodPut, server.URL+"/api/v1/machines/home", key, putBody(t, map[string]any{"id": "ci"}))); code != http.StatusConflict {
		t.Fatalf("home without inbox = %d", code)
	}
	if code, out := getJSON(t, cookieRequest(t, http.MethodPut, server.URL+"/api/v1/machines/home", key, putBody(t, map[string]any{"id": "gone"}))); code != 404 || out["error"] != "machine_offline" {
		t.Fatalf("offline home = %d %+v", code, out)
	}
}

// A request names its machine by header or (for EventSource) query
// parameter; without either it goes to home; an offline home never falls
// back to another machine.
func TestTunnelTargetsAMachine(t *testing.T) {
	server := httptest.NewServer(New("").Handler())
	t.Cleanup(server.Close)
	key := "rw_test-target-key"
	laptop := startMachine(t, server.URL, key, "laptop", "inst-laptop", inboxHello("claude-code"))
	startMachine(t, server.URL, key, "vm", "inst-vm", inboxHello("pi"))

	landed := func(req *http.Request) (int, map[string]any) { return getJSON(t, req) }
	if code, out := landed(cookieRequest(t, http.MethodGet, server.URL+"/peers", key, nil)); code != 200 || out["machine"] != "laptop" {
		t.Fatalf("no header = %d %+v, want home", code, out)
	}
	req := cookieRequest(t, http.MethodGet, server.URL+"/peers", key, nil)
	req.Header.Set(machineHeader, "vm")
	if code, out := landed(req); code != 200 || out["machine"] != "vm" {
		t.Fatalf("header = %d %+v", code, out)
	}
	if code, out := landed(cookieRequest(t, http.MethodGet, server.URL+"/peers?machine=vm&status=online", key, nil)); code != 200 || out["machine"] != "vm" || out["query"] != "status=online" {
		t.Fatalf("query parameter = %d %+v (the parameter is the relay's, not forwarded)", code, out)
	}
	req = cookieRequest(t, http.MethodGet, server.URL+"/peers?machine=laptop", key, nil)
	req.Header.Set(machineHeader, "vm")
	if _, out := landed(req); out["machine"] != "vm" {
		t.Fatalf("header must win over the parameter: %+v", out)
	}
	req = cookieRequest(t, http.MethodGet, server.URL+"/peers", key, nil)
	req.Header.Set(machineHeader, "gone")
	if code, out := landed(req); code != 404 || out["error"] != "machine_offline" {
		t.Fatalf("offline machine = %d %+v", code, out)
	}

	// Home goes offline: 503 with the online machines, never vm by itself.
	_ = laptop.conn.Close(websocket.StatusNormalClosure, "")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if code, _ := getJSON(t, cookieRequest(t, http.MethodGet, server.URL+"/peers", key, nil)); code == http.StatusServiceUnavailable {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	code, out := landed(cookieRequest(t, http.MethodGet, server.URL+"/peers", key, nil))
	if machines, _ := out["machines"].([]any); code != 503 || out["error"] != "home_offline" || out["home_id"] != "laptop" || len(machines) != 1 || machines[0] != "vm" {
		t.Fatalf("home offline = %d %+v", code, out)
	}
	if detail, _ := out["detail"].(string); !strings.HasPrefix(detail, "Home machine laptop is offline (last seen ") || out["home_seen_at"] == nil {
		t.Fatalf("home offline wording = %+v", out)
	}
	// The list says the same, so a surface can word it without a 503.
	if code, list := getJSON(t, cookieRequest(t, http.MethodGet, server.URL+"/api/v1/machines", key, nil)); code != 200 || list["home_id"] != "laptop" || list["home_seen_at"] != out["home_seen_at"] {
		t.Fatalf("machines with home offline = %d %+v", code, list)
	}
}

// Daemons too old to say hello pin no home: requests go to the earliest
// connected, the same one every time.
func TestTunnelWithoutHelloIsStable(t *testing.T) {
	server := httptest.NewServer(New("").Handler())
	t.Cleanup(server.Close)
	key := "rw_test-old-daemons"
	startMachine(t, server.URL, key, "first", "", nil)
	time.Sleep(5 * time.Millisecond)
	startMachine(t, server.URL, key, "second", "", nil)
	for range 5 {
		if code, out := getJSON(t, cookieRequest(t, http.MethodGet, server.URL+"/peers", key, nil)); code != 200 || out["machine"] != "first" {
			t.Fatalf("old daemons = %d %+v, want the earliest", code, out)
		}
	}
	_, list := getJSON(t, cookieRequest(t, http.MethodGet, server.URL+"/api/v1/machines", key, nil))
	rows, _ := list["machines"].([]any)
	if row, _ := rows[0].(map[string]any); len(rows) != 2 || row["kind"] != "daemon" || row["home"] != false {
		t.Fatalf("an old daemon's row = %+v", list)
	}
}

// A second machine with a connected id is refused; the same install
// reconnecting replaces its old connection, as before.
func TestMachineIDTaken(t *testing.T) {
	server := httptest.NewServer(New("").Handler())
	t.Cleanup(server.Close)
	key := "rw_test-taken-key"
	startMachine(t, server.URL, key, "laptop", "inst-a", inboxHello())
	if _, resp, err := dialMachine(t, server.URL, key, "laptop", "inst-b"); err == nil || resp == nil || resp.StatusCode != http.StatusConflict {
		t.Fatalf("a second install as laptop = %v %+v, want 409", err, resp)
	}
	if code, out := getJSON(t, cookieRequest(t, http.MethodGet, server.URL+"/peers", key, nil)); code != 200 || out["machine"] != "laptop" {
		t.Fatalf("the first laptop was displaced: %d %+v", code, out)
	}
	conn, _, err := dialMachine(t, server.URL, key, "laptop", "inst-a")
	if err != nil {
		t.Fatalf("the same install reconnecting was refused: %v", err)
	}
	_ = conn.CloseNow()
}

// Home is stored: a relay restart keeps it, so a reconnecting second
// machine never takes it.
func TestHomeSurvivesARelayRestart(t *testing.T) {
	db := filepath.Join(t.TempDir(), "relay.db")
	start := func() *httptest.Server {
		s := New("")
		if err := s.EnableShareStore(db); err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(s.Handler())
		return server
	}
	key := "rw_test-home-store"
	first := start()
	startMachine(t, first.URL, key, "laptop", "inst-laptop", inboxHello())
	first.Close()

	second := start()
	t.Cleanup(second.Close)
	vm := startMachine(t, second.URL, key, "vm", "inst-vm", nil)
	if err := wsjson.Write(context.Background(), vm.conn, map[string]any{"type": "machine_hello", "kind": "daemon", "capabilities": map[string]any{"inbox": true}}); err != nil {
		t.Fatal(err)
	}
	if a := vm.ack(t); a["home"] != false || a["home_id"] != "laptop" {
		t.Fatalf("after a restart vm was told %+v, want laptop still home", a)
	}
}

func putBody(t *testing.T, v any) io.Reader {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(raw)
}

// The daemon's relay client says hello on connect, with its install id, and
// learns whether it is home; a second install under the same name is
// refused, and MachineDescriptors lists both views of the registry.
func TestRelayClientHelloAndHome(t *testing.T) {
	server := httptest.NewServer(New("").Handler())
	t.Cleanup(server.Close)
	ctx := context.Background()
	key := "rw_test-client-hello"
	url := "ws" + strings.TrimPrefix(server.URL, "http")
	hello := func() map[string]any {
		return map[string]any{"id": "laptop", "kind": "daemon", "backends": []string{"claude-code"}, "capabilities": map[string]bool{"inbox": true, "spawn": true}, "version": "0.22.0", "schema": 24}
	}
	client := relay.NewClient(url, key, "laptop", "http://127.0.0.1:1").WithMachine("inst-a", hello)
	client.Start(ctx)
	t.Cleanup(client.Stop)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if known, home, homeID := client.Home(); known {
			if !home || homeID != "laptop" {
				t.Fatalf("home = %v %q", home, homeID)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the relay never answered machine_hello")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if status := client.Status().HealthMap(); status["home"] != true || status["home_id"] != "laptop" {
		t.Fatalf("health relay block = %+v", status)
	}
	rows, home, _, err := client.MachineDescriptors(ctx)
	if err != nil || home != "laptop" || len(rows) != 1 || rows[0]["id"] != "laptop" {
		t.Fatalf("descriptors = %+v %q %v", rows, home, err)
	}
	if caps, _ := rows[0]["capabilities"].(map[string]any); caps["spawn"] != true {
		t.Fatalf("capabilities = %+v", rows[0]["capabilities"])
	}
	if _, homeID, seen, err := client.HomeStatus(ctx); err != nil || homeID != "laptop" || seen == "" {
		t.Fatalf("home status = %q %q %v", homeID, seen, err)
	}
	// Another install with this hostname never displaces it.
	twin := relay.NewClient(url, key, "laptop", "http://127.0.0.1:1").WithMachine("inst-b", hello)
	twin.Start(ctx)
	t.Cleanup(twin.Stop)
	time.Sleep(300 * time.Millisecond)
	if twin.Status().Connected {
		t.Fatal("a second install connected as laptop")
	}
	if !client.Status().Connected {
		t.Fatal("the first laptop lost its connection to a same-named twin")
	}
}

// Review of #803: a renamed host (same install, new id) stays home at once;
// home never moves to another machine by itself, however long it is gone
// (the human moves it on purpose); the human can make a daemon too old to
// say hello home.
func TestHomeFollowsARenameAndNeverMovesByItself(t *testing.T) {
	server := httptest.NewServer(New("").Handler())
	t.Cleanup(server.Close)
	key := "rw_test-home-moves"
	old := startMachine(t, server.URL, key, "MBP", "inst-laptop", inboxHello())
	_ = old.conn.Close(websocket.StatusNormalClosure, "")
	renamed := startMachine(t, server.URL, key, "MBP-2", "inst-laptop", nil)
	if err := wsjson.Write(context.Background(), renamed.conn, map[string]any{"type": "machine_hello", "kind": "daemon", "capabilities": map[string]any{"inbox": true}}); err != nil {
		t.Fatal(err)
	}
	if a := renamed.ack(t); a["home"] != true || a["home_id"] != "MBP-2" {
		t.Fatalf("a renamed host was told %+v, want home", a)
	}
	if code, out := getJSON(t, cookieRequest(t, http.MethodGet, server.URL+"/peers", key, nil)); code != 200 || out["machine"] != "MBP-2" {
		t.Fatalf("after a rename = %d %+v", code, out)
	}

	// Home never moves to another machine by itself, however long it is
	// gone: another inbox machine's hello leaves it where it is.
	server2 := New("")
	srv2 := httptest.NewServer(server2.Handler())
	t.Cleanup(srv2.Close)
	key2 := "rw_test-home-stays"
	laptop := startMachine(t, srv2.URL, key2, "laptop", "inst-a", inboxHello())
	_ = laptop.conn.Close(websocket.StatusNormalClosure, "")
	waitGone(t, server2, key2, "laptop")
	row, _ := server2.tokens.homeRow(server2Key(key2))
	row.SeenAt = time.Now().Add(-30 * 24 * time.Hour)
	_ = server2.tokens.putHome(server2Key(key2), row)
	vm := startMachine(t, srv2.URL, key2, "vm", "inst-b", nil)
	if err := wsjson.Write(context.Background(), vm.conn, map[string]any{"type": "machine_hello", "kind": "daemon", "capabilities": map[string]any{"inbox": true}}); err != nil {
		t.Fatal(err)
	}
	if a := vm.ack(t); a["home"] != false || a["home_id"] != "laptop" {
		t.Fatalf("vm was told %+v, want laptop still home", a)
	}

	// The human can choose a daemon that never said hello.
	startMachine(t, srv2.URL, key2, "old", "", nil)
	if code, out := getJSON(t, cookieRequest(t, http.MethodPut, srv2.URL+"/api/v1/machines/home", key2, putBody(t, map[string]any{"id": "old"}))); code != 200 || out["home_id"] != "old" {
		t.Fatalf("home on a daemon without hello = %d %+v", code, out)
	}
}

func server2Key(key string) string {
	k, _ := newTokenStore().validate(key)
	return k.UserID
}

func waitGone(t *testing.T, s *Server, key, id string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for s.daemon(server2Key(key), id) != nil {
		if time.Now().After(deadline) {
			t.Fatalf("%s never disconnected", id)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A share goes to the machine that made it, not home.
func TestShareGoesToItsMachine(t *testing.T) {
	relay := New("")
	server := httptest.NewServer(relay.Handler())
	t.Cleanup(server.Close)
	key := "rw_test-share-machine"
	startMachine(t, server.URL, key, "laptop", "inst-a", inboxHello())
	startMachine(t, server.URL, key, "vm", "inst-b", inboxHello())
	req, _ := http.NewRequest(http.MethodPost, server.URL+"/api/v1/share", putBody(t, map[string]any{"peer_name": "worker", "peer_id": "repow-1-w", "machine": "vm", "permissions": "rw"}))
	req.Header.Set("X-API-Key", key)
	code, share := getJSON(t, req)
	if code != 200 || share["share_id"] == nil {
		t.Fatalf("create share = %d %+v", code, share)
	}
	ask, _ := http.NewRequest(http.MethodPost, server.URL+"/s/"+share["share_id"].(string)+"/ask", putBody(t, map[string]any{"text": "hi"}))
	if code, out := getJSON(t, ask); code != 200 || out["machine"] != "vm" {
		t.Fatalf("share ask = %d %+v, want it on vm", code, out)
	}
}

// A shares table made before the machine column gains it.
func TestShareStoreAddsTheMachineColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE relay_shares (share_id TEXT PRIMARY KEY, user_id TEXT NOT NULL, peer_name TEXT NOT NULL, peer_id TEXT NOT NULL DEFAULT '', permissions TEXT NOT NULL, created_at INTEGER NOT NULL, expires_at INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO relay_shares VALUES ('sh_old','u','w','','ro',1,NULL)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for range 2 { // and opening again is fine
		s := New("")
		if err := s.EnableShareStore(path); err != nil {
			t.Fatalf("open an old share store: %v", err)
		}
		share, ok, err := s.tokens.share("sh_old")
		if err != nil || !ok || share.Machine != "" {
			t.Fatalf("old share = %+v %v %v", share, ok, err)
		}
	}
}

// The daemon's own /machines is reachable through the tunnel (it goes to
// home, which answers with self), so the hosted dashboard uses the same
// path as the local one.
func TestTunnelCarriesMachines(t *testing.T) {
	server := httptest.NewServer(New("").Handler())
	t.Cleanup(server.Close)
	key := "rw_test-tunnel-machines"
	startMachine(t, server.URL, key, "laptop", "inst-a", inboxHello())
	for _, req := range []*http.Request{
		cookieRequest(t, http.MethodGet, server.URL+"/machines", key, nil),
		cookieRequest(t, http.MethodPut, server.URL+"/machines/home", key, putBody(t, map[string]any{"id": "laptop"})),
	} {
		if code, out := getJSON(t, req); code != 200 || out["machine"] != "laptop" || out["path"] != req.URL.Path {
			t.Fatalf("%s %s = %d %+v", req.Method, req.URL.Path, code, out)
		}
	}
}
