package relayserver

import (
	"fmt"
	"net/http"
	"net/netip"
	"sync"
	"time"

	lru "github.com/hashicorp/golang-lru/v2"
	"golang.org/x/time/rate"
)

// clientLimit bounds an unauthenticated write: bounded per-client buckets
// are checked before a global ceiling, so one noisy address cannot consume
// every slot. No timers or sweeper. OAuth client registration and the key
// registry's new keys each have one.
type clientLimit struct {
	mu               sync.Mutex
	clients          *lru.Cache[string, *rate.Limiter]
	perClient        rate.Limit
	clientBurst      int
	global           *rate.Limiter
	proxyMode        string
	gclbForwardingIP netip.Addr
}

func newClientLimit(perClient rate.Limit, clientBurst int, global rate.Limit, globalBurst int) *clientLimit {
	clients, _ := lru.New[string, *rate.Limiter](4096)
	return &clientLimit{clients: clients, perClient: perClient, clientBurst: clientBurst, global: rate.NewLimiter(global, globalBurst)}
}

// newOAuthRegistrationLimit: 5 registrations per client, one more a minute;
// 20 at once over all clients, 5 a second after.
func newOAuthRegistrationLimit() *clientLimit {
	return newClientLimit(rate.Every(time.Minute), 5, 5, 20)
}

// newKeyRecordLimit bounds new rows in relay_keys: 3 new keys per client,
// one more a minute; 20 at once over all clients, one a second after.
func newKeyRecordLimit() *clientLimit {
	return newClientLimit(rate.Every(time.Minute), 3, 1, 20)
}

func (l *clientLimit) allow(r *http.Request) bool {
	host := registrationClientIP(r, l.proxyMode, l.gclbForwardingIP)
	// Keep IPv6 privacy-address rotation within one network bucket.
	if ip, ok := plainIP(host); ok && ip.Is6() {
		host = netip.PrefixFrom(ip, 64).Masked().String()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	bucket, ok := l.clients.Get(host)
	if !ok {
		bucket = rate.NewLimiter(l.perClient, l.clientBurst)
		l.clients.Add(host, bucket)
	}
	now := time.Now()
	reservation := bucket.ReserveN(now, 1)
	if !reservation.OK() || reservation.DelayFrom(now) > 0 {
		reservation.CancelAt(now)
		return false
	}
	if !l.global.AllowN(now, 1) {
		reservation.CancelAt(now)
		return false
	}
	return true
}

func (l *clientLimit) configureProxy(mode, forwardingIP string) error {
	if mode == "" {
		mode = "direct"
	}
	if mode != "direct" && mode != "gclb" {
		return fmt.Errorf("REPOWIRE_RELAY_OAUTH_PROXY_MODE must be direct or gclb")
	}
	if mode == "gclb" {
		ip, ok := plainIP(forwardingIP)
		if !ok {
			return fmt.Errorf("gclb OAuth proxy mode requires REPOWIRE_RELAY_OAUTH_GCLB_FORWARDING_IP")
		}
		l.gclbForwardingIP = ip
	}
	l.proxyMode = mode
	return nil
}
