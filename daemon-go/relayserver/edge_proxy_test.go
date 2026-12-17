package relayserver

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket/wsjson"
)

var testEdgeSecret = strings.Repeat("e", minEdgeSecret)

func edgeRequest(remote, secret string, cf ...string) *http.Request {
	r := proxyRequest(remote, nil, cf)
	if secret != "" {
		r.Header.Set(edgeSecretHeader, secret)
	}
	return r
}

// TestWorkerProxyVouchesAtTheDoor: only the Worker's secret makes the relay
// believe CF-Connecting-IP, and the secret header never outlives the door.
func TestWorkerProxyVouchesAtTheDoor(t *testing.T) {
	worker := clientProxy{mode: proxyWorker, edgeSecret: testEdgeSecret}
	direct := clientProxy{mode: proxyDirect}
	for _, tt := range []struct {
		name  string
		proxy clientProxy
		r     *http.Request
		want  string
	}{
		{"worker with secret", worker, edgeRequest("10.0.0.2:1", testEdgeSecret, "198.51.100.8"), "198.51.100.8"},
		{"worker IPv6", worker, edgeRequest("10.0.0.2:1", testEdgeSecret, "2001:db8::9"), "2001:db8::9"},
		{"worker wrong secret", worker, edgeRequest("10.0.0.2:1", strings.Repeat("x", minEdgeSecret), "198.51.100.8"), "10.0.0.2"},
		{"worker secret prefix", worker, edgeRequest("10.0.0.2:1", testEdgeSecret[:minEdgeSecret-1], "198.51.100.8"), "10.0.0.2"},
		{"worker no secret", worker, edgeRequest("10.0.0.2:1", "", "198.51.100.8"), "10.0.0.2"},
		{"worker two CF values", worker, edgeRequest("10.0.0.2:1", testEdgeSecret, "198.51.100.8", "198.51.100.9"), "10.0.0.2"},
		{"worker comma CF value", worker, edgeRequest("10.0.0.2:1", testEdgeSecret, "198.51.100.8, 198.51.100.9"), "10.0.0.2"},
		{"worker garbage CF", worker, edgeRequest("10.0.0.2:1", testEdgeSecret, "nonsense"), "10.0.0.2"},
		{"direct ignores a forged secret", direct, edgeRequest("10.0.0.2:1", testEdgeSecret, "198.51.100.8"), "10.0.0.2"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := tt.proxy.atDoor(tt.r)
			if got := tt.proxy.clientIP(r); got != tt.want {
				t.Fatalf("clientIP = %s, want %s", got, tt.want)
			}
			if _, kept := r.Header[edgeSecretHeader]; kept {
				t.Fatal("edge secret header survived the door")
			}
		})
	}
	// A two-valued secret header is refused, not matched on its first value.
	r := edgeRequest("10.0.0.2:1", testEdgeSecret, "198.51.100.8")
	r.Header.Add(edgeSecretHeader, testEdgeSecret)
	if got := worker.clientIP(worker.atDoor(r)); got != "10.0.0.2" {
		t.Fatalf("repeated secret header vouched for %s", got)
	}
}

// TestEdgeSecretNeverReachesADaemon: the tunnel copies request headers to
// the daemon, so the door must have dropped the secret by then, whether the
// relay trusts it or a caller forged it.
func TestEdgeSecretNeverReachesADaemon(t *testing.T) {
	for _, mode := range []string{proxyWorker, proxyDirect} {
		t.Run(mode, func(t *testing.T) {
			relay := New("")
			relay.useProxy(clientProxy{mode: mode, edgeSecret: testEdgeSecret})
			server := httptest.NewServer(relay.Handler())
			t.Cleanup(server.Close)
			key := "rw_test-edge-secret-key"
			conn := connectDaemon(t, server.URL, key)

			got := make(chan map[string]any, 1)
			go func() {
				var request map[string]any
				if wsjson.Read(context.Background(), conn, &request) != nil {
					close(got)
					return
				}
				got <- request
				_ = wsjson.Write(context.Background(), conn, map[string]any{
					"type": "http_response", "request_id": request["request_id"], "status": 200,
					"headers": map[string]string{}, "body": base64.StdEncoding.EncodeToString([]byte("[]")),
				})
			}()
			req := cookieRequest(t, http.MethodGet, server.URL+"/peers", key, nil)
			req.Header.Set(edgeSecretHeader, testEdgeSecret)
			req.Header.Set("CF-Connecting-IP", "198.51.100.8")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			request, ok := <-got
			if !ok {
				t.Fatal("daemon read failed")
			}
			headers, _ := request["headers"].(map[string]any)
			for name, value := range headers {
				if strings.EqualFold(name, edgeSecretHeader) || strings.Contains(fmt.Sprint(value), testEdgeSecret) {
					t.Fatalf("daemon received the edge secret in %s", name)
				}
			}
		})
	}
}

// TestWorkerProxyRegistrationBudgets: behind the Worker, OAuth registration
// budgets follow the address the Worker vouched for. A caller without the
// secret stays on the socket address however it rotates CF-Connecting-IP.
func TestWorkerProxyRegistrationBudgets(t *testing.T) {
	f := newAuthFixture(t)
	f.s.useProxy(mustProxy(t, proxyWorker, testEdgeSecret))
	server := httptest.NewServer(f.s.Handler())
	t.Cleanup(server.Close)
	post := func(secret, cf string) int {
		r, _ := http.NewRequest("POST", server.URL+"/oauth/register", strings.NewReader(`{"redirect_uris":["https://client.example/callback"]}`))
		if secret != "" {
			r.Header.Set(edgeSecretHeader, secret)
		}
		r.Header.Set("CF-Connecting-IP", cf)
		res, err := f.client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	for i := 0; i < 6; i++ {
		want := http.StatusCreated
		if i == 5 {
			want = http.StatusTooManyRequests
		}
		if got := post(testEdgeSecret, "198.51.100.8"); got != want {
			t.Fatalf("vouched registration %d: %d", i, got)
		}
	}
	if got := post(testEdgeSecret, "198.51.100.9"); got != http.StatusCreated {
		t.Fatal("a second caller behind the Worker shared the first one's budget")
	}
	// Unvouched calls share the socket's bucket (which the fixture's own
	// setup may have dipped into), so a fresh CF header each time never
	// buys a fresh budget.
	limited := false
	for i := 0; i < 6 && !limited; i++ {
		limited = post("", fmt.Sprintf("203.0.113.%d", i+1)) == http.StatusTooManyRequests
	}
	if !limited {
		t.Fatal("a rotating CF-Connecting-IP without the secret escaped the socket's budget")
	}
	// Exhausted registration buckets never touch health.
	res, err := http.Get(server.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("health after exhausted registration budgets: %d", res.StatusCode)
	}
}

// TestUnusableProxyModeRefusesToStart: a proxy mode that is set but cannot
// work stops the relay, OAuth or not. Behind the Worker, a fallback to socket
// addresses would put every caller in one rate-limit bucket and make every
// pairing claim look like the owner's network.
func TestUnusableProxyModeRefusesToStart(t *testing.T) {
	for _, env := range []string{"REPOWIRE_RELAY_OAUTH_ISSUER", "REPOWIRE_RELAY_STATE_DB", "REPOWIRE_RELAY_OAUTH_DB", "REPOWIRE_RELAY_APNS_TEAM_ID", "REPOWIRE_RELAY_APNS_KEY_ID", "REPOWIRE_RELAY_APNS_TOPIC", "REPOWIRE_RELAY_APNS_KEY_PATH"} {
		t.Setenv(env, "")
	}
	for _, tt := range []struct{ name, mode, secret string }{
		{"worker without secret", proxyWorker, ""},
		{"worker with short secret", proxyWorker, testEdgeSecret[1:]},
		{"worker with padded secret", proxyWorker, " " + testEdgeSecret},
		{"unknown mode", "cloudflare", testEdgeSecret},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("REPOWIRE_RELAY_OAUTH_PROXY_MODE", tt.mode)
			t.Setenv("REPOWIRE_RELAY_EDGE_SECRET", tt.secret)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := ListenAndServe(ctx, "127.0.0.1:0", ""); err == nil || !strings.Contains(err.Error(), "PROXY_MODE") && !strings.Contains(err.Error(), "requires") {
				t.Fatalf("relay started, or failed for another reason: %v", err)
			}
		})
	}
	// Control: the same relay with a usable worker setting starts and serves
	// until cancelled, so the refusals above are the proxy check's.
	t.Setenv("REPOWIRE_RELAY_OAUTH_PROXY_MODE", proxyWorker)
	t.Setenv("REPOWIRE_RELAY_EDGE_SECRET", testEdgeSecret)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := ListenAndServe(ctx, "127.0.0.1:0", ""); err != nil {
		t.Fatalf("a usable worker setting did not start: %v", err)
	}
}
