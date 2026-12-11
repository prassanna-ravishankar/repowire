package relayserver

import (
	"context"
	"crypto/subtle"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
)

// Snapshot checked 2026-10-07. Update these lists when the providers change their
// published ranges; no network dependency or background refresh in the relay.
// https://docs.cloud.google.com/load-balancing/docs/firewall-rules
// GFE backends: instance groups and zonal GCE_VM_IP_PORT NEGs, not internet NEGs.
var gfeProxyRanges = ipPrefixes("35.191.0.0/16 130.211.0.0/22 2600:2d00:1:1::/64")

// https://www.cloudflare.com/ips-v4 and https://www.cloudflare.com/ips-v6
var cloudflareProxyRanges = ipPrefixes(`
173.245.48.0/20 103.21.244.0/22 103.22.200.0/22 103.31.4.0/22
141.101.64.0/18 108.162.192.0/18 190.93.240.0/20 188.114.96.0/20
197.234.240.0/22 198.41.128.0/17 162.158.0.0/15 104.16.0.0/13
104.24.0.0/14 172.64.0.0/13 131.0.72.0/22
2400:cb00::/32 2606:4700::/32 2803:f800::/32 2405:b500::/32
2405:8100::/32 2a06:98c0::/29 2c0f:f248::/32`)

func ipPrefixes(raw string) []netip.Prefix {
	var ranges []netip.Prefix
	for _, s := range strings.Fields(raw) {
		ranges = append(ranges, netip.MustParsePrefix(s))
	}
	return ranges
}
func ipInRanges(ip netip.Addr, ranges []netip.Prefix) bool {
	for _, prefix := range ranges {
		if prefix.Contains(ip.Unmap()) {
			return true
		}
	}
	return false
}
func plainIP(raw string) (netip.Addr, bool) {
	ip, err := netip.ParseAddr(strings.TrimSpace(raw))
	return ip.Unmap(), err == nil && ip.Zone() == ""
}

// The proxy modes (REPOWIRE_RELAY_OAUTH_PROXY_MODE): what sits in front of
// the relay, and so which forwarding headers it may believe.
const (
	proxyDirect = "direct"
	proxyGCLB   = "gclb"
	// proxyWorker: the hosted relay runs in a Cloudflare Container behind
	// its own Worker, which vouches for the caller's CF-Connecting-IP with a
	// shared secret (REPOWIRE_RELAY_EDGE_SECRET) in edgeSecretHeader.
	proxyWorker = "cloudflare-worker"
)

// edgeSecretHeader carries the Worker's secret. The relay drops it at the
// door in every mode (atDoor), so no handler, tunnel or daemon ever sees it.
const edgeSecretHeader = "X-Repowire-Edge-Secret"

// minEdgeSecret is the shortest secret the relay accepts: 32 bytes.
const minEdgeSecret = 32

// clientProxy says what sits in front of the relay. It is parsed once at
// start and shared by every limit that reads a caller's address.
type clientProxy struct {
	mode         string
	forwardingIP netip.Addr // gclb: the forwarding rule's address
	edgeSecret   string     // cloudflare-worker: the Worker's secret
}

func newClientProxy(mode, forwardingIP, edgeSecret string) (clientProxy, error) {
	switch mode {
	case "", proxyDirect:
		return clientProxy{mode: proxyDirect}, nil
	case proxyGCLB:
		ip, ok := plainIP(forwardingIP)
		if !ok {
			return clientProxy{mode: proxyDirect}, fmt.Errorf("gclb OAuth proxy mode requires REPOWIRE_RELAY_OAUTH_GCLB_FORWARDING_IP")
		}
		return clientProxy{mode: proxyGCLB, forwardingIP: ip}, nil
	case proxyWorker:
		if len(edgeSecret) < minEdgeSecret || !headerToken(edgeSecret) {
			return clientProxy{mode: proxyDirect}, fmt.Errorf("cloudflare-worker proxy mode requires REPOWIRE_RELAY_EDGE_SECRET: at least %d printable ASCII characters, no spaces", minEdgeSecret)
		}
		return clientProxy{mode: proxyWorker, edgeSecret: edgeSecret}, nil
	}
	return clientProxy{mode: proxyDirect}, fmt.Errorf("REPOWIRE_RELAY_OAUTH_PROXY_MODE must be direct, gclb or cloudflare-worker")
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
	return newClientProxy(os.Getenv("REPOWIRE_RELAY_OAUTH_PROXY_MODE"), os.Getenv("REPOWIRE_RELAY_OAUTH_GCLB_FORWARDING_IP"), os.Getenv("REPOWIRE_RELAY_EDGE_SECRET"))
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
// Direct mode ignores all forwarding headers.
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
	host = socket.String()
	if p.mode != proxyGCLB || !p.forwardingIP.IsValid() || !ipInRanges(socket, gfeProxyRanges) {
		return host
	}

	// GCLB appends <connecting-client>,<forwarding-rule-IP>. Earlier entries are
	// caller-controlled. Only inspect the suffix, and only behind a verified GFE.
	// https://docs.cloud.google.com/load-balancing/docs/https#x-forwarded-for_header
	forwarded := strings.Join(r.Header.Values("X-Forwarded-For"), ",")
	last := strings.LastIndexByte(forwarded, ',')
	if last < 0 {
		return host
	}
	if lastIP, valid := plainIP(forwarded[last+1:]); !valid || lastIP != p.forwardingIP {
		return host
	}
	before := forwarded[:last]
	source, ok := plainIP(before[strings.LastIndexByte(before, ',')+1:])
	if !ok {
		return host
	}
	// A direct-origin caller gets its GCLB-recorded address, never its supplied
	// Cloudflare header. Only a Cloudflare connecting source vouches for that header.
	if ipInRanges(source, cloudflareProxyRanges) {
		values := r.Header.Values("CF-Connecting-IP")
		if len(values) == 1 {
			if client, valid := plainIP(values[0]); valid {
				return client.String()
			}
		}
	}
	return source.String()
}
