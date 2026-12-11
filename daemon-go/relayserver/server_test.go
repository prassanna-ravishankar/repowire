package relayserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func relayWebSocketURL(base, daemonID string) string {
	return "ws" + strings.TrimPrefix(base, "http") + "/ws/relay?daemon_id=" + daemonID
}

// keyHeader carries the relay key on a dial, as the daemon sends it.
func keyHeader(key string) *websocket.DialOptions {
	return &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + key}}}
}

func connectDaemon(t *testing.T, serverURL, key string) *websocket.Conn {
	return connectDaemonAs(t, serverURL, key, "test-daemon")
}

func connectDaemonAs(t *testing.T, serverURL, key, daemonID string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, relayWebSocketURL(serverURL, daemonID), keyHeader(key))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	waitForDaemon(t, serverURL, key, daemonID)
	return conn
}

// waitForDaemon blocks until the relay lists daemonID. The WebSocket handshake
// (and so relay.Client's Connected status) completes before relayWebSocket
// registers the connection, so a request sent right away can find it offline.
func waitForDaemon(t *testing.T, serverURL, key, daemonID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequest(http.MethodGet, serverURL+"/api/v1/daemons", nil)
		req.Header.Set("X-API-Key", key)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			var daemons []struct {
				DaemonID string `json:"daemon_id"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&daemons)
			resp.Body.Close()
			for _, d := range daemons {
				if d.DaemonID == daemonID {
					return
				}
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("daemon %s never registered", daemonID)
}

func TestDaemonFramesAreNotForwardedBetweenDaemons(t *testing.T) {
	server := httptest.NewServer(New("").Handler())
	t.Cleanup(server.Close)
	key := "rw_test-cross-daemon-key"
	first := connectDaemonAs(t, server.URL, key, "first")
	second := connectDaemonAs(t, server.URL, key, "second")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for _, frameType := range []string{"relay_query", "relay_notify", "relay_broadcast", "relay_response"} {
		if err := wsjson.Write(ctx, first, map[string]any{
			"type": frameType, "target_daemon_id": "second", "correlation_id": "cid-1",
		}); err != nil {
			t.Fatal(err)
		}
	}
	readCtx, readCancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer readCancel()
	var frame map[string]any
	if err := wsjson.Read(readCtx, second, &frame); err == nil {
		t.Fatalf("relay forwarded a daemon frame to another daemon: %v", frame)
	}
}

func cookieRequest(t *testing.T, method, url, key string, body io.Reader) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: "rw_token", Value: key})
	return req
}

func TestTunnelRoundTrip(t *testing.T) {
	server := httptest.NewServer(New("").Handler())
	t.Cleanup(server.Close)
	key := "rw_test-connector-key"
	conn := connectDaemon(t, server.URL, key)

	done := make(chan struct{})
	go func() {
		defer close(done)
		var request map[string]any
		if wsjson.Read(context.Background(), conn, &request) != nil {
			return
		}
		if request["type"] != "http_request" || request["path"] != "/peers" {
			t.Errorf("unexpected tunnel request: %v", request)
			return
		}
		_ = wsjson.Write(context.Background(), conn, map[string]any{
			"type": "http_response", "request_id": request["request_id"], "status": 200,
			"headers": map[string]string{"Content-Type": "application/json"},
			"body":    base64.StdEncoding.EncodeToString([]byte(`[{"display_name":"worker"}]`)),
		})
	}()

	resp, err := http.DefaultClient.Do(cookieRequest(t, http.MethodGet, server.URL+"/peers", key, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "worker") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	<-done
}

func TestEventStreamUsesStreamFrames(t *testing.T) {
	server := httptest.NewServer(New("").Handler())
	t.Cleanup(server.Close)
	key := "rw_test-stream-key"
	conn := connectDaemon(t, server.URL, key)

	query := make(chan any, 1)
	go func() {
		var request map[string]any
		if wsjson.Read(context.Background(), conn, &request) != nil {
			return
		}
		query <- request["query_string"]
		id := request["request_id"]
		_ = wsjson.Write(context.Background(), conn, map[string]any{"type": "http_stream_start", "request_id": id, "status": 200, "headers": map[string]string{"Content-Type": "text/event-stream"}})
		_ = wsjson.Write(context.Background(), conn, map[string]any{"type": "http_stream_chunk", "request_id": id, "body": base64.StdEncoding.EncodeToString([]byte("data: {\"type\":\"peer_online\"}\n\n"))})
		_ = wsjson.Write(context.Background(), conn, map[string]any{"type": "http_stream_end", "request_id": id})
	}()

	resp, err := http.DefaultClient.Do(cookieRequest(t, http.MethodGet, server.URL+"/events/stream?surface=dashboard", key, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "peer_online") {
		t.Fatalf("stream body = %q", body)
	}
	// The owner's dashboard reaches the daemon as its inbox surface.
	if got := <-query; got != "surface=dashboard" {
		t.Fatalf("query_string = %v", got)
	}
}

func TestShareStreamNeverCarriesTheInbox(t *testing.T) {
	for _, tc := range []struct {
		event map[string]any
		want  bool
	}{
		{map[string]any{"type": "chat_turn", "peer": "worker"}, true},
		{map[string]any{"type": "inbox_item", "from": "worker", "item_id": "inb-1"}, false},
		{map[string]any{"type": "inbox_updated", "from": "worker", "item_id": "inb-1"}, false},
		{map[string]any{"type": "conversation_item", "peer": "worker", "item_id": "inb-1"}, false},
		{map[string]any{"type": "activity_item", "peer": "worker", "item_id": "msg-1"}, false},
		{map[string]any{"type": "chat_turn", "peer": "other"}, false},
	} {
		if got := (ShareToken{PeerName: "worker"}).shows(tc.event); got != tc.want {
			t.Errorf("%v: shown=%v, want %v", tc.event, got, tc.want)
		}
	}
}

// A share made with a peer_id follows the peer, not its name (#652): after
// the shared session is renamed its events still show, and events of a peer
// that later takes the old name never do. The inbox stays out either way.
func TestShareByPeerIDSurvivesARename(t *testing.T) {
	share := ShareToken{PeerName: "worker", PeerID: "repow-1-aaaa"}
	for _, tc := range []struct {
		event map[string]any
		want  bool
	}{
		{map[string]any{"type": "chat_turn", "peer_id": "repow-1-aaaa", "peer": "worker-renamed"}, true},
		{map[string]any{"type": "notification", "from": "x", "to": "worker-renamed", "to_peer_id": "repow-1-aaaa"}, true},
		{map[string]any{"type": "peer_renamed", "peer_id": "repow-1-aaaa", "old_name": "worker", "new_name": "worker-renamed"}, true},
		{map[string]any{"type": "chat_turn", "peer_id": "repow-1-bbbb", "peer": "worker"}, false},
		{map[string]any{"type": "inbox_item", "to_peer_id": "repow-1-aaaa"}, false},
		{map[string]any{"type": "conversation_item", "peer_id": "repow-1-aaaa", "kind": "ask", "state": "open"}, false},
		{map[string]any{"type": "activity_item", "peer_id": "repow-1-aaaa", "item_type": "message"}, false},
		// A runtime session id or a name that equals the shared id is not the
		// shared peer: another peer's turn stays out of the share.
		{map[string]any{"type": "chat_turn", "peer_id": "repow-1-bbbb", "session_id": "repow-1-aaaa"}, false},
		{map[string]any{"type": "chat_turn", "session_id": "repow-1-aaaa"}, false},
		{map[string]any{"type": "spawn_seed_waiting", "from_peer": "repow-1-aaaa"}, false},
	} {
		if got := share.shows(tc.event); got != tc.want {
			t.Errorf("%v: shown=%v, want %v", tc.event, got, tc.want)
		}
	}
	if got := share.address(); got != "repow-1-aaaa" {
		t.Errorf("address = %q, want the peer_id", got)
	}
	if got := (ShareToken{PeerName: "worker"}).address(); got != "worker" {
		t.Errorf("address without a peer_id = %q, want the name", got)
	}
}

func TestShareLifecycleAndViewer(t *testing.T) {
	server := httptest.NewServer(New("").Handler())
	t.Cleanup(server.Close)
	key := "rw_test-share-key"
	_ = connectDaemon(t, server.URL, key)

	req, _ := http.NewRequest(http.MethodPost, server.URL+"/api/v1/share", strings.NewReader(`{"peer_name":"worker","permissions":"rw"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var share ShareToken
	if err := json.NewDecoder(resp.Body).Decode(&share); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || share.ShareID == "" {
		t.Fatalf("status=%d share=%+v", resp.StatusCode, share)
	}

	view, err := http.Get(server.URL + "/s/" + share.ShareID)
	if err != nil {
		t.Fatal(err)
	}
	defer view.Body.Close()
	html, _ := io.ReadAll(view.Body)
	page := string(html)
	if !strings.Contains(page, "@worker") || strings.Contains(page, "{{SHARE}}") || !strings.Contains(page, "/s/"+share.ShareID+"/ask") {
		t.Fatalf("bad viewer page: %s", page)
	}

	revoke, _ := http.NewRequest(http.MethodDelete, server.URL+"/api/v1/share/"+share.ShareID, nil)
	revoke.Header.Set("X-API-Key", key)
	revoked, err := http.DefaultClient.Do(revoke)
	if err != nil {
		t.Fatal(err)
	}
	_ = revoked.Body.Close()
	missing, err := http.Get(server.URL + "/s/" + share.ShareID)
	if err != nil {
		t.Fatal(err)
	}
	defer missing.Body.Close()
	if missing.StatusCode != http.StatusNotFound {
		t.Fatalf("revoked share status=%d", missing.StatusCode)
	}
}

func TestTokenStoreExpiryAndRegistrationIsolation(t *testing.T) {
	store := newTokenStore()
	first := store.register(httptest.NewRequest(http.MethodPost, "/api/v1/register", nil))
	if second := store.register(httptest.NewRequest(http.MethodPost, "/api/v1/register", nil)); second.Key == first.Key || second.UserID == first.UserID {
		t.Fatalf("public registration reused an identity: %q != %q", second.Key, first.Key)
	}
	share, _ := store.createShare("user", "worker", "", "", "ro", time.Nanosecond)
	time.Sleep(time.Millisecond)
	if _, ok, _ := store.share(share.ShareID); ok {
		t.Fatal("expired share remained valid")
	}
}

func TestTunnelPathCoversDashboardWithoutExposingMCP(t *testing.T) {
	for _, path := range []string{
		"/answer", "/circles/default/orchestrator", "/panes/orphans", "/peers/worker/timeline",
		"/reviews", "/schedules", "/sessions/rw-1/controls/resume", "/spawn/config", "/traces/trace-1", "/work",
		// The app (#679): the durable message record, and an ask's thread.
		"/messages", "/messages/msg-1", "/wire/threads", "/wire/threads/ask-1",
	} {
		if !isTunnelPath(path) {
			t.Errorf("dashboard path %q is not tunneled", path)
		}
	}
	for _, path := range []string{"/mcp", "/mcp/tools", "/not-a-daemon-route", "/messagesx", "/wirex"} {
		if isTunnelPath(path) {
			t.Errorf("path %q must not be tunneled", path)
		}
	}
}

// TestTunnelCarriesTheInbox (review of #478): the hosted dashboard reads and
// answers the inbox through the cookie tunnel, like every other daemon route.
func TestTunnelCarriesTheInbox(t *testing.T) {
	server := httptest.NewServer(New("").Handler())
	t.Cleanup(server.Close)
	key := "rw_test-inbox-key"
	conn := connectDaemon(t, server.URL, key)

	type seen struct{ method, path, query, body string }
	requests := make(chan seen, 3)
	go func() {
		for {
			var request map[string]any
			if wsjson.Read(context.Background(), conn, &request) != nil {
				return
			}
			body, _ := base64.StdEncoding.DecodeString(stringValue(request["body"]))
			requests <- seen{stringValue(request["method"]), stringValue(request["path"]), stringValue(request["query_string"]), string(body)}
			_ = wsjson.Write(context.Background(), conn, map[string]any{
				"type": "http_response", "request_id": request["request_id"], "status": 200,
				"headers": map[string]string{"Content-Type": "application/json"},
				"body":    base64.StdEncoding.EncodeToString([]byte(`{"ok":true}`)),
			})
		}
	}()

	for _, tc := range []struct{ method, url, body string }{
		{http.MethodGet, "/inbox?limit=100", ""},
		{http.MethodPost, "/inbox/inb-1/read", `{"surface":"dashboard"}`},
		{http.MethodPost, "/inbox/inb-1/reply", `{"surface":"dashboard","text":"yes"}`},
	} {
		resp, err := http.DefaultClient.Do(cookieRequest(t, tc.method, server.URL+tc.url, key, strings.NewReader(tc.body)))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %s = %d", tc.method, tc.url, resp.StatusCode)
		}
		got := <-requests
		path, query, _ := strings.Cut(tc.url, "?")
		if got.method != tc.method || got.path != path || got.query != query || got.body != tc.body {
			t.Fatalf("daemon saw %+v for %s %s", got, tc.method, tc.url)
		}
	}

	// Without the owner's cookie the tunnel sends the browser to sign in
	// rather than 404ing, and never reaches the daemon.
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noFollow.Get(server.URL + "/inbox")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound || len(requests) != 0 {
		t.Fatalf("unauthenticated /inbox = %d, daemon requests %d", resp.StatusCode, len(requests))
	}
}

// TestShareStreamRouteDropsInboxEvents drives a share viewer's stream: the
// viewer's own query never reaches the daemon (no ?surface=dashboard
// spoofing), and inbox events are dropped even when split across chunks.
func TestShareStreamRouteDropsInboxEvents(t *testing.T) {
	server := httptest.NewServer(New("").Handler())
	t.Cleanup(server.Close)
	key := "rw_test-share-inbox-key"
	conn := connectDaemon(t, server.URL, key)

	req, _ := http.NewRequest(http.MethodPost, server.URL+"/api/v1/share", strings.NewReader(`{"peer_name":"worker","permissions":"ro"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var share ShareToken
	_ = json.NewDecoder(resp.Body).Decode(&share)
	_ = resp.Body.Close()
	if share.ShareID == "" {
		t.Fatalf("share not created: %d", resp.StatusCode)
	}

	query := make(chan string, 1)
	go func() {
		var request map[string]any
		if wsjson.Read(context.Background(), conn, &request) != nil {
			return
		}
		query <- stringValue(request["query_string"])
		id := request["request_id"]
		chunk := func(s string) {
			_ = wsjson.Write(context.Background(), conn, map[string]any{"type": "http_stream_chunk", "request_id": id, "body": base64.StdEncoding.EncodeToString([]byte(s))})
		}
		_ = wsjson.Write(context.Background(), conn, map[string]any{"type": "http_stream_start", "request_id": id, "status": 200})
		chunk(`data: {"type":"inbox_item","from":"wor`)
		chunk(`ker","item_id":"inb-1"}` + "\n\n" + `data: {"type":"chat_turn","pe`)
		chunk(`er":"worker","text":"visible"}` + "\n\n" + `data: {"type":"inbox_updated","from":"worker"}` + "\n\n")
		_ = wsjson.Write(context.Background(), conn, map[string]any{"type": "http_stream_end", "request_id": id})
	}()

	stream, err := http.Get(server.URL + "/s/" + share.ShareID + "/stream?surface=dashboard")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	body, _ := io.ReadAll(stream.Body)
	select {
	case got := <-query:
		if got != "" {
			t.Fatalf("a share viewer's query reached the daemon: %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("the share stream never reached the daemon (status %d)", stream.StatusCode)
	}
	if !strings.Contains(string(body), "visible") || strings.Contains(string(body), "inbox_") {
		t.Fatalf("share stream body = %q", body)
	}
}

func TestTunnelAcceptsBearerKeyAndStripsIt(t *testing.T) {
	server := httptest.NewServer(New("").Handler())
	t.Cleanup(server.Close)
	key := "rw_test-native-client-key"
	conn := connectDaemon(t, server.URL, key)

	done := make(chan struct{})
	go func() {
		defer close(done)
		var request map[string]any
		if wsjson.Read(context.Background(), conn, &request) != nil {
			return
		}
		for name := range request["headers"].(map[string]any) {
			if lower := strings.ToLower(name); lower == "authorization" || lower == "x-api-key" {
				t.Errorf("relay key forwarded to daemon in %s", name)
			}
		}
		_ = wsjson.Write(context.Background(), conn, map[string]any{
			"type": "http_response", "request_id": request["request_id"], "status": 200,
			"headers": map[string]string{}, "body": "",
		})
	}()

	req, _ := http.NewRequest(http.MethodGet, server.URL+"/peers", nil)
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bearer tunnel status = %d", resp.StatusCode)
	}
	<-done

	bad, _ := http.NewRequest(http.MethodGet, server.URL+"/peers", nil)
	bad.Header.Set("Authorization", "Bearer nope")
	resp, err = http.DefaultClient.Do(bad)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("invalid bearer status = %d, want 401", resp.StatusCode)
	}
}

// The share API records the peer_id a daemon sends, and a daemon that sends
// none still gets a share scoped by name.
func TestShareAPIRecordsPeerID(t *testing.T) {
	server := httptest.NewServer(New("").Handler())
	t.Cleanup(server.Close)
	key := "rw_test-share-id-key"
	_ = connectDaemon(t, server.URL, key)
	for body, wantID := range map[string]string{
		`{"peer_name":"worker","peer_id":"repow-1-aaaa"}`: "repow-1-aaaa",
		`{"peer_name":"worker"}`:                          "",
	} {
		req, _ := http.NewRequest(http.MethodPost, server.URL+"/api/v1/share", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Key", key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var share ShareToken
		_ = json.NewDecoder(resp.Body).Decode(&share)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || share.PeerName != "worker" || share.PeerID != wantID {
			t.Fatalf("%s: status=%d share=%+v", body, resp.StatusCode, share)
		}
	}
}

// /auth/check is the hosted dashboard's sign-in gate when the page is served
// apart from the relay (#768): 204 for the cookie /dashboard accepts, 401
// otherwise, and never cached.
func TestAuthCheckMatchesTheDashboardGate(t *testing.T) {
	server := httptest.NewServer(New("").Handler())
	t.Cleanup(server.Close)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, tc := range []struct {
		name, cookie string
		want         int
	}{
		{"no cookie", "", http.StatusUnauthorized},
		{"bad cookie", "not-a-key", http.StatusUnauthorized},
		{"good cookie", "rw_test-dashboard-key", http.StatusNoContent},
	} {
		req, _ := http.NewRequest(http.MethodGet, server.URL+"/auth/check", nil)
		if tc.cookie != "" {
			req.AddCookie(&http.Cookie{Name: "rw_token", Value: tc.cookie})
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d %q, want %d no-store", tc.name, resp.StatusCode, resp.Header.Get("Cache-Control"), tc.want)
		}
		// The relay's own /dashboard gate agrees: it redirects exactly when
		// /auth/check refuses.
		req, _ = http.NewRequest(http.MethodGet, server.URL+"/dashboard", nil)
		if tc.cookie != "" {
			req.AddCookie(&http.Cookie{Name: "rw_token", Value: tc.cookie})
		}
		dash, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		dash.Body.Close()
		if redirected := dash.StatusCode == http.StatusFound; redirected != (tc.want == http.StatusUnauthorized) {
			t.Fatalf("%s: /dashboard %d disagrees with /auth/check %d", tc.name, dash.StatusCode, tc.want)
		}
	}
}

// A sign-in form posted by another site must not hand that site a relay
// cookie: the victim's browser would otherwise land in the attacker's
// dashboard (login CSRF). Browsers send Origin on every cross-site POST, and
// Referer is the fallback the issue names. A client that sends neither header
// is not a browser form, so it still signs in.
func TestSignInRefusesCrossSiteForm(t *testing.T) {
	server := httptest.NewServer(New("").Handler())
	t.Cleanup(server.Close)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	const key = "rw_test-cross-site-sign-in"
	_ = connectDaemon(t, server.URL, key)

	post := func(headers map[string]string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, server.URL+"/auth", strings.NewReader("token="+key))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for name, value := range headers {
			req.Header.Set(name, value)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		return resp
	}

	for _, tc := range []struct {
		name    string
		headers map[string]string
	}{
		{"foreign Origin", map[string]string{"Origin": "https://evil.example"}},
		{"foreign Referer without Origin", map[string]string{"Referer": "https://evil.example/phish"}},
		{"opaque Origin", map[string]string{"Origin": "null"}},
	} {
		resp := post(tc.headers)
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/?error=bad_origin" || resp.Header.Get("Set-Cookie") != "" {
			t.Fatalf("%s: %d %q cookie=%q, want 303 /?error=bad_origin and no cookie", tc.name, resp.StatusCode, resp.Header.Get("Location"), resp.Header.Get("Set-Cookie"))
		}
	}

	for _, tc := range []struct {
		name    string
		headers map[string]string
	}{
		{"own Origin", map[string]string{"Origin": server.URL}},
		{"own Referer without Origin", map[string]string{"Referer": server.URL + "/"}},
		{"no Origin and no Referer", nil},
	} {
		resp := post(tc.headers)
		cookie := resp.Header.Get("Set-Cookie")
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/dashboard" || !strings.HasPrefix(cookie, "rw_token="+key+";") {
			t.Fatalf("%s: %d %q cookie=%q, want 303 /dashboard and the key's cookie", tc.name, resp.StatusCode, resp.Header.Get("Location"), cookie)
		}
	}
}

// A daemon's dial carries its key in a header. One that predates the header
// still sends it in the URL, which works for this release. A header key never
// falls back to the URL: a bad header is refused even with a good URL key.
func TestDaemonDialKeyInHeaderOrURL(t *testing.T) {
	server := httptest.NewServer(New("").Handler())
	t.Cleanup(server.Close)
	const key = "rw_daemon-dial-key-with-entropy"
	dial := func(url string, header http.Header) int {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: header})
		if err == nil {
			_ = conn.CloseNow()
			return http.StatusSwitchingProtocols
		}
		if resp == nil {
			t.Fatalf("dial %s: %v", url, err)
		}
		return resp.StatusCode
	}
	for name, c := range map[string]struct {
		url    string
		header http.Header
		want   int
	}{
		"Authorization":            {relayWebSocketURL(server.URL, "a"), http.Header{"Authorization": {"Bearer " + key}}, http.StatusSwitchingProtocols},
		"X-API-Key":                {relayWebSocketURL(server.URL, "b"), http.Header{"X-API-Key": {key}}, http.StatusSwitchingProtocols},
		"URL (before v0.23.6)":     {relayWebSocketURL(server.URL, "c") + "&api_key=" + key, nil, http.StatusSwitchingProtocols},
		"bad header, good URL key": {relayWebSocketURL(server.URL, "d") + "&api_key=" + key, http.Header{"Authorization": {"Bearer rw_x"}}, http.StatusUnauthorized},
		"bad scheme":               {relayWebSocketURL(server.URL, "e"), http.Header{"Authorization": {"Basic " + key}}, http.StatusUnauthorized},
		"no key":                   {relayWebSocketURL(server.URL, "f"), nil, http.StatusUnauthorized},
	} {
		if got := dial(c.url, c.header); got != c.want {
			t.Errorf("%s: status %d, want %d", name, got, c.want)
		}
	}
}
