package relayserver

import (
	"context"
	"crypto/subtle"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
)

func plainIP(raw string) (netip.Addr, bool) {
	ip, err := netip.ParseAddr(strings.TrimSpace(raw))
	return ip.Unmap(), err == nil && ip.Zone() == ""
}

// The proxy modes (REPOWIRE_RELAY_OAUTH_PROXY_MODE): what sits in front of
// the relay, and so which forwarding headers it may believe.
const (
	proxyDirect = "direct"
	// proxyWorker: the hosted relay runs in a Cloudflare Container behind
	// its own Worker, which vouches for the caller's CF-Connecting-IP with a
	// shared secret (REPOWIRE_RELAY_EDGE_SECRET) in edgeSecretHeader.
	proxyWorker = "cloudflare-worker"
	// proxyRetiredGCLB was the Google load balancer mode, removed on
	// 2026-12-17. An old config naming it runs in direct mode with a warning,
	// never a refusal to start: optional config must not stop an upgrade. The
	// warning names the cost (one bucket, every pairing claim same-network),
	// unlike an unusable mode that is still supported, which refuses.
	proxyRetiredGCLB = "gclb"
)

// edgeSecretHeader carries the Worker's secret. The relay drops it at the
// door in every mode (atDoor), so no handler, tunnel or daemon ever sees it.
const edgeSecretHeader = "X-Repowire-Edge-Secret"

// minEdgeSecret is the shortest secret the relay accepts: 32 bytes.
const minEdgeSecret = 32

// clientProxy says what sits in front of the relay. It is parsed once at
// start and shared by every limit that reads a caller's address.
type clientProxy struct {
	mode       string
	edgeSecret string // cloudflare-worker: the Worker's secret
}

func newClientProxy(mode, edgeSecret string) (clientProxy, error) {
	switch mode {
	case "", proxyDirect:
		return clientProxy{mode: proxyDirect}, nil
	case proxyRetiredGCLB:
		log.Printf("relay: WARNING: gclb proxy mode was removed; using direct, so client IPs come from the socket. Behind a load balancer every caller then shares one rate-limit bucket and every pairing claim shows as on the owner's network; expose the relay directly, and unset REPOWIRE_RELAY_OAUTH_PROXY_MODE and REPOWIRE_RELAY_OAUTH_GCLB_FORWARDING_IP")
		return clientProxy{mode: proxyDirect}, nil
	case proxyWorker:
		if len(edgeSecret) < minEdgeSecret || !headerToken(edgeSecret) {
			return clientProxy{mode: proxyDirect}, fmt.Errorf("cloudflare-worker proxy mode requires REPOWIRE_RELAY_EDGE_SECRET: at least %d printable ASCII characters, no spaces", minEdgeSecret)
		}
		return clientProxy{mode: proxyWorker, edgeSecret: edgeSecret}, nil
	}
	return clientProxy{mode: proxyDirect}, fmt.Errorf("REPOWIRE_RELAY_OAUTH_PROXY_MODE must be direct or cloudflare-worker")
}

// headerToken reports whether s survives as a header value unchanged:
// printable ASCII with no spaces. A secret with surrounding space or a
// control character would pass the length check and then never match the
// trimmed header, leaving every caller in one bucket.
func headerToken(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] > '~' {
			return false
		}
	}
	return true
}

func clientProxyFromEnv() (clientProxy, error) {
	return newClientProxy(os.Getenv("REPOWIRE_RELAY_OAUTH_PROXY_MODE"), os.Getenv("REPOWIRE_RELAY_EDGE_SECRET"))
}

type edgeClientIPKey struct{}

// atDoor runs before every route. It removes edgeSecretHeader, and in
// cloudflare-worker mode, when the secret matches, keeps the one
// CF-Connecting-IP the Worker vouched for in the request's context. A wrong,
// missing or forged secret leaves the caller on its socket address.
func (p clientProxy) atDoor(r *http.Request) *http.Request {
	presented, sent := r.Header[http.CanonicalHeaderKey(edgeSecretHeader)]
	if !sent {
		return r
	}
	r.Header.Del(edgeSecretHeader)
	if p.mode != proxyWorker || len(presented) != 1 || subtle.ConstantTimeCompare([]byte(presented[0]), []byte(p.edgeSecret)) != 1 {
		return r
	}
	values := r.Header.Values("CF-Connecting-IP")
	if len(values) != 1 {
		return r
	}
	ip, ok := plainIP(values[0])
	if !ok {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), edgeClientIPKey{}, ip))
}

// clientIP is the address a request came from, for an abuse-limiting bucket
// or a pairing's network, never an identity or authorization principal.
// Only the Worker's vouched address is believed; every other forwarding
// header is ignored.
func (p clientProxy) clientIP(r *http.Request) string {
	if p.mode == proxyWorker {
		if ip, ok := r.Context().Value(edgeClientIPKey{}).(netip.Addr); ok {
			return ip.String()
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	socket, ok := plainIP(host)
	if !ok {
		return host
	}
	return socket.String()
}
