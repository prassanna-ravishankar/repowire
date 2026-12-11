// Package relayserver hosts the public relay that local Repowire daemons dial.
package relayserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/repowire/repowire/daemon-go/proto"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const (
	defaultTunnelTimeout = 30 * time.Second
	// maxTunnelTimeout caps how long a tunneled request may hold a caller and
	// a daemon connection, whatever it asks for. The daemon's long-poll routes
	// cap their own waits below it (asks/{cid}/wait at 50s, ask-blocking at
	// 55s), and proxies in front of a hosted relay commonly drop requests
	// idle for 100s. relay/client.go enforces the same cap on its side.
	maxTunnelTimeout   = 90 * time.Second
	streamStartTimeout = 10 * time.Second
)

// TunnelTimeoutHeader is how a caller that long-polls through the tunnel
// says how long to wait for the daemon, in seconds (#437). The request owns
// its deadline, since only it knows it called a route that waits; the relay
// caps it at maxTunnelTimeout and defaults to defaultTunnelTimeout, so an
// ordinary request still fails fast on a hung daemon. The deadline travels
// to the daemon in the http_request frame as timeout_ms.
const TunnelTimeoutHeader = "X-Repowire-Timeout"

// tunnelWaitMargin is added to a route's own wait, so the tunnel outlasts it
// and the route's answer (not a 504) reaches the caller.
const tunnelWaitMargin = 10 * time.Second

// tunnelDeadline is how long the tunnel waits for r: the caller's
// TunnelTimeoutHeader, capped, else the server's default.
func (s *Server) tunnelDeadline(r *http.Request) time.Duration {
	raw := strings.TrimSpace(r.Header.Get(TunnelTimeoutHeader))
	if raw == "" {
		return s.timeout
	}
	secs, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(secs) || secs <= 0 {
		return s.timeout
	}
	if secs >= maxTunnelTimeout.Seconds() { // compared as a float: a huge value cannot wrap
		return maxTunnelTimeout
	}
	return time.Duration(secs * float64(time.Second))
}

var tunnelRoots = []string{
	"/ack", "/answer", "/ask", "/ask-many", "/asks", "/attachments",
	"/broadcast", "/circles", "/conversation", "/conversations", "/deliveries", "/events", "/health", "/hooks", "/inbox",
	"/jobs", "/kill-peer", "/machines", "/messages", "/notify", "/panes", "/peer", "/peers", "/push", "/query",
	"/questions", "/reviews", "/schedules", "/session", "/sessions",
	"/shares", "/spawn", "/traces", "/wire", "/work", "/ws",
}

type daemonConn struct {
	userID      string
	daemonID    string
	connectedAt time.Time
	ws          *websocket.Conn
	// install is the daemon's install id (its state database's epoch), to
	// tell a reconnect from a second machine with the same id.
	install string
	// hello is what the daemon said about itself (rfcs/machines.md); nil
	// for a daemon too old to say. Guarded by Server.mu.
	hello *machineHello

	once      sync.Once
	writeSlot chan struct{}
	life      context.Context // cancelled once the connection is replaced or gone
	end       context.CancelFunc
}

// errConnEnded is a write to a connection that was replaced or went away.
var errConnEnded = errors.New("daemon connection ended")

func (c *daemonConn) init() {
	c.once.Do(func() {
		c.writeSlot = make(chan struct{}, 1)
		c.life, c.end = context.WithCancel(context.Background())
	})
}

// retire ends the connection's life: writes waiting on it fail at once.
func (c *daemonConn) retire() {
	c.init()
	c.end()
}

// daemonFrameLimit is the largest frame a daemon's relay client reads
// (relay/client.go readLimit); a bigger one would make it close the whole
// tunnel, failing every request in flight (#663). It also bounds what the
// relay reads from a daemon.
const daemonFrameLimit = proto.RelayFrameLimit

// errFrameTooLarge is a frame over daemonFrameLimit once encoded; it is
// refused here and never reaches the socket.
var errFrameTooLarge = errors.New("frame is larger than a daemon reads")

// A frame write may take frameWriteBase plus its size at frameWriteRate
// (about 0.5 Mbit/s) before the link counts as stuck and is closed.
const (
	frameWriteBase = 30 * time.Second
	frameWriteRate = 64 << 10
)

// write serializes frames on the socket. Waiting for the slot honours ctx and
// the connection's life, so neither a stuck writer nor a replaced socket can
// hold a caller past its deadline.
//
// The write itself never carries ctx (#686): coder/websocket closes the whole
// socket when a write's context ends, so one phone request cancelled mid-write
// would drop the daemon's tunnel for every other request. A frame whose
// caller is gone is dropped before it starts; one on the wire is bounded by
// its own size-based timeout and by the connection's life.
func (c *daemonConn) write(ctx context.Context, value any) error {
	c.init()
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(raw) > daemonFrameLimit {
		return fmt.Errorf("%w: %d bytes", errFrameTooLarge, len(raw))
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer context.AfterFunc(c.life, func() { cancel(errConnEnded) })()
	select {
	case c.writeSlot <- struct{}{}:
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	defer func() { <-c.writeSlot }()
	if ctx.Err() != nil { // the caller left while waiting for the slot
		return context.Cause(ctx)
	}
	wctx, wcancel := context.WithTimeout(context.Background(), frameWriteBase+time.Duration(len(raw))*time.Second/frameWriteRate)
	defer wcancel()
	defer context.AfterFunc(c.life, wcancel)()
	if err := c.ws.Write(wctx, websocket.MessageText, raw); err != nil {
		if c.life.Err() != nil {
			return errConnEnded
		}
		return err
	}
	return nil
}

type pendingRequest struct {
	conn *daemonConn
	ch   chan map[string]any
}

// Server keeps live tunnel connections and share links in memory. Relay identity
// is derived from the full secret; optional OAuth grants live in SQLite.
type Server struct {
	mu          sync.Mutex
	connections map[string]*daemonConn
	users       map[string]map[string]*daemonConn
	pending     map[string]*pendingRequest
	oauth       *relayOAuth
	tokens      *tokenStore
	proxy       clientProxy // what sits in front of the relay (oauth_client_ip.go)
	apns        *apnsSender
	pushOwners  *pushBindings // which relay user registered each APNs token
	webOut      string
	timeout     time.Duration
	mux         *http.ServeMux
	// draining is set when the relay is shutting down (Drain): it takes no
	// new daemons and reports itself not ready. Guarded by mu, the same lock
	// registerConn takes, so no daemon can register after a drain begins.
	draining bool
	// urlKeyDaemons holds each daemon that dialled with its key in the URL,
	// so daemonKey logs it once.
	urlKeyDaemons sync.Map
	// keyUses are the live daemon connections and streams of each key, cut
	// when a rotated key ends (rotation.go).
	keyUses *keyUses
	// retiredLog rate-limits the log lines of refused retired keys (#1087).
	retiredLog *retiredLog
}

func New(webOut string) *Server {
	s := &Server{
		connections: map[string]*daemonConn{},
		users:       map[string]map[string]*daemonConn{},
		pending:     map[string]*pendingRequest{},
		tokens:      newTokenStore(),
		keyUses:     newKeyUses(),
		retiredLog:  newRetiredLog(),
		pushOwners:  newPushBindings(),
		webOut:      webOut,
		timeout:     defaultTunnelTimeout,
		mux:         http.NewServeMux(),
	}
	s.routes()
	return s
}

// Handler serves every route, each request first through the proxy's door
// check (clientProxy.atDoor).
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mux.ServeHTTP(w, s.proxy.atDoor(r))
	})
}

// useProxy sets what sits in front of the relay, for the door check and for
// every limit that reads a caller's address.
func (s *Server) useProxy(p clientProxy) {
	s.proxy = p
	s.tokens.keyLimit.proxy = p
	s.tokens.pairs.claims.proxy = p
	if s.oauth != nil {
		s.oauth.registrationLimit.proxy = p
	}
}

func (s *Server) routes() {
	s.mux.HandleFunc("POST /auth", s.auth)
	s.mux.HandleFunc("POST /push/devices/verify", s.verifyPushDevice)
	s.mux.HandleFunc("GET /dashboard", s.dashboard)
	s.mux.HandleFunc("GET /auth/check", s.authCheck)
	s.mux.HandleFunc("GET /health", s.health)
	s.mux.HandleFunc("GET /events/stream", s.eventsStream)
	s.mux.HandleFunc("GET /peers/{peer}/pane/stream", s.paneStream)
	s.mux.HandleFunc("POST /api/v1/register", s.registerToken)
	s.mux.HandleFunc("POST /api/v1/keys/rotate", s.rotateKey)
	s.mux.HandleFunc("POST /api/v1/keys/revoke-previous", s.revokePreviousKeys)
	s.mux.HandleFunc("POST /api/v1/pair", s.createPairing)
	s.mux.HandleFunc("POST /api/v1/pair/claim", s.claimPairing)
	s.mux.HandleFunc("POST /api/v1/pair/collect", s.collectPairing)
	s.mux.HandleFunc("GET /api/v1/pair/{pair_id}", s.readPairing)
	s.mux.HandleFunc("POST /api/v1/pair/{pair_id}/approve", s.approvePairing)
	s.mux.HandleFunc("GET /api/v1/devices", s.listDevices)
	s.mux.HandleFunc("DELETE /api/v1/devices/{key_id}", s.revokeDevice)
	s.mux.HandleFunc("GET /api/v1/daemons", s.listDaemons)
	s.mux.HandleFunc("GET /api/v1/machines", s.listMachines)
	s.mux.HandleFunc("PUT /api/v1/machines/home", s.setHomeMachine)
	s.mux.HandleFunc("POST /api/v1/share", s.createShare)
	s.mux.HandleFunc("GET /api/v1/share", s.listShares)
	s.mux.HandleFunc("DELETE /api/v1/share/{share_id}", s.revokeShare)
	s.mux.HandleFunc("GET /s/{share_id}", s.shareViewer)
	s.mux.HandleFunc("GET /s/{share_id}/stream", s.shareStream)
	s.mux.HandleFunc("POST /s/{share_id}/ask", s.shareAsk)
	s.mux.HandleFunc("/ws/relay", s.relayWebSocket)
	s.mux.HandleFunc("/d/{token}/{path...}", s.legacyTunnel)
	if s.webOut != "" {
		next := filepath.Join(s.webOut, "_next")
		if stat, err := os.Stat(next); err == nil && stat.IsDir() {
			s.mux.Handle("/_next/", http.StripPrefix("/_next/", http.FileServer(http.Dir(next))))
		}
	}
	s.mux.HandleFunc("/", s.cookieTunnel)
}

func connKey(userID, daemonID string) string { return userID + "/" + daemonID }

// registerConn makes c the connection for its daemon, returning the one it
// replaced. It refuses (ok false) while the relay is draining.
func (s *Server) registerConn(c *daemonConn) (old *daemonConn, ok bool) {
	old, err := s.claimConn(c)
	return old, err == nil
}

// claimConn is registerConn that says why it refused: the relay is
// draining, or the id belongs to another connected install
// (errMachineTaken). Today's silent replace made two same-named machines
// flap; a reconnect from the same install still replaces its old connection.
func (s *Server) claimConn(c *daemonConn) (old *daemonConn, err error) {
	key := connKey(c.userID, c.daemonID)
	s.mu.Lock()
	if s.draining {
		s.mu.Unlock()
		return nil, errDraining
	}
	old = s.connections[key]
	if old != nil && old != c && !sameMachine(old.install, c.install) {
		s.mu.Unlock()
		return nil, errMachineTaken
	}
	s.connections[key] = c
	// Work sent to a replaced connection fails now, not at its deadline.
	if old != nil && old != c {
		s.failPendingLocked(old)
		old.retire()
	}
	if s.users[c.userID] == nil {
		s.users[c.userID] = map[string]*daemonConn{}
	}
	s.users[c.userID][key] = c
	s.mu.Unlock()
	return old, nil
}

func (s *Server) unregisterConn(c *daemonConn) {
	s.mu.Lock()
	key := connKey(c.userID, c.daemonID)
	if s.connections[key] != c {
		s.mu.Unlock()
		return
	}
	delete(s.connections, key)
	delete(s.users[c.userID], key)
	if len(s.users[c.userID]) == 0 {
		delete(s.users, c.userID)
	}
	s.failPendingLocked(c)
	s.mu.Unlock()
	c.retire()
}

func (s *Server) daemon(userID, daemonID string) *daemonConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.connections[connKey(userID, daemonID)]
}

func (s *Server) anyDaemon(userID string) *daemonConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, conn := range s.users[userID] {
		return conn
	}
	return nil
}

func (s *Server) allDaemons(userID string) []*daemonConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*daemonConn, 0, len(s.users[userID]))
	for _, conn := range s.users[userID] {
		out = append(out, conn)
	}
	return out
}

// failPendingLocked ends every request waiting on c. Callers hold s.mu.
func (s *Server) failPendingLocked(c *daemonConn) {
	for id, pending := range s.pending {
		if pending.conn == c {
			delete(s.pending, id)
			select {
			case pending.ch <- map[string]any{"type": "daemon_disconnected"}:
			default:
			}
		}
	}
}

// addPending registers a request on conn and reports whether it was
// admitted. It is refused when conn is no longer current (replaced or gone
// between lookup and here) or the relay is draining; the caller must then not
// send the request at all, so nothing reaches a socket that is going away.
func (s *Server) addPending(id string, conn *daemonConn) (chan map[string]any, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.draining || s.connections[connKey(conn.userID, conn.daemonID)] != conn {
		return nil, false
	}
	ch := make(chan map[string]any, 16)
	s.pending[id] = &pendingRequest{conn: conn, ch: ch}
	return ch, true
}

func (s *Server) removePending(id string) {
	s.mu.Lock()
	delete(s.pending, id)
	s.mu.Unlock()
}

// deliverPending hands a response frame to the request waiting for it, but
// only when it arrives on the connection the request was sent to: another
// daemon must not be able to complete or overwrite someone else's request.
func (s *Server) deliverPending(from *daemonConn, msg map[string]any) {
	id, _ := msg["request_id"].(string)
	s.mu.Lock()
	pending := s.pending[id]
	s.mu.Unlock()
	if pending != nil && pending.conn == from {
		select {
		case pending.ch <- msg:
		default:
			select {
			case <-pending.ch:
			default:
			}
			select {
			case pending.ch <- map[string]any{"type": "relay_overflow"}:
			default:
			}
		}
	}
}

func (s *Server) landing(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie("rw_token"); err == nil {
		if _, ok := s.keyFor(r, cookie.Value); ok {
			http.Redirect(w, r, "/dashboard", http.StatusFound)
			return
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, landingHTML(r.URL.Query().Get("error")))
}

func (s *Server) auth(w http.ResponseWriter, r *http.Request) {
	if !signInOrigin(r) {
		http.Redirect(w, r, "/?error=bad_origin", http.StatusSeeOther)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/?error=missing_token", http.StatusSeeOther)
		return
	}
	token := strings.TrimSpace(r.Form.Get("token"))
	if token == "" {
		http.Redirect(w, r, "/?error=missing_token", http.StatusSeeOther)
		return
	}
	key, ok := s.keyFor(r, token)
	if !ok {
		http.Redirect(w, r, "/?error=invalid_key", http.StatusSeeOther)
		return
	}
	if s.anyDaemon(key.UserID) == nil {
		http.Redirect(w, r, "/?error=no_daemon", http.StatusSeeOther)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "rw_token", Value: token, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode, MaxAge: 30 * 24 * 3600})
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

// signInOrigin reports whether the sign-in form came from this relay's own
// page. A browser sends Origin on every cross-site POST, so a form posted by
// another site carries a foreign Origin and must not receive the cookie: the
// victim's browser would land in the attacker's dashboard (login CSRF). A
// client that sends neither header (curl, an app) is not a browser form and
// has no browser session to hijack, so it still signs in.
func signInOrigin(r *http.Request) bool {
	own := []string{r.Host}
	if fwd := r.Header.Get("X-Forwarded-Host"); fwd != "" {
		own = append(own, strings.TrimSpace(strings.Split(fwd, ",")[0]))
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		return originHostIn(origin, own)
	}
	if referer := r.Header.Get("Referer"); referer != "" {
		return originHostIn(referer, own)
	}
	return true
}

// originHostIn reports whether raw, an Origin or Referer value, names one of
// the hosts the relay is served under.
func originHostIn(raw string, own []string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	for _, host := range own {
		if strings.EqualFold(u.Host, host) {
			return true
		}
	}
	return false
}

// authCheck answers whether the caller's dashboard cookie is valid: 204 or
// 401, nothing else. The hosted dashboard is served apart from the relay
// (#768), by a web server that only checks the cookie is present; the page
// asks here itself as it opens and sends a refused browser to sign in, so
// the sign-in gate stays the relay's.
func (s *Server) authCheck(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := s.cookieKey(r); !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.cookieKey(r); !ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	path := filepath.Join(s.webOut, "dashboard.html")
	if stat, err := os.Stat(path); s.webOut == "" || err != nil || stat.IsDir() {
		http.Error(w, "The hosted dashboard is served by repowire-web, not this relay (#768).", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Cache-Control", "no-cache, must-revalidate")
	http.ServeFile(w, r, path)
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	count, draining := len(s.connections), s.draining
	s.mu.Unlock()
	if draining {
		// Not ready: the load balancer stops sending work here.
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "draining", "connected_daemons": count})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "connected_daemons": count})
}

// Shutdown budgets (rfcs/relay-deploys.md): the whole shutdown stays well
// inside the pod's termination grace.
const (
	drainBudget     = 5 * time.Second // closing every daemon socket
	shutdownBudget  = 3 * time.Second // http.Server.Shutdown after the drain
	restartCloseMsg = "relay restarting"
)

// Drain hands every connected daemon off before the relay stops. It marks
// the relay draining (no new daemons, /health 503), fails the work waiting on
// each connection, and closes every daemon socket with 1012 (service restart)
// concurrently. It returns when all closes are done or budget has passed.
//
// The close goes first and the connection retires only after it: retiring
// cancels a frame write in flight, and the library answers a cancelled write
// by closing the socket hard, which a busy daemon would see as a bare EOF.
// A close waits for that write to finish, then for the daemon's reply; the
// library bounds each wait at 5s and budget bounds the whole drain. No new
// work reaches a draining connection (addPending). No network call runs
// under s.mu.
func (s *Server) Drain(budget time.Duration) {
	s.mu.Lock()
	s.draining = true
	conns := make([]*daemonConn, 0, len(s.connections))
	for _, c := range s.connections {
		conns = append(conns, c)
		s.failPendingLocked(c)
	}
	s.mu.Unlock()
	var wg sync.WaitGroup
	for _, c := range conns {
		wg.Add(1)
		go func(c *daemonConn) {
			defer wg.Done()
			_ = c.ws.Close(websocket.StatusServiceRestart, restartCloseMsg)
			c.retire()
		}(c)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(budget):
	}
}

func (s *Server) isDraining() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.draining
}

func (s *Server) registerToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		UserID string `json:"user_id"`
	}
	if decodeJSON(r, &req) != nil || strings.TrimSpace(req.UserID) == "" {
		writeError(w, http.StatusBadRequest, "user_id is required")
		return
	}
	writeJSON(w, http.StatusOK, s.tokens.register(r))
}

// headerKey reads the relay key a native client sends: X-API-Key or
// Authorization: Bearer.
func (s *Server) headerKey(r *http.Request) (APIKey, bool) {
	if key := r.Header.Get("X-API-Key"); key != "" {
		return s.keyFor(r, key)
	}
	// The auth scheme is case-insensitive (RFC 7235).
	header := r.Header.Get("Authorization")
	if len(header) < 7 || !strings.EqualFold(header[:7], "bearer ") {
		return APIKey{}, false
	}
	return s.keyFor(r, strings.TrimSpace(header[7:]))
}

// sendsHeaderKey reports whether r carries a key in a header, valid or not.
func sendsHeaderKey(r *http.Request) bool {
	return r.Header.Get("Authorization") != "" || r.Header.Get("X-API-Key") != ""
}

// clientKey accepts a header key (native apps) or the dashboard cookie.
func (s *Server) clientKey(r *http.Request) (APIKey, bool) {
	if key, ok := s.headerKey(r); ok {
		return key, true
	}
	return s.cookieKey(r)
}

func (s *Server) cookieKey(r *http.Request) (APIKey, bool) {
	cookie, err := r.Cookie("rw_token")
	if err != nil {
		return APIKey{}, false
	}
	return s.keyFor(r, cookie.Value)
}

func (s *Server) listDaemons(w http.ResponseWriter, r *http.Request) {
	key, ok := s.headerKey(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "Invalid API key")
		return
	}
	daemons := s.allDaemons(key.UserID)
	sort.Slice(daemons, func(i, j int) bool { return daemons[i].daemonID < daemons[j].daemonID })
	out := make([]map[string]any, 0, len(daemons))
	for _, daemon := range daemons {
		out = append(out, map[string]any{"daemon_id": daemon.daemonID, "connected_at": daemon.connectedAt.Format(time.RFC3339Nano)})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) createShare(w http.ResponseWriter, r *http.Request) {
	key, ok := s.headerKey(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "Invalid API key")
		return
	}
	var req struct {
		PeerName    string `json:"peer_name"`
		PeerID      string `json:"peer_id"`
		Machine     string `json:"machine"`
		Permissions string `json:"permissions"`
		TTLSeconds  *int   `json:"ttl_secs"`
	}
	if decodeJSON(r, &req) != nil || strings.TrimSpace(req.PeerName) == "" {
		writeError(w, http.StatusBadRequest, "peer_name is required")
		return
	}
	if req.Permissions == "" {
		req.Permissions = "ro"
	}
	if req.Permissions != "ro" && req.Permissions != "rw" {
		writeError(w, http.StatusBadRequest, "permissions must be 'ro' or 'rw'")
		return
	}
	var ttl time.Duration
	if req.TTLSeconds != nil {
		if *req.TTLSeconds <= 0 {
			writeError(w, http.StatusBadRequest, "ttl_secs must be a positive integer")
			return
		}
		ttl = time.Duration(*req.TTLSeconds) * time.Second
	}
	if s.anyDaemon(key.UserID) == nil {
		writeError(w, http.StatusBadGateway, "No daemon connected")
		return
	}
	share, err := s.tokens.createShare(key.UserID, req.PeerName, strings.TrimSpace(req.PeerID), strings.TrimSpace(req.Machine), req.Permissions, ttl)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Share store unavailable")
		return
	}
	writeJSON(w, http.StatusOK, share)
}

func (s *Server) listShares(w http.ResponseWriter, r *http.Request) {
	key, ok := s.headerKey(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "Invalid API key")
		return
	}
	shares, err := s.tokens.listShares(key.UserID)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Share store unavailable")
		return
	}
	writeJSON(w, http.StatusOK, shares)
}

func (s *Server) revokeShare(w http.ResponseWriter, r *http.Request) {
	key, ok := s.headerKey(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "Invalid API key")
		return
	}
	id := r.PathValue("share_id")
	share, ok, err := s.tokens.share(id)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Share store unavailable")
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "Share token not found")
		return
	}
	if share.UserID != key.UserID {
		writeError(w, http.StatusForbidden, "Not your share token")
		return
	}
	if _, err := s.tokens.revokeShare(id); err != nil {
		writeError(w, http.StatusServiceUnavailable, "Share store unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "share_id": id})
}

func (s *Server) shareViewer(w http.ResponseWriter, r *http.Request) {
	share, ok, err := s.tokens.share(r.PathValue("share_id"))
	if err != nil {
		http.Error(w, "Share links are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	if !ok {
		http.Error(w, "Share link not found or expired.", http.StatusNotFound)
		return
	}
	if conn, _, _ := s.target(share.UserID, share.Machine); conn == nil {
		http.Error(w, "Session owner is not connected.", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, viewerHTML(share))
}

func (s *Server) shareAsk(w http.ResponseWriter, r *http.Request) {
	share, ok, err := s.tokens.share(r.PathValue("share_id"))
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Share store unavailable")
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "Share not found or expired")
		return
	}
	if share.Permissions != "rw" {
		writeError(w, http.StatusForbidden, "This share link is read-only")
		return
	}
	conn, _, _ := s.target(share.UserID, share.Machine)
	if conn == nil {
		writeError(w, http.StatusServiceUnavailable, "Session owner not connected")
		return
	}
	var req struct {
		Text string `json:"text"`
	}
	if decodeJSON(r, &req) != nil || strings.TrimSpace(req.Text) == "" {
		writeError(w, http.StatusBadRequest, "text is required")
		return
	}
	body, _ := json.Marshal(map[string]any{"from_peer": "guest", "to_peer": share.address(), "text": strings.TrimSpace(req.Text)})
	r2 := r.Clone(r.Context())
	r2.Method = http.MethodPost
	r2.Body = io.NopCloser(bytes.NewReader(body))
	r2.Header = http.Header{"Content-Type": []string{"application/json"}}
	s.tunnel(w, r2, conn, "/ask")
}

func isTunnelPath(path string) bool {
	for _, root := range tunnelRoots {
		if path == root || strings.HasPrefix(path, root+"/") {
			return true
		}
	}
	return false
}

func (s *Server) legacyTunnel(w http.ResponseWriter, r *http.Request) {
	key, ok := s.keyFor(r, r.PathValue("token"))
	if !ok {
		writeError(w, http.StatusUnauthorized, "Invalid API key")
		return
	}
	conn := s.requestTarget(w, r, key.UserID)
	if conn == nil {
		return
	}
	s.tunnel(w, r, conn, "/"+r.PathValue("path"))
}

func (s *Server) cookieTunnel(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == "/" {
		s.landing(w, r)
		return
	}
	if s.serveStatic(w, r) {
		return
	}
	if !isTunnelPath(r.URL.Path) {
		http.NotFound(w, r)
		return
	}
	key, ok := s.clientKey(r)
	if !ok {
		if sendsHeaderKey(r) {
			writeError(w, http.StatusUnauthorized, "Invalid API key")
		} else {
			http.Redirect(w, r, "/", http.StatusFound)
		}
		return
	}
	conn := s.requestTarget(w, r, key.UserID)
	if conn == nil {
		return
	}
	s.tunnel(w, r, conn, r.URL.Path)
}

func (s *Server) serveStatic(w http.ResponseWriter, r *http.Request) bool {
	if s.webOut == "" {
		return false
	}
	ext := strings.ToLower(filepath.Ext(r.URL.Path))
	switch ext {
	case ".ico", ".webp", ".png", ".jpg", ".jpeg", ".svg", ".gif", ".woff", ".woff2":
	default:
		return false
	}
	rel := strings.TrimPrefix(filepath.Clean("/"+r.URL.Path), string(filepath.Separator))
	path := filepath.Join(s.webOut, rel)
	if stat, err := os.Stat(path); err != nil || stat.IsDir() {
		return false
	}
	http.ServeFile(w, r, path)
	return true
}

func (s *Server) tunnel(w http.ResponseWriter, r *http.Request, conn *daemonConn, path string) {
	id := randomID("req_", 16)
	ch, admitted := s.addPending(id, conn)
	if !admitted {
		writeError(w, http.StatusBadGateway, "Daemon disconnected")
		return
	}
	defer s.removePending(id)
	// One byte past the limit tells a body that was cut from one that fits.
	body, _ := io.ReadAll(io.LimitReader(r.Body, daemonFrameLimit+1))
	if len(body) > daemonFrameLimit {
		writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Request body is larger than the tunnel carries (%d bytes)", daemonFrameLimit))
		return
	}
	headers := map[string]string{}
	for name, values := range r.Header {
		lower := strings.ToLower(name)
		if lower == "host" || lower == "connection" || lower == "transfer-encoding" || lower == "cookie" || lower == "authorization" || lower == "x-api-key" {
			continue
		}
		headers[name] = strings.Join(values, ", ")
	}
	deadline := s.tunnelDeadline(r)
	msg := map[string]any{"type": proto.RelayHTTPRequest, "request_id": id, "method": r.Method, "path": path, "headers": headers, "query_string": r.URL.RawQuery,
		// The daemon's relay client bounds its local request by this, so both
		// ends give up together (an older client ignores it and keeps 30s).
		"timeout_ms": deadline.Milliseconds()}
	if len(body) > 0 {
		msg["body"] = base64.StdEncoding.EncodeToString(body)
	}
	if err := conn.write(r.Context(), msg); err != nil {
		if errors.Is(err, errFrameTooLarge) {
			// Base64 grows a body by a third: about 12 MiB is the most a
			// tunneled request can carry.
			writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Request is larger than the tunnel carries (%d-byte frames once encoded); send less, such as a smaller attachment", daemonFrameLimit))
			return
		}
		writeError(w, http.StatusBadGateway, "Failed to reach daemon")
		return
	}
	timer := time.NewTimer(deadline)
	defer timer.Stop()
	select {
	case response := <-ch:
		if response["type"] == "daemon_disconnected" {
			writeError(w, http.StatusBadGateway, "Daemon disconnected")
			return
		}
		writeTunnelResponse(w, response)
		s.observePushRegistration(r.Method, path, body, intValue(response["status"], http.StatusOK), conn.userID)
	case <-timer.C:
		writeError(w, http.StatusGatewayTimeout, "Daemon did not respond in time")
	case <-r.Context().Done():
	}
}

func (s *Server) eventsStream(w http.ResponseWriter, r *http.Request) {
	key, ok := s.clientKey(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	conn := s.requestTarget(w, r, key.UserID)
	if conn == nil {
		return
	}
	ctx, release := s.keyUses.hold(r.Context(), key)
	defer release()
	s.streamTunnel(w, r.WithContext(ctx), conn, nil, "/events/stream", r.URL.RawQuery)
}

// paneStream tunnels a peer's read-only pane view (#665) to its owner. It is
// owner only, like the event stream; a share link has no route to it (a pane
// can show what the event feed never carries).
func (s *Server) paneStream(w http.ResponseWriter, r *http.Request) {
	key, ok := s.cookieKey(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	// One path segment, literally: PathEscape keeps "." and "..", which the
	// daemon's router would resolve against the path.
	peer := r.PathValue("peer")
	if peer == "" || peer == "." || peer == ".." {
		writeError(w, http.StatusNotFound, "Peer not found")
		return
	}
	conn := s.requestTarget(w, r, key.UserID)
	if conn == nil {
		return
	}
	ctx, release := s.keyUses.hold(r.Context(), key)
	defer release()
	s.streamTunnel(w, r.WithContext(ctx), conn, nil, "/peers/"+url.PathEscape(peer)+"/pane/stream", r.URL.RawQuery)
}

func (s *Server) shareStream(w http.ResponseWriter, r *http.Request) {
	share, ok, err := s.tokens.share(r.PathValue("share_id"))
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Share store unavailable")
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "Share not found or expired")
		return
	}
	conn, _, _ := s.target(share.UserID, share.Machine)
	if conn == nil {
		writeError(w, http.StatusServiceUnavailable, "Session owner not connected")
		return
	}
	s.streamTunnel(w, r, conn, &share, "/events/stream", "")
}

// streamTunnel proxies a daemon stream at path: the event stream, or an
// owner's pane view. The owner's query passes through (the dashboard opens
// the event stream with surface=dashboard); a share's never does.
func (s *Server) streamTunnel(w http.ResponseWriter, r *http.Request, conn *daemonConn, share *ShareToken, path, query string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	id := randomID("stream_", 16)
	ch, admitted := s.addPending(id, conn)
	if !admitted {
		writeError(w, http.StatusBadGateway, "Daemon disconnected")
		return
	}
	defer s.removePending(id)
	ctx := r.Context()
	if err := conn.write(ctx, map[string]any{"type": proto.RelayStreamRequest, "request_id": id, "method": "GET", "path": path, "headers": map[string]string{}, "query_string": query}); err != nil {
		writeError(w, http.StatusBadGateway, "Failed to reach daemon")
		return
	}
	defer func() {
		cancelCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = conn.write(cancelCtx, map[string]any{"type": proto.RelayStreamCancel, "request_id": id})
	}()

	startTimer := time.NewTimer(streamStartTimeout)
	defer startTimer.Stop()
	select {
	case start := <-ch:
		if start["type"] != proto.RelayStreamStart {
			writeError(w, http.StatusBadGateway, "Daemon stream failed")
			return
		}
		status := intValue(start["status"], http.StatusOK)
		copyHeaders(w.Header(), start["headers"])
		// A refusal (a pane view's JSON error, say) keeps its own type.
		if status == http.StatusOK {
			w.Header().Set("Content-Type", "text/event-stream")
		}
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(status)
		flusher.Flush()
	case <-startTimer.C:
		writeError(w, http.StatusGatewayTimeout, "Daemon stream did not start")
		return
	case <-ctx.Done():
		return
	}

	filter := &ssePeerFilter{share: share}
	for {
		select {
		case msg := <-ch:
			switch msg["type"] {
			case proto.RelayStreamChunk:
				body, _ := base64.StdEncoding.DecodeString(stringValue(msg["body"]))
				if share != nil {
					body = filter.write(body)
					// Fails closed: a store error ends the stream too, so a
					// revoked link never keeps streaming.
					if _, valid, err := s.tokens.share(r.PathValue("share_id")); !valid || err != nil {
						_, _ = io.WriteString(w, "data: {\"type\":\"share_expired\"}\n\n")
						flusher.Flush()
						return
					}
				}
				if len(body) > 0 {
					if _, err := w.Write(body); err != nil {
						return
					}
					flusher.Flush()
				}
			case "http_stream_end", "daemon_disconnected":
				return
			case "relay_overflow":
				_, _ = io.WriteString(w, "event: error\ndata: {\"detail\":\"relay stream overflow\"}\n\n")
				flusher.Flush()
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

type ssePeerFilter struct {
	share *ShareToken
	buf   []byte
}

func (f *ssePeerFilter) write(chunk []byte) []byte {
	f.buf = append(f.buf, chunk...)
	var out bytes.Buffer
	for {
		idx := bytes.Index(f.buf, []byte("\n\n"))
		if idx < 0 {
			break
		}
		frame := append([]byte(nil), f.buf[:idx+2]...)
		f.buf = f.buf[idx+2:]
		trimmed := strings.TrimSpace(string(frame))
		if strings.HasPrefix(trimmed, ":") {
			out.Write(frame)
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
		var event map[string]any
		if json.Unmarshal([]byte(data), &event) == nil && f.share.shows(event) {
			out.Write(frame)
		}
	}
	return out.Bytes()
}

// daemonKey reads the relay key from a daemon's dial: from its header, or,
// when the dial carries none, from the URL, as daemons before v0.23.6 send it.
// A header key never falls back to the URL. A URL key is logged once per
// daemon, without the key, so the relay shows who is left to upgrade.
func (s *Server) daemonKey(r *http.Request, daemonID string) (APIKey, bool) {
	if sendsHeaderKey(r) {
		return s.headerKey(r)
	}
	key, ok := s.keyFor(r, r.URL.Query().Get("api_key"))
	if ok {
		if _, seen := s.urlKeyDaemons.LoadOrStore(key.UserID+"\x00"+daemonID, struct{}{}); !seen {
			log.Printf("relay: daemon %q sent its relay key in the URL; upgrade it", daemonID)
		}
	}
	return key, ok
}

func (s *Server) relayWebSocket(w http.ResponseWriter, r *http.Request) {
	daemonID := r.URL.Query().Get("daemon_id")
	key, ok := s.daemonKey(r, daemonID)
	install := r.URL.Query().Get("install")
	if !ok || daemonID == "" {
		http.Error(w, "invalid api_key or daemon_id", http.StatusUnauthorized)
		return
	}
	if key.device() {
		// A paired device is a client of its owner's machines, never one.
		http.Error(w, errDeviceKey.Error(), http.StatusForbidden)
		return
	}
	if s.isDraining() {
		http.Error(w, restartCloseMsg, http.StatusServiceUnavailable)
		return
	}
	// The registry records a key where a daemon uses it, not on every
	// request: any well-formed key passes validate, so recording there would
	// let anyone grow the table. Every tenant that matters has a daemon.
	s.tokens.record(r, secretHash(key.Key), keySeen)
	if existing := s.daemon(key.UserID, daemonID); existing != nil && !sameMachine(existing.install, install) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": proto.RelayMachineTaken, "machine": daemonID,
			"detail": "Another machine is connected as " + daemonID + "; give this machine another name (its hostname)"})
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	conn.SetReadLimit(daemonFrameLimit)
	daemon := &daemonConn{userID: key.UserID, daemonID: daemonID, connectedAt: time.Now().UTC(), ws: conn, install: install}
	old, claimErr := s.claimConn(daemon)
	if errors.Is(claimErr, errMachineTaken) {
		// Another install took the id between the check above and here.
		_ = conn.Close(websocket.StatusCode(proto.RelayCloseMachineTaken), proto.RelayMachineTaken)
		return
	}
	if claimErr != nil {
		// A drain began after the check above: hand this one off too.
		_ = conn.Close(websocket.StatusServiceRestart, restartCloseMsg)
		return
	}
	if old != nil {
		_ = old.ws.Close(websocket.StatusCode(proto.RelayCloseReplaced), "Replaced by new connection")
	}
	// A rotated key's end closes the connection, with 4001 saying why: a
	// connected daemon never makes the next request validate would refuse.
	keyLife, release := s.keyUses.hold(r.Context(), key)
	defer release()
	stopKeyClose := context.AfterFunc(keyLife, func() {
		if r.Context().Err() == nil {
			_ = conn.Close(websocket.StatusCode(proto.RelayCloseKeyEnded), "relay key expired or revoked")
		}
	})
	defer stopKeyClose()
	ctx := r.Context()
	work := s.startMachineWorkers(ctx, daemon)
	pushes := s.startPushWorkers(ctx, daemon)
	log.Printf("relay server: daemon connected %s/%s", key.UserID, daemonID)
	defer func() {
		s.unregisterConn(daemon)
		s.leftHome(daemon)
		_ = conn.CloseNow()
		log.Printf("relay server: daemon disconnected %s/%s", key.UserID, daemonID)
	}()

	for {
		var msg map[string]any
		if err := wsjson.Read(ctx, conn, &msg); err != nil {
			return
		}
		// Daemons reach each other only through machine_request, which the
		// relay re-issues under its own id (machines.go). Anything else a
		// daemon sends is a response to the relay or is dropped.
		switch stringValue(msg["type"]) {
		case proto.RelayPong:
		case proto.RelayHTTPResponse, proto.RelayStreamStart, proto.RelayStreamChunk, proto.RelayStreamEnd:
			s.deliverPending(daemon, msg)
		case proto.RelayMachineList:
			s.answerMachineList(ctx, daemon, msg)
		case proto.RelayMachineHello:
			s.onMachineHello(ctx, daemon, msg)
		case proto.RelayMachineRequest:
			work.admit(ctx, msg)
		case proto.RelayPush:
			pushes.admit(ctx, msg)
		}
	}
}

const (
	pushWorkers = 4
	pushQueue   = 16
)

// pushWork sends one connection's push frames on a bounded pool. Refusals
// (push off, rate limit, full queue) are answered inline from the read loop,
// so a flooding daemon costs a mutex check per frame, never a goroutine.
type pushWork struct {
	s      *Server
	daemon *daemonConn
	queue  chan map[string]any
}

func (s *Server) startPushWorkers(ctx context.Context, daemon *daemonConn) *pushWork {
	p := &pushWork{s: s, daemon: daemon, queue: make(chan map[string]any, pushQueue)}
	for range pushWorkers {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case msg := <-p.queue:
					p.send(ctx, msg)
				}
			}
		}()
	}
	return p
}

func (p *pushWork) admit(ctx context.Context, msg map[string]any) {
	switch {
	case p.s.apns == nil:
		p.answer(ctx, msg, nil, nil, "push is not configured on this relay")
	case !p.s.apns.allow(p.daemon.userID, time.Now()):
		p.answer(ctx, msg, nil, nil, "push rate limit exceeded")
	default:
		select {
		case p.queue <- msg:
		default:
			p.answer(ctx, msg, nil, nil, "push queue full, not sent")
		}
	}
}

// send delivers one frame to the devices this daemon's user registered.
// Tokens bound to nobody or to another user are not sent to: they come back
// as unbound_tokens (the daemon keeps them; the app re-registers on launch).
// Tokens APNs reports dead come back as invalid_tokens.
func (p *pushWork) send(ctx context.Context, msg map[string]any) {
	raw, _ := json.Marshal(msg)
	var frame pushFrame
	if err := json.Unmarshal(raw, &frame); err != nil {
		p.answer(ctx, msg, nil, nil, "invalid push frame")
		return
	}
	owned := frame.Devices[:0]
	var unbound []string
	for _, device := range frame.Devices {
		if p.s.pushOwners.owner(normalToken(device.Token)) == p.daemon.userID {
			owned = append(owned, device)
		} else {
			unbound = append(unbound, device.Token)
		}
	}
	frame.Devices = owned
	if len(owned) == 0 {
		p.answer(ctx, msg, nil, unbound, "no device token is registered to this relay key; open the app to register it")
		return
	}
	invalid, err := p.s.apns.send(ctx, frame)
	for _, token := range invalid {
		p.s.pushOwners.unbind(normalToken(token), p.daemon.userID)
	}
	errText := ""
	if err != nil {
		errText = err.Error()
	}
	p.answer(ctx, msg, invalid, unbound, errText)
}

// answer replies under the frame's id; the daemon's inbox records it as the
// push's receipt.
func (p *pushWork) answer(ctx context.Context, msg map[string]any, invalid, unbound []string, errText string) {
	result := map[string]any{"type": proto.RelayPushResult, "id": msg["id"]}
	if len(invalid) > 0 {
		result["invalid_tokens"] = invalid
	}
	if len(unbound) > 0 {
		result["unbound_tokens"] = unbound
	}
	if errText != "" {
		result["error"] = errText
	}
	_ = p.daemon.write(ctx, result)
}

// observePushRegistration follows the app's device registry through the
// tunnel. An accepted registration opens a possession challenge (it never
// binds by itself); a delete unbinds the token if this user holds it.
func (s *Server) observePushRegistration(method, path string, body []byte, status int, user string) {
	token, environment, removed := registration(method, path, body, status)
	if token == "" || user == "" {
		return
	}
	if removed {
		s.pushOwners.unbind(token, user)
		return
	}
	if s.apns == nil || !s.apns.allow(user, time.Now()) {
		return // push is off, or this user is over its push rate
	}
	nonce, ok := s.pushOwners.open(token, user, time.Now())
	if !ok {
		log.Printf("relay APNs: challenge table full, not verifying a token for %s", user)
		return
	}
	// Off the request, so the app's registration answers without waiting on
	// APNs; the rate check above bounds how many of these run.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := s.apns.sendChallenge(ctx, token, environment, nonce); err != nil {
			log.Printf("relay APNs: challenge push failed: %v", err)
		}
	}()
}

// verifyPushDevice completes a possession challenge: the app echoes the nonce
// its device received, under the relay key that registered it.
func (s *Server) verifyPushDevice(w http.ResponseWriter, r *http.Request) {
	key, ok := s.clientKey(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "Invalid API key")
		return
	}
	var req struct {
		Token string `json:"token"`
		Nonce string `json:"nonce"`
	}
	if err := decodeJSON(r, &req); err != nil || req.Nonce == "" {
		writeError(w, http.StatusBadRequest, "token and nonce are required")
		return
	}
	if !s.pushOwners.verify(normalToken(req.Token), req.Nonce, key.UserID, key.hash, time.Now()) {
		writeError(w, http.StatusForbidden, "no matching challenge for this device")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "bound": true})
}

func writeTunnelResponse(w http.ResponseWriter, msg map[string]any) {
	copyHeaders(w.Header(), msg["headers"])
	body, _ := base64.StdEncoding.DecodeString(stringValue(msg["body"]))
	w.WriteHeader(intValue(msg["status"], http.StatusOK))
	_, _ = w.Write(body)
}

func copyHeaders(dst http.Header, raw any) {
	switch headers := raw.(type) {
	case map[string]any:
		for key, value := range headers {
			if !strings.EqualFold(key, "content-length") {
				dst.Set(key, stringValue(value))
			}
		}
	case map[string]string:
		for key, value := range headers {
			if !strings.EqualFold(key, "content-length") {
				dst.Set(key, value)
			}
		}
	}
}

func decodeJSON(r *http.Request, target any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(target)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, detail string) {
	writeJSON(w, status, map[string]string{"detail": detail})
}

func stringValue(value any) string {
	if value == nil {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return typed
	case fmt.Stringer:
		return typed.String()
	default:
		return fmt.Sprint(value)
	}
}

func intValue(value any, fallback int) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	case json.Number:
		if parsed, err := strconv.Atoi(string(typed)); err == nil {
			return parsed
		}
	}
	return fallback
}

func FindWebOutputDir() string {
	var candidates []string
	if explicit := os.Getenv("REPOWIRE_WEB_OUT"); explicit != "" {
		candidates = append(candidates, explicit)
	}
	if cwd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(cwd, "web", "out"), filepath.Join(cwd, "..", "web", "out"))
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		candidates = append(candidates, filepath.Join(dir, "web", "out"), filepath.Join(dir, "..", "web", "out"))
	}
	for _, candidate := range candidates {
		if stat, err := os.Stat(filepath.Join(candidate, "dashboard.html")); err == nil && !stat.IsDir() {
			return filepath.Clean(candidate)
		}
	}
	return ""
}

// EnableShareStore makes share links durable in the SQLite file at path
// (rfcs/relay-deploys.md). It must run before serving.
func (s *Server) EnableShareStore(path string) error {
	db, err := openShareStore(path)
	if err != nil {
		return fmt.Errorf("share store: %w", err)
	}
	s.tokens.db, s.tokens.keys = db, sqliteKeys{db}
	if err := s.tokens.loadChangedKeys(context.Background()); err != nil {
		_ = db.Close()
		return fmt.Errorf("share store: rotated keys: %w", err)
	}
	return nil
}

func ListenAndServe(ctx context.Context, addr, webOut string) error {
	// Every limit that reads a caller's address (new keys, pairing claims,
	// OAuth registration) and pairing's same-network check read it the same
	// way. A mode that is set but unusable refuses to start: behind a proxy,
	// falling back to socket addresses would put every caller in one bucket.
	proxy, err := clientProxyFromEnv()
	if err != nil {
		return err
	}
	relay := New(webOut)
	defer relay.Close()
	// Shares live with the relay's other durable state: an explicit state file,
	// else the OAuth database the hosted relay already keeps on its volume.
	statePath := os.Getenv("REPOWIRE_RELAY_STATE_DB")
	if statePath == "" {
		statePath = os.Getenv("REPOWIRE_RELAY_OAUTH_DB")
	}
	if statePath != "" {
		if err := relay.EnableShareStore(statePath); err != nil {
			return err
		}
	} else {
		log.Printf("relay: share links are kept in memory and end with this process (set REPOWIRE_RELAY_STATE_DB to keep them)")
	}
	apns, err := apnsFromEnv()
	if err != nil {
		return err
	}
	if apns != nil {
		owners, err := openPushBindings(os.Getenv("REPOWIRE_RELAY_APNS_BINDINGS_DB"))
		if err != nil {
			return fmt.Errorf("open APNs token bindings: %w", err)
		}
		defer owners.close()
		relay.apns, relay.pushOwners = apns, owners
		log.Printf("relay APNs: enabled for topic %s", apns.topic)
	}
	relay.useProxy(proxy)
	if issuer := os.Getenv("REPOWIRE_RELAY_OAUTH_ISSUER"); issuer != "" {
		if err := relay.EnableMCP(issuer, os.Getenv("REPOWIRE_RELAY_OAUTH_DB")); err != nil {
			return err
		}
		relay.oauth.registrationLimit.proxy = proxy
		log.Printf("relay OAuth: registration proxy mode=%s", proxy.mode)
	}
	// Requests run under base, which is cancelled only after the daemons have
	// been handed off: each daemon socket's handler reads under its request
	// context and closes the socket hard when it ends, which would turn the
	// intended 1012 into a bare EOF.
	base, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()
	server := &http.Server{Addr: addr, Handler: relay.Handler(), ReadHeaderTimeout: 10 * time.Second,
		BaseContext: func(net.Listener) context.Context { return base }}
	done := make(chan error, 1)
	go func() { done <- server.ListenAndServe() }()
	select {
	case <-ctx.Done():
		relay.Drain(drainBudget)
		cancelBase() // ends event streams, so Shutdown is not held open
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownBudget)
		defer cancel()
		return server.Shutdown(shutdownCtx)
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
