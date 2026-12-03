package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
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

// With home offline the CLI prints the one human sentence every surface
// shows, then the way to move home on its own line.
func TestMachinesHomeOffline(t *testing.T) {
	seen := time.Now().Add(-5*time.Minute - 10*time.Second).UTC().Format(time.RFC3339)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"home_id": "vm", "home_seen_at": seen, "self": "laptop", "machines": []any{
			map[string]any{"id": "laptop", "self": true, "home": false, "kind": "daemon"},
		}})
	}))
	defer server.Close()
	c := &client{base: server.URL, http: server.Client()}
	out := captureStdout(t, func() {
		if code := machinesCommand(c, nil); code != 0 {
			t.Fatalf("machines exited %d", code)
		}
	})
	want := "\nYour home machine, vm, is offline (last seen 5 min ago). Your inbox and messages wait there until it is back.\n`repowire machines home MACHINE_ID` moves home.\n"
	if !strings.HasSuffix(out, want) {
		t.Fatalf("output = %q, want suffix %q", out, want)
	}
	now := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	for at, want := range map[string]string{
		"2026-12-02T17:59:30Z": "just now", "2026-12-02T15:10:00Z": "2 hr ago",
		"2026-12-01T12:00:00Z": "1 day ago", "2026-11-28T18:00:00Z": "4 days ago", "": "",
	} {
		if got := seenAgo(at, now); got != want {
			t.Errorf("seenAgo(%q) = %q, want %q", at, got, want)
		}
	}
}

func captureStdout(t *testing.T, run func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		raw, _ := io.ReadAll(r)
		done <- string(raw)
	}()
	defer func() { os.Stdout = old }()
	run()
	_ = w.Close()
	os.Stdout = old
	return <-done
}

// peer list --all-machines: MACHINE first with the relay's ids, another
// machine's agents by name@machine, and unreadable machines named after.
func TestRenderMachinePeers(t *testing.T) {
	var b strings.Builder
	renderMachinePeers(&b, map[string]any{"partial": []any{"broken"}, "peers": []any{
		map[string]any{"machine": "laptop", "display_name": "api", "status": "online", "role": "agent", "backend": "claude-code", "circle": "team", "peer_id": "p-1"},
		map[string]any{"machine": "vm", "address": "p-gpu@vm", "display_name": "trainer@vm", "status": "busy", "backend": "pi", "circle": "team", "peer_id": "p-gpu"},
	}})
	want := "MACHINE  NAME        STATUS  ROLE   BACKEND      CIRCLE  PEER_ID\n" +
		"laptop   api         online  agent  claude-code  team    p-1\n" +
		"vm       trainer@vm  busy    agent  pi           team    p-gpu\n" +
		"\nCould not read the agents on broken just now; they're not listed.\n"
	if b.String() != want {
		t.Fatalf("output =\n%s\nwant\n%s", b.String(), want)
	}
}

// The CLI's machine notices are sentences: this machine's row is marked
// "(this machine)", as the web marks it, and a relay that does not answer
// is one sentence, its reason left to --json.
func TestMachinesNotices(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"home_id": "", "self": "laptop", "relay_error": "relay not connected", "machines": []any{
			map[string]any{"id": "laptop", "self": true, "kind": "daemon"},
		}})
	}))
	defer server.Close()
	c := &client{base: server.URL, http: server.Client()}
	out := captureStdout(t, func() { machinesCommand(c, nil) })
	if !strings.Contains(out, "laptop (this machine)") || !strings.HasSuffix(out, "\nThe relay isn't answering, so only this machine is listed.\n") || strings.Contains(out, "relay not connected") {
		t.Fatalf("output = %q", out)
	}
	var b strings.Builder
	renderMachinePeers(&b, map[string]any{"relay_error": "relay not connected"})
	if b.String() != "No peers.\n\nThe relay isn't answering, so only this machine is listed.\n" {
		t.Fatalf("peers output = %q", b.String())
	}
}

// Lists read "a, b and c" on every surface (no Oxford comma).
func TestJoinAnd(t *testing.T) {
	for want, names := range map[string][]string{"": nil, "a": {"a"}, "a and b": {"a", "b"}, "a, b and c": {"a", "b", "c"}} {
		if got := joinAnd(names); got != want {
			t.Fatalf("joinAnd(%v) = %q, want %q", names, got, want)
		}
	}
	var b strings.Builder
	renderMachinePeers(&b, map[string]any{"partial": []any{"vm", "gpu", "ci"}})
	if !strings.HasSuffix(b.String(), "\nCould not read the agents on vm, gpu and ci just now; they're not listed.\n") {
		t.Fatalf("notice = %q", b.String())
	}
}
