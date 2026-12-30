// Package relay is the daemon-side connector to the hosted relay at repowire.io.
//
// It dials an OUTBOUND WebSocket to the relay and tunnels inbound traffic to the
// LOCAL daemon's HTTP surface (127.0.0.1), so a browser/phone hitting repowire.io
// reaches this daemon. It is a faithful port of repowire/daemon/relay_client.py
// and deliberately has ZERO coupling to the hub package: it only needs the local
// base URL and forwards to it over real HTTP (which preserves the daemon's
// localhost/auth semantics exactly — a tunneled request is a genuine local
// request, same as the Python client).
package relay

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	mathrand "math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/repowire/repowire/daemon-go/proto"
)

const (
	initialBackoff = 1 * time.Second
	maxBackoff     = 30 * time.Second
	// unavailableBackoff caps the wait while dials get a 5xx: the relay's
	// load balancer is up and its backend is coming back (a pod rescheduled,
	// a deploy), usually within a couple of minutes, so a 30s wait would
	// add up to 30s to the outage. Other failures keep maxBackoff.
	unavailableBackoff = 10 * time.Second
	pingInterval       = 20 * time.Second // WS-level keepalive (Python ping_interval)
	slowFrameWrite     = 5 * time.Second  // a frame write this slow is logged with its size
	dialTimeout        = 10 * time.Second // Python open_timeout
	tunnelTimeout      = 30 * time.Second // a tunneled request that names no deadline (Python HTTP_TUNNEL_TIMEOUT)
	// maxTunnelTimeout caps the deadline a relay asks for in timeout_ms,
	// matching relayserver's cap (#437): a relay can let a long-poll route
	// finish, never hold a local connection open indefinitely.
	maxTunnelTimeout = 90 * time.Second
	readLimit        = proto.RelayFrameLimit // 16 MiB: attachments
	// readBodyLimit bounds how much of a local response is read: its base64
	// alone fills a readLimit frame, so a longer body can never be sent and
	// sendHTTPResponse answers it 502.
	readBodyLimit = readLimit/4*3 + 1
)

// strippedForwardHeaders are the headers naming a caller's address, removed
// before a tunneled request reaches the local daemon: the caller's side chose
// them (Cloudflare's edge sets CF-Connecting-IP and True-Client-IP), so no
// daemon check may ever trust one (#1241).
var strippedForwardHeaders = map[string]bool{
	"x-forwarded-for":   true,
	"x-forwarded-proto": true,
	"x-forwarded-host":  true,
	"x-real-ip":         true,
	"forwarded":         true,
	"cf-connecting-ip":  true,
	"true-client-ip":    true,
}

// Client maintains the outbound relay connection and tunnels frames.
type Client struct {
	relayURL     string // ws(s):// base (no trailing slash)
	apiKey       string // guarded by mu: SetKey swaps it while connected
	daemonID     string
	localBaseURL string // http://127.0.0.1:<port>
	authToken    string
	httpc        *http.Client
	remote       http.Handler          // the daemon's /remote API, called in-process
	install      string                // this install's id, so the relay tells a reconnect from a same-named machine
	refused      string                // why this daemon must not dial at all (Refuse); "" dials
	hello        func() map[string]any // this machine's descriptor (rfcs/machines.md); nil sends none

	mu            sync.Mutex
	running       bool
	connected     bool
	stopping      bool
	lastConnected *time.Time
	lastError     string
	lastErrorAt   *time.Time
	cancel        context.CancelFunc
	done          chan struct{}
	session       *relaySession // the live connection, for outbound machine requests
	// large is the one slot a large machine request holds while it is in
	// flight (MachineRequest).
	large chan struct{}
	// home is the relay's last answer to machine_hello: whether this
	// machine is the owner's home, and which machine is.
	homeKnown bool
	isHome    bool
	homeID    string
}

type relaySession struct {
	conn *websocket.Conn

	writeMu   sync.Mutex
	streamsMu sync.Mutex
	streams   map[string]context.CancelFunc

	machinesMu sync.Mutex
	machines   map[string]chan machineResponse
	httpWork   chan map[string]any
	remoteWork chan map[string]any
	// longPolls bounds the tunneled requests holding a worker past the
	// default deadline, so long-polls cannot take every worker (#437).
	longPolls chan struct{}

	// The frames on the wire, for the keepalive (#680). A frame holds the
	// socket's writer for its whole length, and after Write returns its bytes
	// may still sit in the socket buffer: a ping queues behind both, and a
	// control frame blocked past the library's 5s write timeout closes the
	// whole connection.
	writingSince atomic.Int64 // unix nanos; 0 when no frame is being written
	writingBytes atomic.Int64 // its size
	// drainUntil is when the bytes written so far should have left at
	// the session pace (unix nanos). Each frame extends it from the later of now
	// and the previous deadline, so a small frame never shortens a large
	// one's allowance. When Write returns, the frame's own bytes (at most
	// maxBuffered) get their time from then, and the whole is capped at
	// maxBuffered from then, so old traffic leaves no debt.
	drainUntil atomic.Int64
	// pace is how fast frames are assumed to leave at worst; defaultPace,
	// set per session so tests can shrink it without touching other sessions.
	pace framePace
}

func newRelaySession(conn *websocket.Conn) *relaySession {
	return &relaySession{
		conn: conn, streams: map[string]context.CancelFunc{}, machines: map[string]chan machineResponse{},
		httpWork: make(chan map[string]any, remoteQueue), remoteWork: make(chan map[string]any, remoteQueue),
		longPolls: make(chan struct{}, maxLongPolls), pace: defaultPace,
	}
}

func (s *relaySession) write(ctx context.Context, value any) error {
	frame, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return s.writeFrame(ctx, frame)
}

// writeFrame sends an already encoded JSON frame, recording it for the
// keepalive while it is on the wire.
//
// ctx is the request's or stream's, and it only decides whether the frame is
// still wanted: a frame for one already cancelled (the app closed its stream,
// the deadline passed) is dropped. It never reaches the socket, because
// coder/websocket closes the whole connection when a write's context ends
// during the write, and an already-done context ends it at once: one closed
// stream would drop every request on the tunnel. A frame on the wire is
// bounded by the keepalive's write grace instead.
func (s *relaySession) writeFrame(ctx context.Context, frame []byte) error {
	if len(frame) > readLimit {
		// The relay reads at most readLimit too: a bigger frame would make it
		// close the tunnel for every request in flight (#663).
		return &proto.FrameTooLargeError{Size: len(frame)}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := ctx.Err(); err != nil { // cancelled while waiting for the writer
		return err
	}
	start := time.Now()
	until := max(s.drainUntil.Load(), start.UnixNano()) + int64(s.pace.atRate(int64(len(frame))))
	s.writingBytes.Store(int64(len(frame)))
	s.writingSince.Store(start.UnixNano())
	err := s.conn.Write(context.WithoutCancel(ctx), websocket.MessageText, frame)
	// After Write returns up to min(frame, maxBuffered) bytes may still be
	// waiting, however long Write itself took: reserve that much from now,
	// keep any longer allowance from earlier frames, and never exceed what
	// a socket can hold.
	end := time.Now().UnixNano()
	p := s.pace
	s.drainUntil.Store(max(min(until, end+int64(p.atRate(p.maxBuffered))), end+int64(p.atRate(min(int64(len(frame)), p.maxBuffered)))))
	s.writingSince.Store(0)
	if took := time.Since(start); took >= slowFrameWrite {
		log.Printf("relay: a %d-byte frame took %s to write", len(frame), took.Round(time.Millisecond))
	}
	return err
}

// writing returns when the frame now being written started, and its size;
// a zero time when none is.
func (s *relaySession) writing() (time.Time, int64) {
	since := s.writingSince.Load()
	if since == 0 {
		return time.Time{}, 0
	}
	return time.Unix(0, since), s.writingBytes.Load()
}

// draining reports whether what was written may still be leaving the socket
// buffer at the session pace.
func (s *relaySession) draining() bool {
	return time.Now().UnixNano() < s.drainUntil.Load()
}

// atRate is how long size bytes take at the minimum rate.
func (p framePace) atRate(size int64) time.Duration {
	return time.Duration(float64(size) / p.minRate * float64(time.Second))
}

// writeGrace is how long writing a frame of size bytes may take before the
// link counts as stalled: a base plus the frame at the minimum rate.
func (p framePace) writeGrace(size int64) time.Duration {
	return p.graceBase + p.atRate(size)
}

// keepalivePace is when the keepalive pings and how long it waits for the
// pong.
type keepalivePace struct {
	interval time.Duration // between pings on a quiet link
	check    time.Duration // how often it looks: a write past its grace, a wake, a ping due
	early    time.Duration // the first ping after connecting
	quick    time.Duration // the pong wait for the early ping and a ping after a wake
	slept    time.Duration // wall time beyond monotonic time between two looks that means the host slept
}

// defaultKeepalive finds a link that died while the host slept, or one that
// never worked (the first link to a relay pod mid-rollout), in seconds:
// before #1081 both took a ping interval plus a ping wait, about 40s, in
// which no surface could reach this daemon.
var defaultKeepalive = keepalivePace{interval: pingInterval, check: 2 * time.Second, early: 3 * time.Second, quick: 5 * time.Second, slept: 3 * time.Second}

// pingClock decides when the keepalive pings, from two readings of time: the
// wall clock, and monotonic time, which stops while the host sleeps (macOS
// and Linux alike). Wall time that ran ahead of monotonic time between two
// looks is a sleep, and a socket from before a sleep is likely dead.
type pingClock struct {
	pace     keepalivePace
	lastWall time.Time
	lastMono time.Duration
	due      time.Duration // monotonic time the next ping is due
	wait     time.Duration // that ping's pong wait
}

func newPingClock(pace keepalivePace, wall time.Time, mono time.Duration) *pingClock {
	return &pingClock{pace: pace, lastWall: wall, lastMono: mono, due: mono + pace.early, wait: pace.quick}
}

// look reports, at one look, whether a ping is due, its pong wait, and
// whether the host slept since the last look (which makes a ping due now).
func (c *pingClock) look(wall time.Time, mono time.Duration) (due bool, wait time.Duration, woke bool) {
	slept := wall.Sub(c.lastWall) - (mono - c.lastMono)
	c.lastWall, c.lastMono = wall, mono
	if slept >= c.pace.slept {
		c.due, c.wait, woke = mono, c.pace.quick, true
	}
	return mono >= c.due, c.wait, woke
}

// answered records a pong: the next ping is a regular one.
func (c *pingClock) answered(mono time.Duration) {
	c.due, c.wait = mono+c.pace.interval, c.pace.interval
}

// keepalive pings the relay and closes the link when it is dead: the relay
// does not ping the daemon, and a closed socket breaks the read loop, which
// reconnects. When it pings is pingClock's: soon after connecting, at once
// after a sleep, then every interval. Bytes on their way out are progress,
// not silence (#680): a ping would only queue behind them, and if its
// control frame then blocks past the library's 5s write timeout the library
// closes the connection itself. So:
//   - while a frame is being written, there is no ping; a write past its
//     grace closes the link;
//   - while the bytes written may still be draining (at most maxBuffered at
//     the minimum rate after the last write), there is no ping, and a ping
//     due waits for the next look;
//   - otherwise the ping holds the session's writer, so no frame can get in
//     front of it, and an unanswered ping closes the link. That delays new
//     frames by one ping round trip, taken only on an idle writer.
//
// It closes without a handshake: the close frame would queue behind the
// stalled write, or wait on a peer that no longer answers. ping is the WS
// ping (conn.Ping); tests pass their own.
func keepalive(ctx context.Context, session *relaySession, pace keepalivePace, ping func(context.Context) error) {
	start := time.Now()
	clock := newPingClock(pace, start.Round(0), 0)
	t := time.NewTicker(pace.check)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case at := <-t.C:
			// A tick carries both readings: Round(0) drops the monotonic one,
			// leaving the wall clock.
			if keepaliveLook(ctx, session, clock, at.Round(0), at.Sub(start), ping) {
				return
			}
		}
	}
}

// keepaliveLook is one look at the link, at the given wall and monotonic
// times; it reports whether it closed the link. Tests call it with a fake
// clock.
func keepaliveLook(ctx context.Context, session *relaySession, clock *pingClock, wall time.Time, mono time.Duration, ping func(context.Context) error) bool {
	due, wait, woke := clock.look(wall, mono)
	if woke {
		log.Printf("relay: the host slept; checking the link now")
	}
	if since, size := session.writing(); !since.IsZero() {
		if took := time.Since(since); took >= session.pace.writeGrace(size) {
			log.Printf("relay: a %d-byte frame has been writing for %s; closing the link", size, took.Round(time.Millisecond))
			session.conn.CloseNow() // a dead link cannot complete a close handshake
			return true
		}
		return false
	}
	if !due || !session.writeMu.TryLock() {
		return false // not due, or a frame is about to be written: next look
	}
	if session.draining() {
		session.writeMu.Unlock()
		return false
	}
	pc, cancel := context.WithTimeout(ctx, wait)
	err := ping(pc)
	cancel()
	session.writeMu.Unlock()
	if err == nil || ctx.Err() != nil {
		clock.answered(mono)
		return false
	}
	log.Printf("relay: ping timeout (%v); closing the link", err)
	session.conn.CloseNow() // a dead link cannot complete a close handshake
	return true
}

func (s *relaySession) addStream(id string, cancel context.CancelFunc) {
	s.streamsMu.Lock()
	s.streams[id] = cancel
	s.streamsMu.Unlock()
}

func (s *relaySession) removeStream(id string) {
	s.streamsMu.Lock()
	delete(s.streams, id)
	s.streamsMu.Unlock()
}

func (s *relaySession) cancelStream(id string) {
	s.streamsMu.Lock()
	cancel := s.streams[id]
	s.streamsMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *relaySession) cancelAll() {
	s.streamsMu.Lock()
	for _, cancel := range s.streams {
		cancel()
	}
	s.streams = map[string]context.CancelFunc{}
	s.streamsMu.Unlock()
}

// Status is the health/telemetry snapshot (mirrors relay_client.status()).
type Status struct {
	Connected bool
	Running   bool
	URL       string
	DaemonID  string
	// Home is set once the relay answered machine_hello: whether this
	// machine is the owner's home, and HomeID which machine is.
	HomeKnown     bool
	Home          bool
	HomeID        string
	LastConnected *time.Time
	LastError     string
	LastErrorAt   *time.Time
}

// HealthMap projects Status onto the /health "relay" sub-object, mirroring the
// Python RelayHealth model (status ∈ connected|connecting|down).
func (s Status) HealthMap() map[string]any {
	state := "down"
	if s.Connected {
		state = "connected"
	} else if s.Running {
		state = "connecting"
	}
	m := map[string]any{
		"status":    state,
		"enabled":   true,
		"connected": s.Connected,
		"running":   s.Running,
		"url":       s.URL,
	}
	if s.HomeKnown {
		m["home"] = s.Home
		m["home_id"] = s.HomeID
	}
	if s.LastConnected != nil {
		m["last_connected_at"] = s.LastConnected.Format(time.RFC3339Nano)
	}
	if s.LastError != "" {
		m["last_error"] = s.LastError
	}
	if s.LastErrorAt != nil {
		m["last_error_at"] = s.LastErrorAt.Format(time.RFC3339Nano)
	}
	return m
}

// NewClient builds a relay client. daemonID identifies this daemon to the relay
// (relay dedupes one connection per (user, daemon_id)); localBaseURL is the local
// daemon HTTP endpoint tunneled requests are forwarded to.
func NewClient(relayURL, apiKey, daemonID, localBaseURL string) *Client {
	return &Client{
		relayURL:     strings.TrimRight(relayURL, "/"),
		apiKey:       apiKey,
		daemonID:     daemonID,
		localBaseURL: strings.TrimRight(localBaseURL, "/"),
		// Each request carries its own deadline (tunnelDeadline); this is
		// only the backstop.
		httpc: &http.Client{Timeout: maxTunnelTimeout},
		large: make(chan struct{}, 1),
	}
}

// WithRemoteHandler gives the client the daemon's /remote API. It is called
// in-process for remote_request frames only, so no HTTP caller can reach it.
func (c *Client) WithRemoteHandler(h http.Handler) *Client {
	c.remote = h
	return c
}

// WithMachine gives the client this install's id and its descriptor
// (rfcs/machines.md), sent as machine_hello on every connect.
func (c *Client) WithMachine(install string, hello func() map[string]any) *Client {
	c.install, c.hello = install, hello
	return c
}

// Install is this install's id, as the client dials with it.
func (c *Client) Install() string {
	return c.install
}

// Home reports the relay's last word on this machine: known is false until
// the relay answered machine_hello on the current connection.
func (c *Client) Home() (known, isHome bool, homeID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.homeKnown, c.isHome, c.homeID
}

// WithAuthToken authenticates tunneled requests to a protected local daemon.
func (c *Client) WithAuthToken(token string) *Client {
	c.authToken = token
	return c
}

// Start launches the reconnect loop. Idempotent; no-op when the api key is empty
// or a loop is already running. The parent ctx bounds the loop; Stop also cancels.
func (c *Client) Start(parent context.Context) {
	c.mu.Lock()
	if c.apiKey == "" || c.running || c.stopping || c.refused != "" {
		c.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	c.cancel = cancel
	c.running = true
	c.done = make(chan struct{})
	c.mu.Unlock()
	go c.runLoop(ctx)
}

// EnsureRunning relaunches the loop if it died — lazy self-heal, called from
// /health (mirrors relay_client.ensure_running). Returns true if it (re)started.
func (c *Client) EnsureRunning(parent context.Context) bool {
	c.mu.Lock()
	dead := c.apiKey != "" && !c.stopping && !c.running && c.refused == ""
	c.mu.Unlock()
	if !dead {
		return false
	}
	log.Printf("relay: loop was not running; relaunching (lazy self-heal)")
	c.Start(parent)
	return true
}

// PushResult is the relay's answer to one push: the device tokens APNs
// reported dead, which the daemon should forget, and the tokens the relay did
// not send to because they are not registered to this relay key (kept: the
// app re-registers them on its next launch).
type PushResult struct {
	InvalidTokens []string
	UnboundTokens []string
}

// Push hands an APNs push frame to the relay, which holds the APNs key, and
// waits for its answer. ErrRelayDown means nothing was sent; an error with a
// result means APNs refused some devices for a reason other than a dead token.
func (c *Client) Push(ctx context.Context, frame map[string]any) (PushResult, error) {
	out := make(map[string]any, len(frame)+1)
	for key, value := range frame {
		out[key] = value
	}
	out["type"] = proto.RelayPush
	r, err := c.roundTrip(ctx, out, nil)
	if err == nil {
		err = r.err
	}
	if err != nil {
		return PushResult{}, err
	}
	result := PushResult{InvalidTokens: stringList(r.frame["invalid_tokens"]), UnboundTokens: stringList(r.frame["unbound_tokens"])}
	if text := stringField(r.frame, "error"); text != "" {
		return result, errors.New(text)
	}
	return result, nil
}

func stringList(raw any) []string {
	values, _ := raw.([]any)
	var out []string
	for _, value := range values {
		if text, ok := value.(string); ok && text != "" {
			out = append(out, text)
		}
	}
	return out
}

// key is the relay key the next dial sends.
func (c *Client) key() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.apiKey
}

// SetKey makes key the relay key, after a rotation, and ends the live
// connection so the loop redials with it at once. Work in flight on the old
// connection fails, as on any reconnect.
func (c *Client) SetKey(key string) {
	c.mu.Lock()
	c.apiKey = key
	session := c.session
	c.mu.Unlock()
	if session != nil {
		_ = session.conn.Close(websocket.StatusNormalClosure, "relay key rotated")
	}
}

// Stop signals shutdown and blocks until the loop exits.
func (c *Client) Stop() {
	c.mu.Lock()
	c.stopping = true
	cancel, done := c.cancel, c.done
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// Refuse keeps this daemon off the relay for reason, which /health reports
// as the link's last error: a state directory copied from another machine
// would otherwise share that machine's install and take its home on every
// connect (#1407). Call it before Start; nothing dials afterwards.
func (c *Client) Refuse(reason string) {
	now := time.Now().UTC()
	c.mu.Lock()
	c.refused, c.lastError, c.lastErrorAt = reason, reason, &now
	c.mu.Unlock()
}

// Status returns the current telemetry snapshot.
func (c *Client) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Status{
		Connected:     c.connected,
		Running:       c.running,
		URL:           c.relayURL,
		DaemonID:      c.daemonID,
		HomeKnown:     c.homeKnown,
		Home:          c.isHome,
		HomeID:        c.homeID,
		LastConnected: c.lastConnected,
		LastError:     c.lastError,
		LastErrorAt:   c.lastErrorAt,
	}
}

func (c *Client) recordErr(err error) {
	now := time.Now().UTC()
	c.mu.Lock()
	c.lastError = err.Error()
	c.lastErrorAt = &now
	c.mu.Unlock()
}

func (c *Client) buildURL() string {
	q := url.Values{}
	q.Set("daemon_id", c.daemonID)
	if c.install != "" {
		q.Set("install", c.install)
	}
	return c.relayURL + "/ws/relay?" + q.Encode()
}

// redact removes the relay key from err, which is logged and kept in Status.
// The key travels in a header, not the dial URL a failed dial quotes, so this
// is insurance.
func (c *Client) redact(err error) error {
	text := err.Error()
	key := c.key()
	for _, form := range []string{url.QueryEscape(key), key} {
		if form != "" {
			text = strings.ReplaceAll(text, form, "REDACTED")
		}
	}
	return errors.New(text)
}

func (c *Client) runLoop(ctx context.Context) {
	defer func() {
		c.mu.Lock()
		c.running = false
		c.connected = false
		close(c.done)
		c.mu.Unlock()
	}()
	policy := reconnectPolicy{backoff: initialBackoff}
	for {
		if ctx.Err() != nil {
			return
		}
		connected, err := c.connectAndServe(ctx)
		if ctx.Err() != nil {
			return
		}
		delay := policy.next(err, connected, time.Now(), reconnectJitter)
		switch {
		case websocket.CloseStatus(err) == websocket.StatusServiceRestart:
			log.Printf("relay: relay restarting, reconnecting in %s", delay.Round(time.Millisecond))
		case websocket.CloseStatus(err) == websocket.StatusNormalClosure:
			// SetKey's own close after a rotation, or a relay closing cleanly:
			// not an error to report.
			log.Printf("relay: closed cleanly, reconnecting in %s", delay.Round(time.Millisecond))
		case websocket.CloseStatus(err) == keyEnded:
			c.recordErr(errors.New("relay key expired or was revoked (it was rotated); copy the new key into relay.api_key"))
			log.Printf("relay: the relay key expired or was revoked (it was rotated); reconnecting in %s", delay.Round(time.Millisecond))
		case err != nil:
			c.recordErr(err)
			log.Printf("relay: connection lost, reconnecting in %s: %v", delay.Round(time.Millisecond), err)
		default:
			log.Printf("relay: closed cleanly, reconnecting in %s", delay.Round(time.Millisecond))
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// keyEnded is the relay's close when the connection's key expired or was
// revoked by a rotation (relayserver/rotation.go).
const keyEnded websocket.StatusCode = proto.RelayCloseKeyEnded

// restartWindow is how long after the relay says it is restarting (close
// status 1012) a daemon keeps redialling every second rather than backing off
// (rfcs/relay-deploys.md). The new relay is usually up well inside it.
const restartWindow = 60 * time.Second

// reconnectPolicy decides how long to wait before the next dial.
type reconnectPolicy struct {
	backoff      time.Duration
	restartUntil time.Time // monotonic: set by a 1012, never reset by a reconnect
}

// next returns the wait before the next dial after a connection attempt that
// ended with err (connected reports whether it had been live). A 1012 opens
// a restart window unless one is already open (a later 1012, say from the
// draining pod, does not extend it). After a 1012 the redial is immediate
// (jitter only), and every failure inside the window, of any kind, retries
// after a second; outside it the usual doubling backoff applies, reset by a
// live connection, and capped at 10s while dials get a 5xx (30s otherwise).
func (p *reconnectPolicy) next(err error, connected bool, now time.Time, jitter func() time.Duration) time.Duration {
	if websocket.CloseStatus(err) == websocket.StatusServiceRestart {
		if !now.Before(p.restartUntil) {
			p.restartUntil = now.Add(restartWindow)
		}
		p.backoff = initialBackoff
		return jitter()
	}
	if now.Before(p.restartUntil) {
		return time.Second + jitter()
	}
	if connected {
		p.backoff = initialBackoff
	}
	delay := p.backoff
	if !connected {
		ceiling := maxBackoff
		if relayUnavailable(err) {
			ceiling = unavailableBackoff
		}
		delay = min(delay, ceiling)
		p.backoff = min(p.backoff*2, ceiling)
	}
	return delay
}

// dialStatusError is a dial the relay's side answered with an HTTP status
// instead of the upgrade. Its message is the dial error's.
type dialStatusError struct {
	status int
	err    error
}

func (e dialStatusError) Error() string { return e.err.Error() }
func (e dialStatusError) Unwrap() error { return e.err }

// homeTakenDetail is the detail of a 409 dial that says this id is home
// under another install (it carries home_id), else "". The websocket library
// keeps up to 1 KiB of a refused dial's body.
func homeTakenDetail(resp *http.Response) string {
	if resp.Body == nil {
		return ""
	}
	var body struct {
		Error  string `json:"error"`
		HomeID string `json:"home_id"`
		Detail string `json:"detail"`
	}
	if json.NewDecoder(resp.Body).Decode(&body) != nil || body.Error != proto.RelayMachineTaken || body.HomeID == "" {
		return ""
	}
	return body.Detail
}

// relayUnavailable reports whether err is a dial answered with a 5xx.
func relayUnavailable(err error) bool {
	var d dialStatusError
	return errors.As(err, &d) && d.status >= 500
}

// reconnectJitter spreads many daemons' redials over a quarter second.
func reconnectJitter() time.Duration {
	return time.Duration(mathrand.Int64N(int64(250 * time.Millisecond)))
}

// connectAndServe dials the relay and serves frames until the socket closes or
// ctx is cancelled. Returns whether it managed to connect (for backoff reset).
func (c *Client) connectAndServe(ctx context.Context) (bool, error) {
	dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	// The key goes in a header: a URL is written to proxy and load balancer
	// logs. There is no retry with the key in the URL, which would leak it.
	conn, resp, err := websocket.Dial(dialCtx, c.buildURL(), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + c.key()}},
	})
	cancel()
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusUnauthorized {
			return false, fmt.Errorf("relay refused the key (401): check relay.api_key; it may have been rotated (repowire relay rotate-key), so copy the new key here; a self-hosted relay older than v0.23.6 wants the key in the URL, so upgrade the relay")
		}
		if resp != nil && resp.StatusCode == http.StatusConflict {
			// This id is home under another install (#1582): the relay's
			// detail names the command that takes home back after a
			// reinstall, and the dial is retried, so that command is all
			// the human runs.
			if detail := homeTakenDetail(resp); detail != "" {
				return false, fmt.Errorf("%s: %s", proto.RelayMachineTaken, detail)
			}
			// Another machine is connected under this one's id (its
			// hostname); the relay will not let either displace the other.
			return false, fmt.Errorf("machine_id_taken: another machine is connected to the relay as %q; give this machine another name with daemon.machine_name in ~/.repowire/config.yaml, then restart the daemon", c.daemonID)
		}
		if resp != nil && resp.StatusCode >= 500 {
			return false, dialStatusError{status: resp.StatusCode, err: c.redact(err)}
		}
		return false, c.redact(err)
	}
	conn.SetReadLimit(readLimit)
	defer conn.Close(websocket.StatusNormalClosure, "")
	// Stopping the client closes the socket at once. Writes never carry a
	// cancellable context (writeFrame), so nothing else would end a write the
	// peer has stopped reading, nor the reader queued behind it.
	stopClose := context.AfterFunc(ctx, func() { _ = conn.CloseNow() })
	defer stopClose()
	session := newRelaySession(conn)
	defer session.cancelAll()
	// Workers live exactly as long as this connection: work queued on it
	// never runs after a reconnect.
	sessionCtx, endSession := context.WithCancel(ctx)
	defer endSession()
	c.startWorkers(sessionCtx, session)

	now := time.Now().UTC()
	c.mu.Lock()
	c.connected = true
	c.lastConnected = &now
	c.session = session
	c.mu.Unlock()
	log.Printf("relay: connected to %s", c.relayURL)
	if c.hello != nil {
		frame := c.hello()
		frame["type"] = proto.RelayMachineHello
		if err := session.write(sessionCtx, frame); err != nil {
			log.Printf("relay: machine_hello: %v", err)
		}
	}
	defer func() {
		c.mu.Lock()
		c.connected = false
		c.homeKnown = false
		if c.session == session {
			c.session = nil
		}
		c.mu.Unlock()
		session.failMachines()
	}()

	pingCtx, pingCancel := context.WithCancel(ctx)
	defer pingCancel()
	go keepalive(pingCtx, session, defaultKeepalive, conn.Ping)

	// Ordinary requests remain sequential. Streaming requests run in their own
	// goroutine so the read loop can receive cancellation frames; relaySession
	// serializes the resulting WebSocket writes.
	for {
		var msg map[string]any
		if err := wsjson.Read(ctx, conn, &msg); err != nil {
			if ctx.Err() != nil {
				return true, nil
			}
			return true, err
		}
		c.handleMessage(sessionCtx, session, msg)
	}
}

func (c *Client) handleMessage(ctx context.Context, session *relaySession, msg map[string]any) {
	switch t, _ := msg["type"].(string); t {
	case proto.RelayPing:
		_ = session.write(ctx, map[string]any{"type": proto.RelayPong})
	case proto.RelayHTTPRequest:
		// Off the reader, so a tunneled request that itself waits on the
		// relay (a cross-machine ask) can still receive its answer.
		// The deadline runs from now, not from when a worker is free: the
		// relay's clock started when it sent the frame.
		// The relay answers 504 at its deadline; giving up a little before it
		// means nothing runs, or answers, after the caller has been told 504.
		budget := tunnelDeadline(msg)
		msg[deadlineKey] = time.Now().Add(budget - min(deadlineMargin, budget/10))
		c.admit(ctx, session, session.httpWork, msg)
	case proto.RelayStreamRequest:
		c.startHTTPStream(ctx, session, msg)
	case proto.RelayStreamCancel:
		session.cancelStream(stringField(msg, "request_id"))
	case proto.RelayMachineResponse:
		session.deliverMachine(msg)
	case proto.RelayRemoteRequest:
		c.admit(ctx, session, session.remoteWork, msg)
	case proto.RelayPushResult:
		session.deliverMachine(msg)
	case proto.RelayMachineHelloAck:
		home, _ := msg["home"].(bool)
		homeID, _ := msg["home_id"].(string)
		c.mu.Lock()
		c.homeKnown, c.isHome, c.homeID = homeID != "", home, homeID
		c.mu.Unlock()
	default:
		// Unknown/opaque — ignore (Python logs at debug).
	}
}

// handleHTTPRequest tunnels a relay http_request to the local daemon and returns
// an http_response frame (base64 bodies both ways).
func (c *Client) handleHTTPRequest(ctx context.Context, session *relaySession, msg map[string]any) {
	reqID, _ := msg["request_id"].(string)
	path := requestPath(msg)
	// HTTP MCP is deliberately local-only. A tunneled request originates from
	// the hosted relay even though the final local hop would appear loopback, so
	// reject it here before it can reach the daemon's localhost auth check.
	if path == "/mcp" || strings.HasPrefix(path, "/mcp/") {
		c.sendHTTPResponse(ctx, session, reqID, http.StatusNotFound, nil, []byte("not found"))
		return
	}
	var body []byte
	if b, ok := msg["body"].(string); ok && b != "" {
		body, _ = base64.StdEncoding.DecodeString(b)
	}
	// Work still queued past its deadline is discarded unrun, as
	// serveRemote does: the relay has already answered 504, and running a
	// mutation nobody waits for would be worse than not running it.
	deadline, ok := msg[deadlineKey].(time.Time)
	if !ok {
		deadline = time.Now().Add(tunnelDeadline(msg))
	}
	if !time.Now().Before(deadline) {
		return
	}
	// A deadline past the default is a long-poll: it may hold a worker for up
	// to maxTunnelTimeout, so at most half the workers do, and one more is
	// refused at once instead of starving ordinary requests into their 504.
	if time.Until(deadline) > tunnelTimeout && session != nil {
		select {
		case session.longPolls <- struct{}{}:
			defer func() { <-session.longPolls }()
		default:
			c.sendHTTPResponse(ctx, session, reqID, http.StatusTooManyRequests, nil, []byte(`{"detail":"too many long-polls in flight, not processed"}`))
			return
		}
	}
	reqCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	req, err := c.localRequest(reqCtx, msg, bytes.NewReader(body))
	if err != nil {
		c.sendHTTPResponse(ctx, session, reqID, http.StatusBadGateway, nil, []byte(err.Error()))
		return
	}

	resp, err := c.httpc.Do(req)
	if err != nil {
		c.recordErr(err)
		c.sendHTTPResponse(ctx, session, reqID, http.StatusBadGateway, nil, []byte(err.Error()))
		return
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, readBodyLimit))
	if err != nil {
		// A body cut short is never passed off as the daemon's answer: the
		// caller could not tell it from a whole one (#1429).
		status := http.StatusBadGateway
		if errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
			status = http.StatusGatewayTimeout
		}
		c.sendHTTPResponse(ctx, session, reqID, status, nil, []byte("reading the daemon's response: "+err.Error()))
		return
	}
	c.sendHTTPResponse(ctx, session, reqID, resp.StatusCode, responseHeaders(resp.Header), respBody)
}

// deadlineMargin is taken off the relay's deadline (a tenth of a short
// one): the daemon gives up first, so the caller gets the daemon's own error, and no work runs after
// the relay has answered 504.
const deadlineMargin = time.Second

// A frame may take graceBase plus its size at minRate (bytes per
// second, about 0.5 Mbit/s) before the keepalive calls the link stalled: a
// full 16 MiB frame gets about 4.5 minutes.
//
// maxBuffered bounds the bytes that can still be waiting to leave after a
// Write returns (socket send buffers top out at a few MiB), so the drain
// allowance after the last write is at most about 2 minutes.
type framePace struct {
	graceBase   time.Duration
	minRate     float64 // bytes per second
	maxBuffered int64
}

var defaultPace = framePace{graceBase: 30 * time.Second, minRate: 64 << 10, maxBuffered: 8 << 20}

// maxLongPolls is how many tunneled requests may hold a worker past the
// default deadline at once: half the workers.
const maxLongPolls = remoteWorkers / 2

// deadlineKey holds a queued http_request's absolute deadline, stamped
// when its frame is read. Not a wire field.
const deadlineKey = "\x00deadline"

// tunnelDeadline is how long the local request may take: the relay's
// timeout_ms (the caller's deadline, #437), capped at maxTunnelTimeout, or
// tunnelTimeout from a relay that sends none.
func tunnelDeadline(msg map[string]any) time.Duration {
	ms, ok := msg["timeout_ms"].(float64)
	if !ok || math.IsNaN(ms) || ms <= 0 {
		return tunnelTimeout
	}
	if ms >= float64(maxTunnelTimeout.Milliseconds()) { // compared as a float: a huge value cannot wrap
		return maxTunnelTimeout
	}
	return time.Duration(ms * float64(time.Millisecond))
}

// sendHTTPResponse answers one tunneled request. The relay reads at most
// readLimit per frame and closes the socket on a bigger one, failing every
// request in flight, so a frame over it is measured here, as encoded, and
// replaced by a 502 for this request alone.
func (c *Client) sendHTTPResponse(ctx context.Context, session *relaySession, reqID string, status int, headers map[string]any, body []byte) {
	frame, err := httpResponseFrame(reqID, status, headers, body)
	if err == nil && len(frame) > readLimit {
		log.Printf("relay: response to %s is a %d-byte frame, over the relay's %d; answered 502", reqID, len(frame), readLimit)
		detail, _ := json.Marshal(map[string]string{"detail": fmt.Sprintf(
			"Response is larger than the relay carries (%d-byte frames); request less, such as a summary view or a smaller page", readLimit)})
		frame, err = httpResponseFrame(reqID, http.StatusBadGateway, map[string]any{"content-type": "application/json"}, detail)
	}
	if err != nil {
		log.Printf("relay: response to %s not encoded: %v", reqID, err)
		frame, _ = httpResponseFrame(reqID, http.StatusBadGateway, nil, []byte("response not encoded"))
	}
	_ = session.writeFrame(ctx, frame)
}

func httpResponseFrame(reqID string, status int, headers map[string]any, body []byte) ([]byte, error) {
	if headers == nil {
		headers = map[string]any{}
	}
	return json.Marshal(map[string]any{
		"type":       proto.RelayHTTPResponse,
		"request_id": reqID,
		"status":     status,
		"headers":    headers,
		"body":       base64.StdEncoding.EncodeToString(body),
	})
}

func (c *Client) startHTTPStream(parent context.Context, session *relaySession, msg map[string]any) {
	reqID := stringField(msg, "request_id")
	streamCtx, cancel := context.WithCancel(parent)
	session.addStream(reqID, cancel)
	go func() {
		defer cancel()
		defer session.removeStream(reqID)
		c.handleHTTPStream(streamCtx, session, msg)
	}()
}

func (c *Client) handleHTTPStream(ctx context.Context, session *relaySession, msg map[string]any) {
	reqID := stringField(msg, "request_id")
	path := requestPath(msg)
	if path == "/mcp" || strings.HasPrefix(path, "/mcp/") {
		_ = session.write(ctx, map[string]any{"type": proto.RelayStreamStart, "request_id": reqID, "status": http.StatusNotFound, "headers": map[string]any{}})
		_ = session.write(ctx, map[string]any{"type": proto.RelayStreamEnd, "request_id": reqID})
		return
	}
	req, err := c.localRequest(ctx, msg, nil)
	if err != nil {
		c.sendStreamError(ctx, session, reqID, err)
		return
	}
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		if ctx.Err() == nil {
			c.recordErr(err)
			c.sendStreamError(ctx, session, reqID, err)
		}
		return
	}
	defer resp.Body.Close()
	if err := session.write(ctx, map[string]any{"type": proto.RelayStreamStart, "request_id": reqID, "status": resp.StatusCode, "headers": responseHeaders(resp.Header)}); err != nil {
		return
	}
	buf := make([]byte, 32<<10)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if err := session.write(ctx, map[string]any{"type": proto.RelayStreamChunk, "request_id": reqID, "body": base64.StdEncoding.EncodeToString(buf[:n])}); err != nil {
				return
			}
		}
		if readErr != nil {
			if readErr != io.EOF && ctx.Err() == nil {
				c.recordErr(readErr)
			}
			break
		}
	}
	_ = session.write(ctx, map[string]any{"type": proto.RelayStreamEnd, "request_id": reqID})
}

func requestPath(msg map[string]any) string {
	if path := stringField(msg, "path"); path != "" {
		return path
	}
	return "/"
}

func (c *Client) localRequest(ctx context.Context, msg map[string]any, body io.Reader) (*http.Request, error) {
	method := stringField(msg, "method")
	if method == "" {
		method = http.MethodGet
	}
	u := c.localBaseURL + requestPath(msg)
	if query := stringField(msg, "query_string"); query != "" {
		u += "?" + query
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	copyRequestHeaders(req.Header, msg["headers"])
	c.authorize(req)
	return req, nil
}

func responseHeaders(header http.Header) map[string]any {
	out := make(map[string]any, len(header))
	for key := range header {
		out[key] = header.Get(key)
	}
	return out
}

func (c *Client) sendStreamError(ctx context.Context, session *relaySession, reqID string, err error) {
	_ = session.write(ctx, map[string]any{"type": proto.RelayStreamStart, "request_id": reqID, "status": http.StatusBadGateway, "headers": map[string]any{}})
	_ = session.write(ctx, map[string]any{"type": proto.RelayStreamChunk, "request_id": reqID, "body": base64.StdEncoding.EncodeToString([]byte(err.Error()))})
	_ = session.write(ctx, map[string]any{"type": proto.RelayStreamEnd, "request_id": reqID})
}

func (c *Client) authorize(req *http.Request) {
	if c.authToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.authToken)
	}
}

func copyRequestHeaders(dst http.Header, raw any) {
	headers, _ := raw.(map[string]any)
	for key, value := range headers {
		if !strippedForwardHeaders[strings.ToLower(key)] {
			if text, ok := value.(string); ok {
				dst.Set(key, text)
			}
		}
	}
}

func stringField(msg map[string]any, key string) string {
	value, _ := msg[key].(string)
	return value
}
