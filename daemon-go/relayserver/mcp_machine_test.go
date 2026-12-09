package relayserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket/wsjson"
)

// A tool's machine: the one named, else home, else the only machine online.
// It never picks among several, and never falls back from an offline home
// or an offline named machine.
func TestMCPMachineChoice(t *testing.T) {
	s := New("")
	g := oauthGrant{UserID: "owner"}
	pick := func(named string) (string, string) {
		t.Helper()
		conn, err := s.mcpMachine(g, named)
		if err != nil {
			return "", err.Error()
		}
		return conn.daemonID, ""
	}
	s.registerConn(&daemonConn{userID: "owner", daemonID: "laptop"})
	if got, err := pick(""); got != "laptop" {
		t.Fatalf("no home, one machine: %q %s", got, err)
	}
	s.registerConn(&daemonConn{userID: "owner", daemonID: "desktop"})
	if got, err := pick(""); got != "" || !strings.Contains(err, "desktop, laptop") {
		t.Fatalf("no home, two machines: %q %s", got, err)
	}
	if got, _ := pick("desktop"); got != "desktop" {
		t.Fatalf("named: %q", got)
	}
	if got, err := pick("phone"); got != "" || !strings.Contains(err, "phone") || !strings.Contains(err, "machines") {
		t.Fatalf("named offline: %q %s", got, err)
	}
	if err := s.tokens.putHome("owner", homeRow{Machine: "laptop"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := pick(""); got != "laptop" {
		t.Fatalf("home: %q", got)
	}
	if err := s.tokens.putHome("owner", homeRow{Machine: "studio"}); err != nil {
		t.Fatal(err)
	}
	if got, err := pick(""); got != "" || !strings.Contains(err, "studio is offline") {
		t.Fatalf("home offline: %q %s", got, err)
	}
	// Another owner's machine is not reachable by name.
	if got, _ := (func() (string, string) {
		conn, err := s.mcpMachine(oauthGrant{UserID: "stranger"}, "laptop")
		if err != nil {
			return "", err.Error()
		}
		return conn.daemonID, ""
	})(); got != "" {
		t.Fatalf("another owner's machine: %q", got)
	}
}

// A daemon that cannot take a remote app's follow-up is told to update and
// gets nothing; a zero wait reaches the daemon as a short one, which a
// daemon from before #1017 would otherwise hold until the tunnel gave up.
func TestMCPOlderDaemon(t *testing.T) {
	relay := New("")
	server := httptest.NewServer(relay.Handler())
	t.Cleanup(server.Close)
	key := "rw_test-older-daemon"
	conn := connectDaemonAs(t, server.URL, key, "m1")
	requests := make(chan map[string]any, 4)
	go func() {
		for {
			var request map[string]any
			if wsjson.Read(context.Background(), conn, &request) != nil {
				return
			}
			raw, _ := base64.StdEncoding.DecodeString(stringValue(request["body"]))
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			requests <- map[string]any{"path": request["path"], "query": request["query_string"], "body": body}
			answer := `{"status":"ok","capabilities":{"ask_pull_delivery":true}}`
			switch request["path"] {
			case "/health":
			case "/asks/pending":
				answer = `{"asks":[{"correlation_id":"ask-1","to_peer":"w","text":"q","created_at":"t"}]}`
			default:
				answer = `{"status":"pending"}`
			}
			_ = wsjson.Write(context.Background(), conn, map[string]any{
				"type": "http_response", "request_id": request["request_id"], "status": 200,
				"headers": map[string]string{}, "body": base64.StdEncoding.EncodeToString([]byte(answer)),
			})
		}
	}()
	g := oauthGrant{UserID: "token-" + secretHash(key), ID: "g1"}
	m1 := relay.daemon(g.UserID, "m1")
	err := relay.needCapability(context.Background(), g, m1, "asker_follow_up", "it cannot add to a thread from a remote app; nothing was sent")
	if err == nil || !strings.Contains(err.Error(), "update Repowire on machine m1") {
		t.Fatalf("older daemon: %v", err)
	}
	if got := <-requests; got["path"] != "/health" {
		t.Fatalf("capability check asked %v", got)
	}
	if _, err := relay.mcpWait(context.Background(), g, m1, "ask-1", 0); err != nil {
		t.Fatal(err)
	}
	got := <-requests
	if body := got["body"].(map[string]any); got["path"] != "/asks/ask-1/wait" || body["timeout_seconds"] != 0.1 || body["peer_id"] != "relay-mcp-g1" {
		t.Fatalf("zero wait sent %v", got)
	}
	if _, err := relay.mcpWait(context.Background(), g, m1, "ask-1", 21); err == nil {
		t.Fatal("a wait over 20 seconds was accepted")
	}
	select {
	case extra := <-requests:
		t.Fatalf("a refused wait reached the daemon: %v", extra)
	default:
	}
	// inbox on a daemon from before #1114: open threads only, asked as before.
	if has, err := relay.hasCapability(context.Background(), g, m1, "ask_answered_listing"); err != nil || has {
		t.Fatalf("older daemon has ask_answered_listing: %v %v", has, err)
	}
	<-requests
	rows, truncated, err := relay.mcpThreads(context.Background(), g, m1, false)
	if err != nil || truncated || len(rows) != 1 || rows[0]["status"] != nil {
		t.Fatalf("older daemon threads %v %v %v", rows, truncated, err)
	}
	if got := <-requests; got["path"] != "/asks/pending" || strings.Contains(stringValue(got["query"]), "include") {
		t.Fatalf("older daemon asked %v", got)
	}
}
