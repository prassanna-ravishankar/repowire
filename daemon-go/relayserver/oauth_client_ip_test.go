package relayserver

import (
	"fmt"
	"golang.org/x/time/rate"
	"log"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func proxyRequest(remote string, xff, cf []string) *http.Request {
	r, _ := http.NewRequest(http.MethodPost, "https://relay.example/oauth/register", nil)
	r.RemoteAddr = remote
	for _, v := range xff {
		r.Header.Add("X-Forwarded-For", v)
	}
	for _, v := range cf {
		r.Header.Add("CF-Connecting-IP", v)
	}
	return r
}
func TestOAuthRegistrationClientIPIgnoresForwardingHeaders(t *testing.T) {
	for _, tt := range []struct {
		name, mode, remote string
		xff, cf            []string
		want               string
	}{
		{"default ignores headers", "", "127.0.0.1:1234", []string{"172.64.1.2, 192.0.2.10"}, []string{"198.51.100.8"}, "127.0.0.1"},
		{"direct ignores forwarding headers", "direct", "35.191.1.2:1234", []string{"172.64.1.2, 192.0.2.10"}, []string{"198.51.100.8"}, "35.191.1.2"},
		{"worker without its secret ignores them too", proxyWorker, "10.0.0.2:1234", []string{"172.64.1.2, 192.0.2.10"}, []string{"198.51.100.8"}, "10.0.0.2"},
		{"IPv4 mapped socket normalized", "direct", "[::ffff:198.51.100.7]:1234", nil, nil, "198.51.100.7"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := clientProxy{mode: tt.mode, edgeSecret: testEdgeSecret}
			if got := p.clientIP(p.atDoor(proxyRequest(tt.remote, tt.xff, tt.cf))); got != tt.want {
				t.Fatalf("got %s, want %s", got, tt.want)
			}
		})
	}
}
func TestOAuthProxyConfigurationAndIPv6Budgets(t *testing.T) {
	secret := strings.Repeat("s", minEdgeSecret)
	for _, tt := range []struct {
		mode, secret string
		valid        bool
	}{{"", "", true}, {"direct", "", true}, {"anything", "", false},
		{"cloudflare-worker", secret, true}, {"cloudflare-worker", "", false}, {"cloudflare-worker", secret[1:], false},
		// A secret the header can't carry unchanged would never match.
		{"cloudflare-worker", " " + secret, false}, {"cloudflare-worker", secret + "\n", false}, {"cloudflare-worker", secret[:10] + " " + secret[10:], false},
		{"cloudflare-worker", secret + "\x00", false}, {"cloudflare-worker", secret + "\u00e9", false}} {
		p, err := newClientProxy(tt.mode, tt.secret)
		if (err == nil) != tt.valid {
			t.Fatalf("mode=%q err=%v", tt.mode, err)
		}
		if err != nil && p.mode != proxyDirect {
			t.Fatalf("mode=%q: a refused setting must fall back to direct, got %q", tt.mode, p.mode)
		}
	}
	l := newOAuthRegistrationLimit()
	l.proxy = mustProxy(t, proxyWorker, testEdgeSecret)
	vouched := func(cf string) *http.Request {
		return l.proxy.atDoor(edgeRequest("10.0.0.2:1234", testEdgeSecret, cf))
	}
	for i := 0; i < 6; i++ {
		if got := l.allow(vouched(fmt.Sprintf("2001:db8:1::%x", i+1))); got != (i < 5) {
			t.Fatalf("IPv6 rotation bypassed network budget at %d", i)
		}
	}
	if !l.allow(vouched("2001:db8:2::1")) {
		t.Fatal("unrelated IPv6 network shared bucket")
	}
}

// TestRetiredGCLBModeStartsWithNetworksUnknown: a config from before the
// gclb mode's removal still starts, says so loudly, and treats every
// caller's network as unknown: behind the old load balancer every socket is
// the balancer's, so no pairing claim may read as on the owner's network.
func TestRetiredGCLBModeStartsWithNetworksUnknown(t *testing.T) {
	var logged strings.Builder
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	p, err := newClientProxy("gclb", "")
	if err != nil || p.mode != proxyUnknownNetwork {
		t.Fatalf("gclb: mode %q err %v, want %s and no error", p.mode, err, proxyUnknownNetwork)
	}
	if !strings.Contains(logged.String(), "gclb proxy mode was removed; client networks are now unknown") {
		t.Fatalf("no warning logged: %q", logged.String())
	}
	if got := p.clientIP(proxyRequest("35.191.1.2:1234", []string{"172.64.1.2, 192.0.2.10"}, []string{"198.51.100.8"})); got != unknownNetwork {
		t.Fatalf("retired gclb read an address: %s", got)
	}
	// The mode is what gclb runs as, never a setting of its own.
	if _, err := newClientProxy(proxyUnknownNetwork, ""); err == nil {
		t.Fatal("unknown-network was accepted as a configured mode")
	}

	// End to end: owner and device on one socket address (as every caller is
	// behind the balancer), and the owner still sees a claim from elsewhere.
	server, s := rotationRelay(t, time.Hour)
	s.useProxy(p)
	owner := "rw_pairing-owner-gclb-stale"
	code, pair := pairCall(t, server.URL, "POST", "/api/v1/pair", owner, nil)
	if code != 200 {
		t.Fatalf("pair = %d %v", code, pair)
	}
	if code, claim := pairCall(t, server.URL, "POST", "/api/v1/pair/claim", "", map[string]any{"code": pair["code"], "device_name": "phone"}); code != 200 {
		t.Fatalf("claim = %d %v", code, claim)
	}
	_, view := pairCall(t, server.URL, "GET", "/api/v1/pair/"+pair["pair_id"].(string), owner, nil)
	if view["same_network"] != false || view["claim_ip"] != unknownNetwork {
		t.Fatalf("a stale gclb relay showed the owner %v", view)
	}
}

func TestOAuthGlobalLimitPreservesClientBudget(t *testing.T) {
	l := newOAuthRegistrationLimit()
	l.global = rate.NewLimiter(0, 0)
	r := proxyRequest("198.51.100.8:1234", nil, nil)
	for i := 0; i < 10; i++ {
		if l.allow(r) {
			t.Fatal("global limit bypassed")
		}
	}
	l.global = rate.NewLimiter(5, 20)
	for i := 0; i < 6; i++ {
		if got := l.allow(r); got != (i < 5) {
			t.Fatal("global denial consumed client budget")
		}
	}
}

func mustProxy(t *testing.T, mode, secret string) clientProxy {
	t.Helper()
	p, err := newClientProxy(mode, secret)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
