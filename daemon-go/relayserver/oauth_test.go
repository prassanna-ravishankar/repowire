package relayserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

type authFixture struct {
	s                           *Server
	http                        *httptest.Server
	client                      *http.Client
	key, clientID, verifier, db string
	laptopRead                  <-chan struct{}
}

// newAuthFixture is an OAuth relay with the laptop daemon online. setup
// runs on the server before it starts (a state DB, say).
func newAuthFixture(t *testing.T, setup ...func(*Server)) *authFixture {
	t.Helper()
	s := New("")
	for _, fn := range setup {
		fn(s)
	}
	laptopDone := make(chan struct{})
	handler := s.Handler()
	hs := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ws/relay" && r.URL.Query().Get("daemon_id") == "laptop" {
			defer close(laptopDone)
		}
		handler.ServeHTTP(w, r)
	}))
	issuer := "http://" + hs.Listener.Addr().String()
	db := filepath.Join(t.TempDir(), "oauth.db")
	if err := s.EnableMCP(issuer, db); err != nil {
		t.Fatal(err)
	}
	hs.Start()
	t.Cleanup(func() { hs.Close(); _ = s.Close() })
	f := &authFixture{s: s, http: hs, client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, key: "rw_fixture-secret-with-entropy", verifier: strings.Repeat("v", 43), db: db}
	// An online machine must have a writable socket: home announcements also
	// reach this fixture row. Never advertise a socketless daemonConn.
	dialCtx, stopDial := context.WithTimeout(context.Background(), 5*time.Second)
	conn, _, err := websocket.Dial(dialCtx, relayWebSocketURL(hs.URL, "laptop"), keyHeader(f.key))
	stopDial()
	if err != nil {
		t.Fatal(err)
	}
	readCtx, stopRead := context.WithCancel(context.Background())
	readDone, firstRead := make(chan struct{}), make(chan struct{})
	f.laptopRead = firstRead
	go func() {
		defer close(readDone)
		var once sync.Once
		for {
			var frame map[string]any
			if wsjson.Read(readCtx, conn, &frame) != nil {
				return
			}
			once.Do(func() { close(firstRead) })
		}
	}()
	t.Cleanup(func() {
		stopRead()
		_ = conn.CloseNow()
		select {
		case <-readDone:
		case <-time.After(5 * time.Second):
			t.Errorf("fixture laptop reader did not join")
		}
		select {
		case <-laptopDone:
		case <-time.After(5 * time.Second):
			t.Errorf("fixture laptop server handler did not join")
		}
	})
	waitForDaemon(t, hs.URL, f.key, "laptop")
	res := f.request(t, "POST", "/oauth/register", `{"client_name":"Test client","redirect_uris":["https://client.example/callback"],"token_endpoint_auth_method":"none"}`, nil)
	f.clientID = jsonBody(t, res)["client_id"].(string)
	return f
}
func (f *authFixture) request(t *testing.T, method, path, body string, headers map[string]string) *http.Response {
	t.Helper()
	req, e := http.NewRequest(method, f.http.URL+path, strings.NewReader(body))
	if e != nil {
		t.Fatal(e)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, e := f.client.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	return res
}
func jsonBody(t *testing.T, r *http.Response) map[string]any {
	t.Helper()
	defer r.Body.Close()
	b, e := io.ReadAll(r.Body)
	if e != nil {
		t.Fatal(e)
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		t.Fatalf("status %d body %s", r.StatusCode, b)
	}
	return m
}
func (f *authFixture) authorize(t *testing.T, scope string) string {
	t.Helper()
	res := f.consent(t, scope, f.key, "")
	res.Body.Close()
	loc, _ := url.Parse(res.Header.Get("Location"))
	if res.StatusCode != 303 || loc.Query().Get("code") == "" {
		t.Fatalf("consent failed %d %s", res.StatusCode, loc)
	}
	if loc.Query().Get("state") != "client-state" || loc.Query().Get("iss") != f.s.oauth.issuer {
		t.Fatal("lost state or issuer")
	}
	return loc.Query().Get("code")
}

// consent opens the consent page and allows it, with secret as the relay
// secret (none if empty) and extra cookies (a dashboard sign-in), and
// returns the POST's answer.
func (f *authFixture) consent(t *testing.T, scope, secret, cookies string) *http.Response {
	t.Helper()
	sum := sha256.Sum256([]byte(f.verifier))
	q := url.Values{"response_type": {"code"}, "client_id": {f.clientID}, "redirect_uri": {"https://client.example/callback"}, "scope": {scope}, "resource": {f.s.oauth.issuer + "/mcp"}, "code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "state": {"client-state"}}
	res := f.request(t, "GET", "/oauth/authorize?"+q.Encode(), "", nil)
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	match := regexp.MustCompile(`name="request" value="([^"]+)"`).FindSubmatch(b)
	if len(match) != 2 {
		t.Fatalf("consent %d: %s", res.StatusCode, b)
	}
	form := url.Values{"request": {string(match[1])}, "decision": {"allow"}}
	if secret != "" {
		form.Set("relay_secret", secret)
	}
	cookie := cookies
	for _, c := range res.Cookies() {
		if c.Name == "rw_oauth_csrf" {
			cookie = strings.TrimPrefix(cookie+"; "+c.Name+"="+c.Value, "; ")
		}
	}
	return f.request(t, "POST", "/oauth/authorize", form.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Cookie": cookie, "Origin": f.s.oauth.issuer})
}
func (f *authFixture) exchange(t *testing.T, values url.Values) (int, map[string]any) {
	t.Helper()
	values.Set("client_id", f.clientID)
	values.Set("resource", f.s.oauth.issuer+"/mcp")
	res := f.request(t, "POST", "/oauth/token", values.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	return res.StatusCode, jsonBody(t, res)
}
func (f *authFixture) tokens(t *testing.T, scope string) map[string]any {
	t.Helper()
	code := f.authorize(t, scope)
	status, data := f.exchange(t, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {"https://client.example/callback"}, "code_verifier": {f.verifier}})
	if status != 200 {
		t.Fatalf("exchange %d: %v", status, data)
	}
	return data
}
func (f *authFixture) rpc(t *testing.T, token, method string, params any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	res := f.request(t, "POST", "/mcp", string(b), map[string]string{"Content-Type": "application/json", "Accept": "application/json, text/event-stream", "Authorization": "Bearer " + token})
	return res.StatusCode, jsonBody(t, res)
}
func TestOAuthLifecycleAndRestart(t *testing.T) {
	f := newAuthFixture(t)
	tokens := f.tokens(t, oauthRead+" "+oauthWrite)
	access := tokens["access_token"].(string)
	refresh := tokens["refresh_token"].(string)
	status, init := f.rpc(t, access, "initialize", map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "1"}})
	if status != 200 || init["error"] != nil {
		t.Fatalf("initialize %d %v", status, init)
	}
	status, tools := f.rpc(t, access, "tools/list", map[string]any{})
	if status != 200 || len(tools["result"].(map[string]any)["tools"].([]any)) != 6 {
		t.Fatalf("tools %v", tools)
	}
	if e := f.s.oauth.store.db.Close(); e != nil {
		t.Fatal(e)
	}
	store, e := openOAuthStore(f.db)
	if e != nil {
		t.Fatal(e)
	}
	f.s.oauth.store = store
	status, next := f.exchange(t, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}})
	if status != 200 || next["refresh_token"] == refresh {
		t.Fatalf("refresh %d %v", status, next)
	}
	status, _ = f.rpc(t, next["access_token"].(string), "tools/list", map[string]any{})
	if status != 200 {
		t.Fatal("refreshed token failed")
	}
	status, _ = f.exchange(t, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}})
	if status != 400 {
		t.Fatal("refresh replay accepted")
	}
	for _, token := range []string{access, next["access_token"].(string)} {
		status, _ = f.rpc(t, token, "tools/list", map[string]any{})
		if status != 401 {
			t.Fatal("replay did not revoke family")
		}
	}
	var raw string
	if e := store.db.QueryRow("SELECT group_concat(data) FROM oauth_records").Scan(&raw); e != nil {
		t.Fatal(e)
	}
	for _, secret := range []string{f.key, refresh, access, next["refresh_token"].(string)} {
		if strings.Contains(raw, secret) {
			t.Fatal("plaintext credential persisted")
		}
	}
}
func TestOAuthPKCEClientResourceAndScope(t *testing.T) {
	f := newAuthFixture(t)
	code := f.authorize(t, oauthRead)
	status, _ := f.exchange(t, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {"https://client.example/callback"}, "code_verifier": {strings.Repeat("x", 43)}})
	if status == 200 {
		t.Fatal("bad verifier accepted")
	}
	tokens := f.tokens(t, oauthRead)
	status, result := f.rpc(t, tokens["access_token"].(string), "tools/call", map[string]any{"name": "send", "arguments": map[string]any{"machine": "laptop", "to": "p", "message": "hi"}})
	if status != 200 || !refusedForScope(result) {
		t.Fatalf("write scope bypass: %v", result)
	}
	oldClient := f.clientID
	f.clientID = "wrong-client"
	status, _ = f.exchange(t, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tokens["refresh_token"].(string)}})
	if status == 200 {
		t.Fatal("cross-client refresh accepted")
	}
	f.clientID = oldClient
	res := f.request(t, "POST", "/oauth/token", url.Values{"client_id": {f.clientID}, "grant_type": {"refresh_token"}, "refresh_token": {tokens["refresh_token"].(string)}, "resource": {"https://wrong.example/mcp"}}.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	res.Body.Close()
	if res.StatusCode != 400 {
		t.Fatal("wrong resource accepted")
	}
	status, _ = f.exchange(t, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tokens["refresh_token"].(string)}, "scope": {oauthRead + " " + oauthWrite}})
	if status == 200 {
		t.Fatal("scope escalation accepted")
	}
}
func TestOAuthConcurrentRotationAndRevocation(t *testing.T) {
	f := newAuthFixture(t)
	tokens := f.tokens(t, oauthRead)
	refresh := tokens["refresh_token"].(string)
	var wg sync.WaitGroup
	statuses := make(chan int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, _ := f.exchange(t, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}})
			statuses <- status
		}()
	}
	wg.Wait()
	close(statuses)
	successes := 0
	for status := range statuses {
		if status == 200 {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("concurrent rotation successes %d", successes)
	}
	fresh := f.tokens(t, oauthRead)
	res := f.request(t, "POST", "/oauth/revoke", url.Values{"client_id": {f.clientID}, "token": {fresh["refresh_token"].(string)}}.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatal("revoke failed")
	}
	status, _ := f.rpc(t, fresh["access_token"].(string), "tools/list", map[string]any{})
	if status != 401 {
		t.Fatal("revoked access accepted")
	}
}
func TestFullRelaySecretIdentity(t *testing.T) {
	s := newTokenStore()
	a, _ := s.validate("rw_alpha_same-tail")
	b, _ := s.validate("rw_bravo_same-tail")
	if a.UserID == b.UserID {
		t.Fatal("suffix collision")
	}
	again, _ := newTokenStore().validate(a.Key)
	if again.UserID != a.UserID {
		t.Fatal("identity changes on restart")
	}
	registered := s.register(httptest.NewRequest(http.MethodPost, "/api/v1/register", nil))
	if registered.UserID == a.UserID {
		t.Fatal("public registration impersonates principal")
	}
}
func TestOAuthCSRFAndRedirectValidation(t *testing.T) {
	f := newAuthFixture(t)
	for _, uri := range []string{"https://client.example/callback#fragment", "https://user:pass@client.example/callback", "http://remote.example/callback"} {
		b, _ := json.Marshal(map[string]any{"redirect_uris": []string{uri}})
		res := f.request(t, "POST", "/oauth/register", string(b), nil)
		res.Body.Close()
		if res.StatusCode != 400 {
			t.Fatalf("unsafe redirect %s", uri)
		}
	}
	res := f.request(t, "POST", "/oauth/authorize", url.Values{"decision": {"allow"}, "relay_secret": {f.key}, "request": {"forged"}}.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	res.Body.Close()
	if res.StatusCode < 400 {
		t.Fatal("missing CSRF accepted")
	}
	// Metadata must use the configured issuer, never Host or forwarded headers.
	res = f.request(t, "GET", "/.well-known/oauth-authorization-server", "", map[string]string{"X-Forwarded-Host": "evil.example"})
	data := jsonBody(t, res)
	if data["issuer"] != f.s.oauth.issuer {
		t.Fatal("issuer spoofed")
	}
	res = f.request(t, "POST", "/mcp", `{}`, nil)
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 401 || !strings.Contains(res.Header.Get("WWW-Authenticate"), "resource_metadata") || bytes.Contains(b, []byte(f.key)) {
		t.Fatal("bad auth challenge")
	}
}

func TestOAuthExpiryOfflineRefreshAndStorageFailure(t *testing.T) {
	f := newAuthFixture(t)
	tokens := f.tokens(t, oauthRead)
	access, refresh := tokens["access_token"].(string), tokens["refresh_token"].(string)
	err := f.s.oauth.store.update(func(d *oauthData) error {
		token, _ := d.Access.get(secretHash(access))
		token.AccessCreateAt = time.Now().Add(-time.Hour)
		d.Access.put(secretHash(access), token)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	status, _ := f.rpc(t, access, "tools/list", map[string]any{})
	if status != 401 {
		t.Fatal("expired access accepted")
	}
	key, _ := f.s.tokens.validate(f.key)
	f.s.unregisterConn(f.s.daemon(key.UserID, "laptop"))
	status, next := f.exchange(t, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}})
	if status != 200 {
		t.Fatalf("offline refresh failed: %v", next)
	}
	err = f.s.oauth.store.update(func(d *oauthData) error {
		for _, g := range d.Grants.list(key.UserID) {
			g.Expires = time.Now().Add(-time.Second)
			d.Grants.put(g.ID, g)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	status, _ = f.rpc(t, next["access_token"].(string), "tools/list", map[string]any{})
	if status != 401 {
		t.Fatal("expired grant accepted")
	}
	_ = f.s.oauth.store.db.Close()
	status, _ = f.rpc(t, next["access_token"].(string), "tools/list", map[string]any{})
	if status != 503 {
		t.Fatalf("storage failure status %d", status)
	}
}
func TestOAuthStateBindsIssuer(t *testing.T) {
	f := newAuthFixture(t)
	s := New("")
	if err := s.EnableMCP("https://other.example", f.db); err == nil {
		_ = s.Close()
		t.Fatal("state reused with different issuer")
	}
}

// refusedForScope reports whether a tools/call result is the write-scope
// refusal, not some other failure.
func refusedForScope(result map[string]any) bool {
	res, _ := result["result"].(map[string]any)
	if res == nil || res["isError"] != true {
		return false
	}
	content, _ := res["content"].([]any)
	if len(content) == 0 {
		return false
	}
	text, _ := content[0].(map[string]any)["text"].(string)
	return strings.Contains(text, "missing "+oauthWrite+" scope")
}
