// Package codexbridge connects live Codex App Server threads to the Repowire
// mesh. Codex owns thread execution; this process only translates lifecycle and
// delivery frames between the two local protocols.
package codexbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/hooks"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/tmuxcmd"
)

const (
	defaultCircle      = "default"
	appServerReadLimit = 16 << 20
)

var invalidName = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

type rpcReply struct {
	result json.RawMessage
	err    error
}

type Bridge struct {
	ctx                    context.Context
	version                string
	commandActivity        atomic.Bool
	activityDiagnosticOnce sync.Once
	activityReporter       *activityDiagnosticReporter
	activityDiagnostics    atomic.Pointer[activityConnectionDiagnostics]
	app                    *websocket.Conn
	appWrite               sync.Mutex
	nextID                 atomic.Int64
	rpcMu                  sync.Mutex
	pending                map[int64]chan rpcReply
	threadsMu              sync.Mutex
	threads                map[string]*threadPeer
	// deliveries are the delivery_ids this bridge injected, into any of its
	// threads (#1366). Bridge-wide, not per thread: a thread closed and
	// found again gets a new threadPeer, and a repeat must still be known.
	deliveriesOnce sync.Once
	deliveries     *hooks.DeliveryLedger
	// closed tracks threads whose peer an operator closed (#530); guarded by threadsMu.
	closed map[string]tombstone
	// internal holds the runtime's own helper threads (see meshThread), so
	// their status changes are not read again; guarded by threadsMu. An id is
	// dropped on thread/closed; a helper that is never closed stays, about one
	// id per conversation for the bridge's lifetime, which is accepted.
	internal   map[string]bool
	hintMu     sync.Mutex
	daemonHTTP string
	daemonWS   string
	token      string
	boundary   proto.CircleBoundary
}

// tombstone is a closed thread's state. A closing thread is being torn down
// (marker, interrupt, unsubscribe); a resume seen meanwhile is held until the
// teardown ends. Killed threads stay off the mesh; a killed thread seen going
// active again was resumed, and every discovery path registers it fresh until
// one succeeds.
type tombstone int

const (
	threadClosing tombstone = iota + 1
	threadClosingResumed
	threadKilled
	threadReopening
)

type threadPeer struct {
	bridge     *Bridge
	id         string
	cwd        string
	circle     string
	circleSrc  string
	rexCircle  string // a circle only the rex scan named, until registered
	role       string
	hintedID   string
	hintedPane string
	// hintedServer is the server of hintedPane, as the spawn that placed it
	// recorded it (tmux socket or rex endpoint), so proof can find the place.
	hintedServer string
	birthCert    map[string]any
	renewing     bool
	peerID       string
	displayName  string
	model        string
	// nativeName is the thread's own name in Codex (Thread.name); the daemon
	// makes it the peer's address. publishedName is the last one the daemon
	// acknowledged; publishName drains the gap, latest name wins.
	nativeName    string
	publishedName string
	naming        bool
	branch        string
	gitStatus     map[string]any
	tmux          map[string]any
	activeTurn    string
	busy          bool
	toolCalls     map[string][]map[string]string
	seenItems     map[string]map[string]bool
	completedTurn string
	// provenance is the last classification of this thread (see
	// classifyThread). A denial-based demotion is kept here so that every later
	// register / ConnectFrame carries it; only a fresh thread read that says
	// canAcceptDirectInput=true restores addressability.
	provenance   proto.Provenance
	nickname     string
	threadSource string
	// provVersion counts classification changes; publishedVersion is the last
	// one the daemon acknowledged. They differ while a push is owed, and
	// publish() drains that gap in order, one request at a time.
	provVersion      uint64
	publishedVersion uint64
	publishing       bool
	// pubMu orders every daemon write that carries provenance (registration
	// and /provenance pushes) so a stale snapshot can never land after a newer
	// one. Held across the HTTP request; never while holding mu.
	pubMu         sync.Mutex
	mu            sync.Mutex
	writeMu       sync.Mutex
	controlWrites atomic.Int32
	conn          *websocket.Conn
	commandSender *commandSender
	cancel        context.CancelFunc
}

// Run keeps the bridge attached until the service is stopped. App Server
// connection failures are repaired here so they cannot terminate live TUIs.
func Run(ctx context.Context, version string) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	host := cfg.Daemon.Host
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	address := net.JoinHostPort(host, fmt.Sprint(cfg.Daemon.Port))
	b := &Bridge{
		ctx: ctx, version: version, pending: map[int64]chan rpcReply{},
		threads: map[string]*threadPeer{}, daemonHTTP: "http://" + address,
		daemonWS: "ws://" + address + "/ws", token: cfg.Daemon.AuthToken, boundary: cfg.Daemon.CircleBoundary,
	}

	return b.runAppServer(dialAppServer)
}

// runAppServer attaches to Codex's shared App Server and never starts one:
// Codex owns that server (every TUI auto-starts it, and Codex restarts it
// across upgrades). While none is running the bridge waits, logging once.
func (b *Bridge) runAppServer(connect func(context.Context) (*websocket.Conn, error)) error {
	failures := 0
	waiting := false
	for {
		conn, err := connect(b.ctx)
		if err != nil {
			if !waiting {
				waiting = true
				log.Printf("codex bridge: waiting for Codex's shared App Server at %s: %v", appServerSocket(), err)
			}
			failures++
			if !wait(b.ctx, backoff(failures)) {
				return nil
			}
			continue
		}
		waiting = false
		failures = 0
		err = b.serveApp(conn)
		b.clearApp(conn)
		if b.ctx.Err() != nil {
			return nil
		}
		failures++
		log.Printf("codex bridge: App Server connection closed, reconnecting: %v", err)
		if !wait(b.ctx, backoff(failures)) {
			return nil
		}
	}
}

func (b *Bridge) serveApp(conn *websocket.Conn) error {
	b.appWrite.Lock()
	b.app = conn
	b.appWrite.Unlock()
	readErr := make(chan error, 1)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		readErr <- b.readApp(conn)
	}()
	defer func() {
		_ = conn.CloseNow()
		<-readerDone
	}()
	initCtx, cancel := context.WithTimeout(b.ctx, 10*time.Second)
	defer cancel()
	initResult, initErr := b.call(initCtx, "initialize", map[string]any{
		"clientInfo":   map[string]any{"name": "repowire", "title": "Repowire", "version": b.version},
		"capabilities": map[string]any{"experimentalApi": true},
	})
	if initErr != nil {
		return fmt.Errorf("initialize Codex App Server: %w", initErr)
	}
	var initialized struct {
		UserAgent string `json:"userAgent"`
	}
	_ = json.Unmarshal(initResult, &initialized)
	b.commandActivity.Store(commandProfileSupported(initialized.UserAgent))
	b.initializeActivityDiagnostics(initialized.UserAgent)
	defer b.commandActivity.Store(false)
	if err := b.notify(b.ctx, "initialized", map[string]any{}); err != nil {
		return fmt.Errorf("acknowledge Codex App Server initialization: %w", err)
	}
	if err := b.loadExistingThreads(b.ctx); err != nil {
		log.Printf("codex bridge: loaded-thread reconciliation: %v", err)
	}
	log.Printf("codex bridge connected to App Server at %s", appServerSocket())

	select {
	case <-b.ctx.Done():
		return nil
	case err := <-readErr:
		return err
	}
}

func (b *Bridge) clearApp(conn *websocket.Conn) {
	b.appWrite.Lock()
	defer b.appWrite.Unlock()
	if b.app == conn {
		b.app = nil
	}
}

func appServerSocket() string {
	root := os.Getenv("CODEX_HOME")
	if root == "" {
		home, _ := os.UserHomeDir()
		root = filepath.Join(home, ".codex")
	}
	return filepath.Join(root, "app-server-control", "app-server-control.sock")
}

func dialAppServer(ctx context.Context) (*websocket.Conn, error) {
	dialer := &net.Dialer{Timeout: time.Second}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, "unix", appServerSocket())
	}}
	client := &http.Client{Transport: transport, Timeout: 2 * time.Second}
	conn, _, err := websocket.Dial(ctx, "ws://localhost/", &websocket.DialOptions{HTTPClient: client})
	return conn, err
}

func (b *Bridge) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := b.nextID.Add(1)
	response := make(chan rpcReply, 1)
	b.rpcMu.Lock()
	b.pending[id] = response
	b.rpcMu.Unlock()
	defer func() {
		b.rpcMu.Lock()
		delete(b.pending, id)
		b.rpcMu.Unlock()
	}()
	b.appWrite.Lock()
	if b.app == nil {
		b.appWrite.Unlock()
		return nil, errors.New("Codex App Server is reconnecting")
	}
	err := wsjson.Write(ctx, b.app, map[string]any{"id": id, "method": method, "params": params})
	b.appWrite.Unlock()
	if err != nil {
		return nil, err
	}
	select {
	case reply := <-response:
		return reply.result, reply.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (b *Bridge) notify(ctx context.Context, method string, params any) error {
	b.appWrite.Lock()
	defer b.appWrite.Unlock()
	if b.app == nil {
		return errors.New("Codex App Server is reconnecting")
	}
	return wsjson.Write(ctx, b.app, map[string]any{"method": method, "params": params})
}

func (b *Bridge) readApp(conn *websocket.Conn) error {
	conn.SetReadLimit(appServerReadLimit)
	for {
		var message map[string]any
		if err := wsjson.Read(b.ctx, conn, &message); err != nil {
			b.failPending(err)
			return err
		}
		if id, ok := number(message["id"]); ok && (message["result"] != nil || message["error"] != nil) {
			b.rpcMu.Lock()
			ch := b.pending[id]
			b.rpcMu.Unlock()
			if ch != nil {
				if value := message["error"]; value != nil {
					ch <- rpcReply{err: fmt.Errorf("%v", value)}
				} else {
					raw, _ := json.Marshal(message["result"])
					ch <- rpcReply{result: raw}
				}
			}
			continue
		}
		if method, _ := message["method"].(string); method != "" {
			params, _ := message["params"].(map[string]any)
			b.handleNotification(method, params)
		}
	}
}

func (b *Bridge) failPending(err error) {
	b.rpcMu.Lock()
	defer b.rpcMu.Unlock()
	for _, ch := range b.pending {
		select {
		case ch <- rpcReply{err: err}:
		default:
		}
	}
}

func (b *Bridge) loadExistingThreads(ctx context.Context) error {
	raw, err := b.call(ctx, "thread/loaded/list", map[string]any{})
	if err != nil {
		return err
	}
	var list struct {
		Data []string `json:"data"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return err
	}
	for _, id := range list.Data {
		if err := b.loadThread(ctx, id, false); err != nil {
			log.Printf("codex bridge: read loaded thread %s: %v", id, err)
		}
	}
	return nil
}

func (b *Bridge) loadThread(ctx context.Context, id string, fresh bool) error {
	if id == "" || b.thread(id) != nil || b.isInternal(id) {
		return nil
	}
	threadRaw, err := b.call(ctx, "thread/read", map[string]any{"threadId": id})
	if err != nil {
		return err
	}
	var result map[string]any
	if err := json.Unmarshal(threadRaw, &result); err != nil {
		return err
	}
	thread, ok := result["thread"].(map[string]any)
	if !ok {
		return errors.New("thread/read returned no thread")
	}
	b.addThread(thread, fresh)
	return nil
}

func (b *Bridge) handleNotification(method string, params map[string]any) {
	switch method {
	case "thread/started":
		if thread, ok := params["thread"].(map[string]any); ok {
			b.ensureThread(thread)
		}
	case "thread/status/changed":
		id := stringValue(params, "threadId")
		if p := b.thread(id); p != nil {
			active := statusType(params["status"]) == "active"
			p.setBusy(active)
			if !active {
				go b.captureCompletedTurn(p.id)
			}
		} else if fresh, ok := b.reopenClosed(id, statusType(params["status"]) == "active"); id != "" && ok {
			go func() {
				ctx, cancel := context.WithTimeout(b.ctx, 5*time.Second)
				defer cancel()
				if err := b.loadThread(ctx, id, fresh); err != nil {
					log.Printf("codex bridge: discover resumed thread %s: %v", id, err)
				}
			}()
		}
	case "turn/started":
		if p := b.thread(stringValue(params, "threadId")); p != nil {
			turn, _ := params["turn"].(map[string]any)
			p.setActiveTurn(stringValue(turn, "id"))
			go p.renewCertificate()
		}
	case "turn/completed":
		if p := b.thread(stringValue(params, "threadId")); p != nil {
			turn, _ := params["turn"].(map[string]any)
			b.finishTurn(p, turn)
		}
	case "item/started":
		b.postActivityObservation(params, "started")
	case "item/completed":
		b.postActivityObservation(params, "completed")
		b.postChatItem(params)
	case "thread/closed", "thread/deleted":
		b.closeThread(stringValue(params, "threadId"))
	case "thread/name/updated":
		if p := b.thread(stringValue(params, "threadId")); p != nil {
			p.rename(stringValue(params, "threadName"))
		}
	}
}

// rename records a Codex thread rename in notification order and publishes
// it; the daemon makes the name the peer's address.
func (p *threadPeer) rename(name string) {
	p.mu.Lock()
	if name != "" {
		p.nativeName = name
	}
	p.mu.Unlock()
	p.publishName()
}

// publishName sends the thread's latest name to the daemon, one request at a
// time, until the daemon holds the latest one: renames in quick succession
// land in order, and a rename made while the thread registers is sent once
// registration returns. Before registration the name rides the register body.
func (p *threadPeer) publishName() {
	p.mu.Lock()
	if p.peerID == "" || p.naming || p.nativeName == p.publishedName {
		p.mu.Unlock()
		return
	}
	p.naming = true
	p.mu.Unlock()
	go func() {
		for {
			p.mu.Lock()
			name, peerID := p.nativeName, p.peerID
			if peerID == "" || name == p.publishedName {
				p.naming = false
				p.mu.Unlock()
				return
			}
			p.mu.Unlock()
			ctx, cancel := context.WithTimeout(p.bridge.ctx, 5*time.Second)
			result, err := p.bridge.daemonRequest(ctx, http.MethodPost, "/session/update", map[string]any{"peer_name": peerID, "native_name": name})
			cancel()
			p.mu.Lock()
			if err != nil {
				p.naming = false
				p.mu.Unlock()
				log.Printf("codex bridge: rename %s: %v", p.id, err)
				return
			}
			p.publishedName = name
			if displayName := stringValue(result, "display_name"); displayName != "" {
				p.displayName = displayName
			}
			p.mu.Unlock()
		}
	}()
}

func (b *Bridge) captureCompletedTurn(threadID string) {
	ctx, cancel := context.WithTimeout(b.ctx, 5*time.Second)
	defer cancel()
	// Only a peer is reconciled. The App Server keeps no turns for an
	// ephemeral thread and refuses includeTurns (-32600); its turns arrive
	// only as turn/completed.
	peer := b.thread(threadID)
	if peer == nil {
		return
	}
	peer.mu.Lock()
	ephemeral := peer.provenance.Ephemeral
	peer.mu.Unlock()
	raw, err := b.call(ctx, "thread/read", map[string]any{"threadId": threadID, "includeTurns": !ephemeral})
	if err != nil {
		log.Printf("codex bridge: reconcile completed turn for %s: %v", threadID, err)
		return
	}
	var result map[string]any
	if json.Unmarshal(raw, &result) != nil {
		return
	}
	thread, _ := result["thread"].(map[string]any)
	if p := b.thread(threadID); p != nil && thread != nil {
		p.reclassify(thread)
	}
	turns := mapSlice(thread["turns"])
	for i := len(turns) - 1; i >= 0; i-- {
		if stringValue(turns[i], "status") == "completed" {
			if p := b.thread(threadID); p != nil {
				b.finishTurn(p, turns[i])
			}
			return
		}
	}
}

func (b *Bridge) finishTurn(p *threadPeer, turn map[string]any) {
	turnID := stringValue(turn, "id")
	if turnID == "" {
		return
	}
	p.mu.Lock()
	if p.completedTurn == turnID {
		p.mu.Unlock()
		return
	}
	p.completedTurn = turnID
	p.mu.Unlock()
	for _, item := range mapSlice(turn["items"]) {
		b.postChatItem(map[string]any{"threadId": p.id, "turnId": turnID, "item": item})
	}
	p.completeTurn(turnID)
	p.setActiveTurn("")
}

func (b *Bridge) ensureThread(thread map[string]any) { b.addThread(thread, false) }

// addThread puts a thread on the mesh. fresh skips the cached birth certificate:
// a resumed killed thread rejoins under a new identity, its old one is closed.
func (b *Bridge) addThread(thread map[string]any, fresh bool) {
	id, cwd := stringValue(thread, "id"), stringValue(thread, "cwd")
	if id == "" || cwd == "" {
		return
	}
	if !meshThread(thread) {
		b.threadsMu.Lock()
		first := !b.internal[id]
		if b.internal == nil {
			b.internal = map[string]bool{}
		}
		b.internal[id] = true
		b.threadsMu.Unlock()
		if first {
			log.Printf("codex bridge: not registering %s: threadSource %q is the runtime's own", id, stringValue(thread, "threadSource"))
		}
		return
	}
	b.threadsMu.Lock()
	switch b.tombstoneLocked(id) {
	case threadClosing, threadClosingResumed, threadKilled:
		b.threadsMu.Unlock()
		return
	case threadReopening:
		fresh = true
	}
	if existing := b.threads[id]; existing != nil {
		b.threadsMu.Unlock()
		existing.reclassify(thread)
		return
	}
	var cert, hint map[string]any
	if !fresh {
		cert = cachedBirthCertificate("codex", id)
	}
	// The thread's own pane, when one pane runs codex in its cwd, picks its
	// spawn's hint out of those queued for the path (#1531). The scan sees
	// tmux only: with no hint for that pane, a rex block's spawn may still be
	// this thread's, or the pane's thread may have been started by hand; it
	// cannot tell, so it takes the oldest block's hint, as before.
	tmux := threadTmuxPlacement(cwd, b.boundary)
	if cert == nil && !fresh {
		b.hintMu.Lock()
		hint = hooks.ConsumeSpawnHint(cwd, "codex", proto.Pane{Socket: tmux.socket, ID: tmux.paneID})
		if hint == nil && tmux.paneID != "" {
			hint = hooks.ConsumeFirstSpawnHint(cwd, "codex", proto.IsRexBlock)
		}
		b.hintMu.Unlock()
	}
	// A hint's circle, else the configured one, else the containers' (placeByScan).
	circle, source, placed := defaultCircle, "fallback", false
	if configured := os.Getenv("REPOWIRE_CODEX_CIRCLE"); configured != "" {
		circle, placed = configured, true
	}
	role, hintedID, hintedPane, hintedServer := "agent", "", "", ""
	if hint != nil {
		if value := stringValue(hint, "circle"); value != "" {
			circle, source, placed = value, "spawn_hint", true
		}
		if value := stringValue(hint, "role"); value != "" {
			role = value
		}
		hintedID = stringValue(hint, "peer_id")
		hintedPane, hintedServer = hintedPlace(hint)
	}
	peerCtx, cancel := context.WithCancel(b.ctx)
	gitInfo, _ := thread["gitInfo"].(map[string]any)
	p := &threadPeer{
		bridge: b, id: id, cwd: cwd, circle: circle, circleSrc: source, role: role, hintedID: hintedID, hintedPane: hintedPane, hintedServer: hintedServer, birthCert: cert, cancel: cancel,
		model: stringValue(thread, "model"), nativeName: stringValue(thread, "name"), branch: stringValue(gitInfo, "branch"), gitStatus: repositoryStatus(cwd),
		toolCalls: map[string][]map[string]string{}, seenItems: map[string]map[string]bool{},
	}
	p.tmux = tmux.evidence()
	p.provenance, p.nickname, p.threadSource = classifyThread(thread, nil)
	p.provVersion = 1
	p.busy = statusType(thread["status"]) == "active"
	p.activeTurn = activeTurn(thread)
	b.threads[id] = p
	if fresh {
		// The closed identity's certificate would lead straight back to it.
		delete(b.closed, id)
		if err := hooks.WriteRuntimeIdentity("codex", id, map[string]any{"mesh_closed": false, "birth_certificate": nil}); err != nil {
			log.Printf("codex bridge: clear closed marker for %s: %v", id, err)
		}
	}
	b.threadsMu.Unlock()
	go func() {
		if !placed {
			p.placeByScan(peerCtx, tmux)
		}
		p.runMesh(peerCtx)
	}()
}

func activeTurn(thread map[string]any) string {
	turns, _ := thread["turns"].([]any)
	for i := len(turns) - 1; i >= 0; i-- {
		turn, _ := turns[i].(map[string]any)
		if stringValue(turn, "status") == "inProgress" {
			return stringValue(turn, "id")
		}
	}
	return ""
}

func (b *Bridge) isInternal(id string) bool {
	b.threadsMu.Lock()
	defer b.threadsMu.Unlock()
	return b.internal[id]
}

// meshThread reports whether a thread is a conversation the mesh may
// register as a peer: one a person opened (threadSource "user") or an agent
// spawned ("subagent"). Any other source is the runtime's own machinery (the
// TUI's "thread_title" namer, the desktop app's "system" helpers, and
// whatever a client names at thread/start); registering those minted
// '<name>-2-codex' phantoms (#465, #475). A payload without threadSource,
// from a runtime that predates it, counts as a conversation, so this relies on
// thread/started carrying the field whenever thread/read does.
func meshThread(thread map[string]any) bool {
	switch stringValue(thread, "threadSource") {
	case "", "user", "subagent":
		return true
	}
	return false
}

func (b *Bridge) thread(id string) *threadPeer {
	b.threadsMu.Lock()
	defer b.threadsMu.Unlock()
	return b.threads[id]
}

// reopenClosed reports whether a status change may rediscover thread id. A
// killed thread stays off the mesh until it goes active again, i.e. someone
// resumed it; it then rejoins fresh, since its old peer_id is closed for good.
func (b *Bridge) reopenClosed(id string, active bool) (fresh, ok bool) {
	b.threadsMu.Lock()
	defer b.threadsMu.Unlock()
	switch b.tombstoneLocked(id) {
	case threadClosing:
		if active {
			b.closed[id] = threadClosingResumed // endThread reopens it when done
		}
		return false, false
	case threadClosingResumed:
		return false, false
	case threadKilled:
		if !active {
			return false, false
		}
		b.closed[id] = threadReopening
		return true, true
	case threadReopening:
		return true, true
	}
	return false, true
}

// tombstoneLocked returns id's tombstone, loading the durable marker endThread
// leaves so a restarted bridge keeps a killed thread off the mesh whatever its
// certificate's expiry. Must hold threadsMu.
func (b *Bridge) tombstoneLocked(id string) tombstone {
	if state, ok := b.closed[id]; ok {
		return state
	}
	if closed, _ := hooks.ReadRuntimeIdentity("codex", id)["mesh_closed"].(bool); closed {
		b.markClosedLocked(id, threadKilled)
		return threadKilled
	}
	return 0
}

func (b *Bridge) markClosedLocked(id string, state tombstone) {
	if b.closed == nil {
		b.closed = map[string]tombstone{}
	}
	b.closed[id] = state
}

// endThread stops a thread whose peer an operator closed (kill_peer): the daemon
// refuses its identity with peer_closed. The bridge interrupts its turn,
// unsubscribes, and tombstones it so a reconnect or rediscovery cannot put it
// back on the mesh under a new peer_id (#530).
func (b *Bridge) endThread(p *threadPeer) {
	b.threadsMu.Lock()
	if current := b.threads[p.id]; current != nil && current != p {
		// A resumed registration already owns the thread; only this peer ends.
		b.threadsMu.Unlock()
		p.cancel()
		return
	}
	delete(b.threads, p.id)
	b.markClosedLocked(p.id, threadClosing)
	b.threadsMu.Unlock()
	// Nothing reopens the thread until this teardown is done, so the marker and
	// the unsubscribe cannot land on a resumed registration.
	defer b.finishClosing(p.id)
	if err := hooks.WriteRuntimeIdentity("codex", p.id, map[string]any{"mesh_closed": true}); err != nil {
		log.Printf("codex bridge: persist closed marker for %s: %v", p.id, err)
	}
	p.cancel()
	p.mu.Lock()
	turn := p.activeTurn
	p.mu.Unlock()
	ctx, cancel := context.WithTimeout(b.ctx, 5*time.Second)
	defer cancel()
	if turn != "" {
		if _, err := b.call(ctx, "turn/interrupt", map[string]any{"threadId": p.id, "turnId": turn}); err != nil {
			log.Printf("codex bridge: interrupt closed thread %s: %v", p.id, err)
		}
	}
	if _, err := b.call(ctx, "thread/unsubscribe", map[string]any{"threadId": p.id}); err != nil {
		log.Printf("codex bridge: unsubscribe closed thread %s: %v", p.id, err)
	}
	log.Printf("codex bridge: thread %s was closed on the mesh; ended it and will not re-register it", p.id)
}

// finishClosing ends id's teardown: it stays killed, or, when it was resumed
// meanwhile, it is rediscovered fresh now.
func (b *Bridge) finishClosing(id string) {
	b.threadsMu.Lock()
	resumed := b.closed[id] == threadClosingResumed
	if resumed {
		b.closed[id] = threadReopening
	} else {
		b.closed[id] = threadKilled
	}
	b.threadsMu.Unlock()
	if !resumed {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(b.ctx, 5*time.Second)
		defer cancel()
		if err := b.loadThread(ctx, id, true); err != nil {
			log.Printf("codex bridge: rediscover resumed thread %s: %v", id, err)
		}
	}()
}

func (b *Bridge) closeThread(id string) {
	b.threadsMu.Lock()
	p := b.threads[id]
	delete(b.threads, id)
	delete(b.internal, id)
	b.threadsMu.Unlock()
	if p != nil {
		p.cancel()
	}
}

func (p *threadPeer) runMesh(ctx context.Context) {
	failures := 0
	for ctx.Err() == nil {
		conn, err := p.connectMesh(ctx)
		if err != nil && strings.Contains(err.Error(), "peer_closed") {
			p.bridge.endThread(p)
			return
		}
		if err != nil {
			failures++
			log.Printf("codex bridge: connect thread %s: %v", p.id, err)
			if !wait(ctx, backoff(failures)) {
				return
			}
			continue
		}
		failures = 0
		senderCtx, stopSender := context.WithCancel(ctx)
		p.mu.Lock()
		p.conn = conn
		p.mu.Unlock()
		sender := p.startCommandSender(senderCtx, conn)
		p.mu.Lock()
		p.commandSender = sender
		p.mu.Unlock()
		err = p.readMesh(ctx, conn)
		p.mu.Lock()
		if p.conn == conn {
			p.conn = nil
			p.commandSender = nil
		}
		p.mu.Unlock()
		_ = conn.CloseNow()
		// Cancel only after the normal connection has actually closed. Telemetry
		// must never own a shorter timeout that closes the primary control socket.
		stopSender()
		if ctx.Err() == nil {
			log.Printf("codex bridge: mesh connection for %s closed: %v", p.id, err)
			if !wait(ctx, time.Second) {
				return
			}
		}
	}
}

func (p *threadPeer) connectMesh(ctx context.Context) (*websocket.Conn, error) {
	if err := p.register(ctx); err != nil {
		return nil, err
	}
	if err := p.ensureContext(ctx); err != nil {
		log.Printf("codex bridge: inject mesh context for %s: %v", p.id, err)
		p.demoteIfDenied(ctx, err)
	}
	conn, _, err := websocket.Dial(ctx, p.bridge.daemonWS, nil)
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(proto.FrameReadLimit)
	p.mu.Lock()
	peerID, displayName, busy := p.peerID, p.displayName, p.busy
	p.mu.Unlock()
	connect := map[string]any{
		"type": "connect", "display_name": displayName, "circle": p.circle,
		"circle_source": p.circleSrc, "backend": "codex", "path": p.cwd, "role": p.role,
		"peer_id": peerID, "capabilities": []string{"delivery_receipts", "thread_steering"},
	}
	p.mu.Lock()
	pane, server := p.hintedPane, p.hintedServer
	p.mu.Unlock()
	if pane != "" {
		connect["pane_id"] = pane
		if server != "" {
			connect["tmux_socket"] = server
		}
	}
	if p.bridge.token != "" {
		connect["auth_token"] = p.bridge.token
	}
	if err := wsjson.Write(ctx, conn, connect); err != nil {
		_ = conn.CloseNow()
		return nil, err
	}
	var response map[string]any
	if err := wsjson.Read(ctx, conn, &response); err != nil {
		_ = conn.CloseNow()
		return nil, err
	}
	if stringValue(response, "type") != "connected" {
		_ = conn.CloseNow()
		return nil, fmt.Errorf("mesh rejected thread: %v", response)
	}
	p.mu.Lock()
	p.peerID, p.displayName = stringValue(response, "session_id"), stringValue(response, "display_name")
	p.mu.Unlock()
	// Every (re)connect reports the thread's turn, so a daemon that restarted
	// mid-turn learns the turn is in flight and reminds at its end (#1019).
	if err := wsjson.Write(ctx, conn, turnReport(busy)); err != nil {
		_ = conn.CloseNow()
		return nil, err
	}
	log.Printf("codex bridge: registered %s as %s", p.id, p.displayName)
	return conn, nil
}

func (p *threadPeer) register(ctx context.Context) error {
	if err := p.restoreIdentity(ctx); err != nil {
		return err
	}
	// Registration is a provenance write: take the publication lock so it is
	// ordered with /provenance pushes, then drain anything that changed while
	// the thread had no peer_id yet.
	p.pubMu.Lock()
	err := p.registerLocked(ctx)
	p.pubMu.Unlock()
	if err == nil {
		p.publish()
		p.publishName()
	}
	return err
}

func (p *threadPeer) registerLocked(ctx context.Context) error {
	p.mu.Lock()
	claim := p.peerID
	if claim == "" {
		claim = p.hintedID
	}
	p.mu.Unlock()
	// A restart relaunches this thread's TUI in a new pane and leaves a spawn
	// hint addressed to this peer: register from that pane, not the old one.
	if claim != "" {
		p.bridge.hintMu.Lock()
		hint := hooks.ConsumeSpawnHintFor(p.cwd, "codex", claim)
		p.bridge.hintMu.Unlock()
		if pane := stringValue(hint, "pane_id"); pane != "" {
			p.movePane(hint)
			log.Printf("codex bridge: thread %s moves to pane %s (spawn hint for %s)", p.id, pane, claim)
		}
	}
	p.mu.Lock()
	pane, server, tmux, nativeName := p.hintedPane, p.hintedServer, p.tmux, p.nativeName
	rexCircle := p.rexCircle
	provenance, nickname, threadSource, version := p.provenance, p.nickname, p.threadSource, p.provVersion
	p.mu.Unlock()
	metadata := map[string]any{
		"runtime_session_id": p.id, "runtime_source_uri": "codex:" + p.id,
		"transport": "codex-app-server", "capabilities": []string{"delivery_receipts", "thread_steering"},
		"branch": p.branch, "git_status": p.gitStatus,
	}
	if tmux != nil {
		metadata["tmux_evidence"] = tmux
	}
	if nickname != "" {
		metadata["agent_nickname"] = nickname
	}
	if threadSource != "" {
		metadata["codex_thread_source"] = threadSource
	}
	body := map[string]any{
		"name": safeName(filepath.Base(p.cwd)), "path": p.cwd, "circle": p.circle,
		"circle_source": p.circleSrc, "backend": "codex", "role": p.role,
		"metadata": metadata, "provenance": provenance,
	}
	// restoreIdentity may have replaced the scan with a stored circle. Send
	// the candidate once and let the registry compare it under its lock.
	if rexCircle != "" && rexCircle != defaultCircle && pane == "" {
		body["circle"] = rexCircle
		body["replace_default_circle"] = true
	}
	if pane != "" {
		body["pane_id"] = pane
		if server != "" {
			body["tmux_socket"] = server
		}
	}
	if nativeName != "" {
		body["native_name"] = nativeName
	}
	if p.model != "" {
		body["model"] = p.model
	}
	if claim != "" {
		body["peer_id"] = claim
	}
	result, err := p.bridge.daemonRequest(ctx, http.MethodPost, "/peers", body)
	if err != nil && pane != "" && strings.Contains(err.Error(), "pane_not_live") {
		// The pane this thread was hinted into is gone (its TUI exited while
		// the thread stayed loaded). Retrying it can never succeed: drop it so
		// the next attempt registers without a pane.
		p.mu.Lock()
		if p.hintedPane == pane {
			p.hintedPane, p.hintedServer = "", ""
		}
		if stringValue(p.tmux, "pane_id") == pane {
			p.tmux = nil
		}
		p.mu.Unlock()
		log.Printf("codex bridge: pane %s for thread %s is gone; registering without a pane", pane, p.id)
	}
	if err != nil {
		// A still-running native thread can outlive lazy soft retirement of its
		// mesh peer. Drop the in-memory claim once so the next retry validates the
		// cached daemon birth certificate and rehydrates the exact identity.
		if claim != "" && strings.Contains(err.Error(), "retired peer_id") {
			p.mu.Lock()
			if p.birthCert != nil && p.peerID == claim {
				p.peerID = ""
			}
			p.mu.Unlock()
		}
		return err
	}
	p.mu.Lock()
	// The registration body carried this version and name, so the daemon
	// holds them.
	if version > p.publishedVersion {
		p.publishedVersion = version
	}
	p.publishedName = nativeName
	p.peerID, p.displayName = stringValue(result, "peer_id"), stringValue(result, "display_name")
	if p.peerID != "" {
		p.rexCircle = ""
	}
	if circle := stringValue(result, "circle"); circle != "" {
		p.circle = circle
	}
	if role := stringValue(result, "role"); role != "" {
		p.role = role
	}
	p.mu.Unlock()
	if p.peerID == "" {
		return errors.New("daemon registration returned no peer_id")
	}
	if cert, ok := result["birth_certificate"].(map[string]any); ok {
		p.mu.Lock()
		p.birthCert = cert
		p.mu.Unlock()
		if err := hooks.WriteRuntimeIdentity("codex", p.id, map[string]any{"birth_certificate": cert}); err != nil {
			return fmt.Errorf("persist runtime identity: %w", err)
		}
	}
	return nil
}

// hintedPlace is the place a spawn hint puts its thread in, and the server
// the bridge registers it on: a rex block's, so destructive proof can find
// the block. A tmux pane registers on no named server, so kill closes the
// thread without stopping the pane (#1497). Neither the hint nor the scan is
// evidence that this thread runs there: the scan finds a codex process in a
// pane of the thread's path, which another thread of that path (one opened
// in an IDE) matches as well, and kill would then stop the spawned TUI. Only
// thread-specific evidence, such as the TUI's pid from the bridge (#1355),
// could name the server.
func hintedPlace(hint map[string]any) (pane, server string) {
	pane = stringValue(hint, "pane_id")
	if proto.IsRexBlock(pane) {
		server = stringValue(hint, "tmux_socket")
	}
	return pane, server
}

func cachedBirthCertificate(backend, sessionID string) map[string]any {
	cert, _ := hooks.ReadRuntimeIdentity(backend, sessionID)["birth_certificate"].(map[string]any)
	if cert == nil || stringValue(cert, "runtime_session_id") != sessionID {
		return nil
	}
	expires, err := time.Parse(time.RFC3339Nano, stringValue(cert, "expires_at"))
	if err != nil || !expires.After(time.Now()) {
		return nil
	}
	return cert
}

// renewCertificate exchanges the thread's birth certificate for a fresh one
// once it is past half its lifetime. A connected thread never re-registers, so
// without this the MCP shim's proof for it expires. It runs at turn start, the
// activity that precedes any tool call, instead of on a timer; the daemon
// renews an already-expired certificate as long as the thread is connected.
func (p *threadPeer) renewCertificate() {
	p.mu.Lock()
	cert := p.birthCert
	if cert == nil || p.renewing || !pastHalfLife(cert, time.Now()) {
		p.mu.Unlock()
		return
	}
	p.renewing = true
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.renewing = false
		p.mu.Unlock()
	}()
	// Ordered with registration, which also replaces the certificate.
	p.pubMu.Lock()
	defer p.pubMu.Unlock()
	p.mu.Lock()
	if p.birthCert["nonce"] != cert["nonce"] {
		p.mu.Unlock()
		return // registration replaced it meanwhile
	}
	p.mu.Unlock()
	ctx, cancel := context.WithTimeout(p.bridge.ctx, 5*time.Second)
	defer cancel()
	result, err := p.bridge.daemonRequest(ctx, http.MethodPost, "/peers/identity/renew", map[string]any{
		"birth_certificate": cert, "backend": "codex", "path": p.cwd,
	})
	fresh, _ := result["birth_certificate"].(map[string]any)
	if err == nil && fresh == nil {
		err = errors.New("daemon returned no birth_certificate")
	}
	if err != nil {
		log.Printf("codex bridge: renew runtime identity for %s: %v", p.id, err)
		return
	}
	// Persist first: the MCP shim reads the cache. On failure keep the old
	// certificate in memory so the next turn retries.
	if err := hooks.WriteRuntimeIdentity("codex", p.id, map[string]any{"birth_certificate": fresh}); err != nil {
		log.Printf("codex bridge: persist renewed runtime identity for %s: %v", p.id, err)
		return
	}
	p.mu.Lock()
	p.birthCert = fresh
	p.mu.Unlock()
}

// pastHalfLife reports whether a certificate is due for renewal; one whose
// timestamps cannot be read is treated as due.
func pastHalfLife(cert map[string]any, now time.Time) bool {
	issued, err := time.Parse(time.RFC3339Nano, stringValue(cert, "issued_at"))
	if err != nil {
		return true
	}
	expires, err := time.Parse(time.RFC3339Nano, stringValue(cert, "expires_at"))
	if err != nil {
		return true
	}
	return !now.Before(issued.Add(expires.Sub(issued) / 2))
}

// restoreIdentity rebinds a restarted bridge from the daemon-minted proof for
// this exact Codex thread before weaker spawn/name hints are considered.
func (p *threadPeer) restoreIdentity(ctx context.Context) error {
	p.mu.Lock()
	if p.peerID != "" || p.birthCert == nil {
		p.mu.Unlock()
		return nil
	}
	cert := p.birthCert
	p.mu.Unlock()
	result, err := p.bridge.daemonRequest(ctx, http.MethodPost, "/peers/identity/validate", map[string]any{
		"birth_certificate": cert, "backend": "codex", "path": p.cwd,
	})
	if err != nil {
		return fmt.Errorf("validate runtime identity: %w", err)
	}
	peer, _ := result["peer"].(map[string]any)
	peerID, displayName := stringValue(peer, "peer_id"), stringValue(peer, "display_name")
	circle, role := stringValue(peer, "circle"), stringValue(peer, "role")
	if peerID == "" || displayName == "" || circle == "" || role == "" {
		return errors.New("runtime identity validation returned an incomplete peer")
	}
	p.mu.Lock()
	p.peerID = peerID
	p.displayName, p.role = displayName, role
	if p.circleSrc == "" || p.circleSrc == "fallback" {
		p.circle = circle
	}
	p.mu.Unlock()
	return nil
}

// acceptsDirectInput is false once the runtime said, or a refusal showed, that
// this thread takes no direct App Server input (a multi-agent v2 sub-agent).
// Injecting into it again only gets the same refusal, on every reconnect.
func (p *threadPeer) acceptsDirectInput() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.provenance.Addressable || p.provenance.AddressableReason != reasonDirectInputDenied
}

// ensureContext injects the mesh context once. A thread that refuses direct
// input is skipped without marking it done, so it gets the context if the
// runtime later reports it accepts input.
func (p *threadPeer) ensureContext(ctx context.Context) error {
	if !p.acceptsDirectInput() {
		return nil
	}
	state := hooks.ReadRuntimeIdentity("codex", p.id)
	if injected, _ := state["mesh_context_injected"].(bool); injected {
		return nil
	}
	p.mu.Lock()
	identity := hooks.FormatIdentity(p.displayName, p.peerID, p.circle)
	p.mu.Unlock()
	if err := p.injectDeveloperContext(ctx, identity); err != nil {
		return err
	}
	return hooks.WriteRuntimeIdentity("codex", p.id, map[string]any{"mesh_context_injected": true})
}

func (p *threadPeer) injectDeveloperContext(ctx context.Context, text string) error {
	item := map[string]any{"type": "message", "role": "developer", "content": []any{map[string]any{"type": "input_text", "text": text}}}
	_, err := p.bridge.call(ctx, "thread/inject_items", map[string]any{"threadId": p.id, "items": []any{item}})
	return err
}

func (p *threadPeer) readMesh(ctx context.Context, conn *websocket.Conn) error {
	for {
		var frame map[string]any
		if err := wsjson.Read(ctx, conn, &frame); err != nil {
			return err
		}
		switch stringValue(frame, "type") {
		case "ping":
			p.writeMesh(ctx, conn, map[string]any{"type": "pong", "ping_id": frame["ping_id"]})
		case "ask", "notify", "broadcast":
			p.inject(ctx, conn, frame)
		}
	}
}

func (p *threadPeer) inject(ctx context.Context, conn *websocket.Conn, frame map[string]any) {
	kind := stringValue(frame, "type")
	cid := stringValue(frame, "correlation_id")
	text := stringValue(frame, "text") + hooks.FormatAttachments(frame["attachments"])
	deliveryID := stringValue(frame, "delivery_id")
	seen, done, err := p.bridge.injected().Begin(ctx, deliveryID)
	switch {
	case err != nil: // gave up waiting on the first copy's injection
		return
	case seen:
		p.deliveryAck(ctx, conn, deliveryID, kind, "accepted", hooks.DuplicateDetail)
		return
	}
	// Each outcome settles the claim before its receipt, which may block on a
	// dying socket; the deferred one is a backstop (a later done(false)
	// never undoes a record).
	defer done(false)
	if text == "" {
		done(false)
		p.deliveryAck(ctx, conn, deliveryID, stringValue(frame, "type"), "failed", "empty delivery")
		return
	}
	p.mu.Lock()
	activeTurn := p.activeTurn
	p.mu.Unlock()
	callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	p.publish() // a real request is the retry point for an owed push
	text = hooks.FormatInboundMessage(firstNonempty(stringValue(frame, "from_peer"), "unknown"), stringValue(frame, "from_role"), stringValue(frame, "to_peer"), proto.InboundType(kind, frame[proto.BriefKey]), cid, stringValue(frame, "message_id"), text) + proto.RecallBlock(stringValue(frame, "recall"))
	input := []any{map[string]any{"type": "text", "text": text}}
	input = append(input, attachmentInputs(frame["attachments"])...)
	if activeTurn != "" {
		_, err = p.bridge.call(callCtx, "turn/steer", map[string]any{"threadId": p.id, "expectedTurnId": activeTurn, "input": input})
		if err != nil {
			_, err = p.bridge.call(callCtx, "turn/start", map[string]any{"threadId": p.id, "input": input})
		}
	} else {
		_, err = p.bridge.call(callCtx, "turn/start", map[string]any{"threadId": p.id, "input": input})
	}
	if err != nil {
		p.demoteIfDenied(ctx, err)
		done(false) // a repeat retries now, not after this receipt
		p.deliveryAck(ctx, conn, deliveryID, kind, "failed", err.Error())
		return
	}
	done(true) // before the receipt, which may block on a dying socket
	p.deliveryAck(ctx, conn, deliveryID, kind, "accepted", "codex thread API")
}

// injected is the thread's delivery ledger (#1366), kept across its mesh
// reconnects.
func (b *Bridge) injected() *hooks.DeliveryLedger {
	b.deliveriesOnce.Do(func() { b.deliveries = hooks.NewDeliveryLedger() })
	return b.deliveries
}

// directInputDenied is the App Server's exact refusal for multi-agent v2
// sub-agent threads. Only this message demotes; generic -32600 errors (for
// example "ephemeral threads do not support includeTurns") do not.
const directInputDenied = "direct app-server input is not allowed for multi-agent v2 sub-agents"

const reasonDirectInputDenied = "subagent_direct_input_denied"

// classifyThread turns a thread/read or thread/started payload into
// provenance. canAcceptDirectInput is the runtime's own verdict and is taken
// as-is (a depth-1 sub-agent can have it true). When the payload omits the
// field, prior (the thread's current classification) keeps its verdict and
// reason, so a denial is only undone by an explicit true; with no prior the
// thread starts addressable. The raw threadSource ("user", "subagent",
// "system") and agentNickname are returned for metadata.
func classifyThread(thread map[string]any, prior *proto.Provenance) (proto.Provenance, string, string) {
	ephemeral, _ := thread["ephemeral"].(bool)
	threadSource := stringValue(thread, "threadSource")
	prov := proto.Provenance{
		Source:          proto.SourceCodexAppServer,
		Initiator:       threadInitiator(threadSource),
		ParentRuntimeID: stringValue(thread, "parentThreadId"),
		Ephemeral:       ephemeral,
		Addressable:     true,
	}
	if accept, ok := thread["canAcceptDirectInput"].(bool); ok {
		prov.Addressable = accept
	} else if prior != nil {
		prov.Addressable, prov.AddressableReason = prior.Addressable, prior.AddressableReason
	}
	if !prov.Addressable && prov.AddressableReason == "" {
		prov.AddressableReason = reasonDirectInputDenied
	}
	return prov, stringValue(thread, "agentNickname"), threadSource
}

// threadInitiator maps Codex threadSource onto the runtime-neutral enum.
func threadInitiator(threadSource string) proto.PeerInitiator {
	switch threadSource {
	case "user":
		return proto.InitiatorUser
	case "subagent":
		return proto.InitiatorAgent
	case "system":
		return proto.InitiatorSystem
	}
	return ""
}

// reclassify applies a fresh thread payload. An explicit runtime verdict
// wins in both directions, which is the only way a denial-based demotion is
// undone; an absent verdict keeps the current one. Any owed push (changed
// now, or failed earlier) is drained afterwards.
func (p *threadPeer) reclassify(thread map[string]any) {
	p.mu.Lock()
	prior := p.provenance
	prov, nickname, threadSource := classifyThread(thread, &prior)
	p.threadSource = threadSource
	if nickname != "" {
		p.nickname = nickname
	}
	p.setProvenanceLocked(prov)
	p.mu.Unlock()
	p.publish()
}

// demoteIfDenied marks the thread non-addressable when err is the exact
// sub-agent denial. It never promotes.
func (p *threadPeer) demoteIfDenied(ctx context.Context, err error) {
	if err == nil || !strings.Contains(err.Error(), directInputDenied) {
		return
	}
	p.mu.Lock()
	prov := p.provenance
	prov.Addressable, prov.AddressableReason = false, reasonDirectInputDenied
	changed := p.setProvenanceLocked(prov)
	peerID := p.peerID
	p.mu.Unlock()
	if changed {
		log.Printf("codex bridge: %s denies direct input; marking peer %s non-addressable", p.id, peerID)
	}
	p.publish()
}

// setProvenanceLocked records a classification and bumps the version when it
// differs. Caller holds p.mu.
func (p *threadPeer) setProvenanceLocked(prov proto.Provenance) bool {
	if prov == p.provenance {
		return false
	}
	p.provenance = prov
	p.provVersion++
	return true
}

// publish drains owed provenance to the daemon: one request in flight at a
// time, newest version last, so an older accepting snapshot can never land
// after a later denial. A failed request leaves the version owed; the next
// reclassify, delivery, or reconnect calls publish again and retries it.
func (p *threadPeer) publish() {
	p.mu.Lock()
	if p.peerID == "" || p.publishing || p.provVersion == p.publishedVersion {
		p.mu.Unlock()
		return
	}
	p.publishing = true
	p.mu.Unlock()
	go func() {
		for {
			p.mu.Lock()
			version, prov, peerID := p.provVersion, p.provenance, p.peerID
			if peerID == "" || version == p.publishedVersion {
				p.publishing = false
				p.mu.Unlock()
				return
			}
			p.mu.Unlock()
			ctx, cancel := context.WithTimeout(p.bridge.ctx, 5*time.Second)
			p.pubMu.Lock()
			_, err := p.bridge.daemonRequest(ctx, http.MethodPost, "/peers/"+peerID+"/provenance", prov)
			p.pubMu.Unlock()
			cancel()
			p.mu.Lock()
			if err != nil {
				p.publishing = false
				p.mu.Unlock()
				log.Printf("codex bridge: update provenance for %s (v%d): %v", p.id, version, err)
				return
			}
			if version > p.publishedVersion {
				p.publishedVersion = version
			}
			p.mu.Unlock()
		}
	}()
}

func attachmentInputs(value any) []any {
	var out []any
	for _, item := range mapSlice(value) {
		contentType, path := stringValue(item, "content_type"), stringValue(item, "path")
		if !strings.HasPrefix(contentType, "image/") {
			continue
		}
		if path, ok := nativeAttachmentPath(path); ok {
			out = append(out, map[string]any{"type": "localImage", "path": path})
		}
	}
	return out
}

func nativeAttachmentPath(path string) (string, bool) {
	home, err := os.UserHomeDir()
	if err != nil || path == "" {
		return "", false
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	base := filepath.Join(home, ".repowire", "attachments")
	rel, err := filepath.Rel(base, abs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	info, err := os.Lstat(abs)
	return abs, err == nil && info.Mode().IsRegular()
}

func (p *threadPeer) deliveryAck(ctx context.Context, conn *websocket.Conn, deliveryID, kind, status, detail string) {
	if deliveryID == "" {
		return
	}
	p.writeMesh(ctx, conn, map[string]any{"type": "delivery_ack", "delivery_id": deliveryID, "message_type": kind, "status": status, "detail": detail})
}

func (p *threadPeer) writeMesh(ctx context.Context, conn *websocket.Conn, value any) {
	p.controlWrites.Add(1)
	p.writeMu.Lock()
	p.controlWrites.Add(-1)
	defer p.writeMu.Unlock()
	if err := wsjson.Write(ctx, conn, value); err != nil {
		log.Printf("codex bridge: write mesh frame for %s: %v", p.id, err)
	}
}

func (p *threadPeer) setBusy(busy bool) {
	p.mu.Lock()
	changed := p.busy != busy
	p.busy = busy
	conn := p.conn
	p.mu.Unlock()
	if conn != nil && changed {
		p.writeMesh(p.bridge.ctx, conn, turnReport(busy))
	}
}

// turnReport is the status frame for a thread mid-turn (busy) or not.
func turnReport(busy bool) map[string]any {
	if busy {
		return map[string]any{"type": "status", "status": "busy", "turn_state": "working"}
	}
	return map[string]any{"type": "status", "status": "online", "turn_state": "idle"}
}

func (p *threadPeer) setActiveTurn(turnID string) {
	p.mu.Lock()
	p.activeTurn = turnID
	p.mu.Unlock()
	p.setBusy(turnID != "")
}

func (b *Bridge) postChatItem(params map[string]any) {
	p := b.thread(stringValue(params, "threadId"))
	item, _ := params["item"].(map[string]any)
	if p == nil || item == nil {
		return
	}
	turnID := stringValue(params, "turnId")
	if itemID := stringValue(item, "id"); itemID != "" {
		p.mu.Lock()
		seen := p.seenItems[turnID]
		if seen == nil {
			seen = map[string]bool{}
			p.seenItems[turnID] = seen
		}
		if seen[itemID] {
			p.mu.Unlock()
			return
		}
		seen[itemID] = true
		p.mu.Unlock()
	}
	role, text := "", ""
	switch stringValue(item, "type") {
	case "userMessage":
		role, text = "user", proto.StripRecall(userText(item["content"]))
	case "agentMessage":
		phase := stringValue(item, "phase")
		if phase == "commentary" {
			return
		}
		role, text = "assistant", stringValue(item, "text")
	default:
		if call := completedToolCall(item); call != nil {
			p.mu.Lock()
			p.toolCalls[turnID] = append(p.toolCalls[turnID], call)
			p.mu.Unlock()
		}
		return
	}
	if strings.TrimSpace(text) == "" {
		return
	}
	p.mu.Lock()
	peerID, displayName := p.peerID, p.displayName
	p.mu.Unlock()
	if peerID == "" {
		return
	}
	body := map[string]any{"peer": displayName, "peer_id": peerID, "role": role, "text": text, "session_id": p.id, "turn_id": turnID}
	p.mu.Lock()
	if role != "user" {
		if calls := p.toolCalls[turnID]; len(calls) > 0 {
			body["tool_calls"] = calls
		}
	}
	p.mu.Unlock()
	postCtx, cancel := context.WithTimeout(b.ctx, 3*time.Second)
	defer cancel()
	if _, err := b.daemonRequest(postCtx, http.MethodPost, "/events/chat", proto.BoundChatPost(body, proto.ChatPostLimit)); err != nil {
		log.Printf("codex bridge: post chat item for %s: %v", p.id, err)
	}
}

func (p *threadPeer) completeTurn(turnID string) {
	p.mu.Lock()
	delete(p.toolCalls, turnID)
	delete(p.seenItems, turnID)
	p.mu.Unlock()
}

func completedToolCall(item map[string]any) map[string]string {
	var name, input string
	switch stringValue(item, "type") {
	case "commandExecution":
		name, input = "exec_command", stringValue(item, "command")
	case "fileChange":
		name, input = "apply_patch", changedPaths(item["changes"])
	case "mcpToolCall":
		name = strings.Trim(strings.Join([]string{stringValue(item, "server"), stringValue(item, "tool")}, "__"), "_")
		input = compactValue(item["arguments"])
	case "dynamicToolCall":
		name, input = stringValue(item, "tool"), compactValue(item["arguments"])
	case "collabAgentToolCall":
		name, input = stringValue(item, "tool"), firstNonempty(stringValue(item, "prompt"), compactValue(item["receiverThreadIds"]))
	case "webSearch":
		name, input = "web_search", stringValue(item, "query")
	case "imageView":
		name, input = "view_image", stringValue(item, "path")
	case "imageGeneration":
		name, input = "image_generation", stringValue(item, "prompt")
	default:
		return nil
	}
	if name == "" {
		return nil
	}
	if len(input) > 120 {
		input = input[:119] + "…"
	}
	return map[string]string{"name": name, "input": input}
}

func changedPaths(value any) string {
	var paths []string
	for _, change := range mapSlice(value) {
		if path := stringValue(change, "path"); path != "" {
			paths = append(paths, path)
		}
	}
	return strings.Join(paths, ", ")
}

func compactValue(value any) string {
	raw, _ := json.Marshal(value)
	if string(raw) == "null" {
		return ""
	}
	return string(raw)
}

func userText(value any) string {
	items, _ := value.([]any)
	var text []string
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if stringValue(item, "type") == "text" && stringValue(item, "text") != "" {
			text = append(text, stringValue(item, "text"))
		}
	}
	return strings.Join(text, "\n")
}

func mapSlice(value any) []map[string]any {
	items, _ := value.([]any)
	out := make([]map[string]any, 0, len(items))
	for _, raw := range items {
		if item, ok := raw.(map[string]any); ok {
			out = append(out, item)
		}
	}
	return out
}

func (b *Bridge) daemonRequest(ctx context.Context, method, path string, body any) (map[string]any, error) {
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, method, b.daemonHTTP+path, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if b.token != "" {
		req.Header.Set("Authorization", "Bearer "+b.token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	payload, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var result map[string]any
	_ = json.Unmarshal(payload, &result)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("daemon returned %s: %s", resp.Status, strings.TrimSpace(string(payload)))
	}
	return result, nil
}

func safeName(value string) string {
	value = strings.Trim(invalidName.ReplaceAllString(value, "-"), "-.")
	if value == "" {
		value = "codex"
	}
	if len(value) > 64 {
		value = value[:64]
	}
	return value
}

type tmuxPlacement struct {
	circle, session, windowID, paneID string
	panePID                           int
	// socket is the server the scan read the pane on (#1497).
	socket string
	// err says why the scan names no circle although codex may run there:
	// two circles match, or tmux did not answer. Nil when nothing matches.
	err error
}

// evidence is the tmux_evidence metadata for a single-pane placement.
func (t tmuxPlacement) evidence() map[string]any {
	if t.paneID == "" {
		return nil
	}
	return map[string]any{"session": t.session, "window_id": t.windowID, "pane_id": t.paneID, "pane_pid": t.panePID}
}

// movePane registers the thread from hint's place, keeping tmux evidence
// only when a scan finds this thread's cwd running codex in that same pane.
func (p *threadPeer) movePane(hint map[string]any) {
	pane, server := hintedPlace(hint)
	evidence := map[string]any(nil)
	if tmux := threadTmuxPlacement(p.cwd, p.bridge.boundary); tmux.paneID == pane {
		evidence = tmux.evidence()
	}
	p.mu.Lock()
	p.hintedPane, p.hintedServer, p.tmux = pane, server, evidence
	p.mu.Unlock()
}

// threadTmuxPlacement is a seam so tests do not read the host tmux server.
var threadTmuxPlacement = func(cwd string, boundary proto.CircleBoundary) tmuxPlacement {
	out, err := tmuxcmd.Command("list-panes", "-a", "-F", "#{pane_current_path}\t#{session_name}\t#{window_id}\t#{pane_id}\t#{pane_pid}\t#{socket_path}").Output()
	if tmuxcmd.NoServer(err) {
		return tmuxPlacement{}
	}
	if err != nil {
		return tmuxPlacement{err: fmt.Errorf("tmux scan: %w", err)}
	}
	processes, err := exec.Command("ps", "-axo", "pid=,ppid=,command=").Output()
	if err != nil {
		return tmuxPlacement{err: fmt.Errorf("tmux scan: ps: %w", err)}
	}
	return parseTmuxPlacement(string(out), string(processes), cwd, boundary)
}

func parseTmuxPlacement(output, processes, cwd string, boundary proto.CircleBoundary) tmuxPlacement {
	var matches []tmuxPlacement
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		// The socket is last and optional: a path may hold a tab only there
		// (tmux prints it as it is), so it is the rest of the line.
		fields := strings.SplitN(line, "\t", 6)
		if len(fields) < 5 {
			continue
		}
		socket := ""
		if len(fields) == 6 {
			socket = proto.CanonicalSocket(fields[5])
		}
		if !sameDir(fields[0], cwd) {
			continue
		}
		root, err := strconv.Atoi(fields[4])
		if err != nil || !processTreeHasCodex(processes, root) {
			continue
		}
		candidate := proto.TmuxCircle(boundary, fields[1], fields[2])
		if candidate == "" {
			continue
		}
		matches = append(matches, tmuxPlacement{circle: candidate, session: fields[1], windowID: fields[2], paneID: fields[3], panePID: root, socket: socket})
	}
	if len(matches) == 0 {
		return tmuxPlacement{}
	}
	for _, match := range matches[1:] {
		if match.circle != matches[0].circle {
			return tmuxPlacement{err: errAmbiguous}
		}
	}
	if len(matches) > 1 {
		return tmuxPlacement{circle: matches[0].circle}
	}
	return matches[0]
}

// sameDir reports whether a and b name one directory; "" names none.
func sameDir(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	absA, _ := filepath.Abs(a)
	absB, _ := filepath.Abs(b)
	return absA == absB
}

func processTreeHasCodex(output string, root int) bool {
	children := map[int][]int{}
	commands := map[int][]string{}
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		pid, pidErr := strconv.Atoi(fields[0])
		parent, parentErr := strconv.Atoi(fields[1])
		if pidErr != nil || parentErr != nil {
			continue
		}
		children[parent] = append(children[parent], pid)
		commands[pid] = fields[2:]
	}
	queue := []int{root}
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		if runsCodex(commands[pid]) {
			return true
		}
		queue = append(queue, children[pid]...)
	}
	return false
}

// runsCodex reports whether a command line runs Codex, either as the native
// binary or as the npm script under node. Other arguments do not count, so an
// editor open on a path that contains "codex" is not a match.
func runsCodex(command []string) bool {
	program, args := programOf(command, 0o111)
	if program == "node" {
		program, _ = programOf(nodeScript(args), 0)
	}
	return codexProgram.MatchString(program)
}

// nodeScript is node's arguments from its script on, nil when it runs none.
func nodeScript(args []string) []string {
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; arg {
		case "-e", "--eval", "-p", "--print", "-pe": // code, not a script
			return nil
		case "-r", "--require", "--import", "--loader", "--experimental-loader",
			"-C", "--conditions", "--env-file", "--env-file-if-exists", "--title":
			i++ // its value is the next word
		default:
			if strings.HasPrefix(arg, "--eval=") || strings.HasPrefix(arg, "--print=") {
				return nil
			}
			if !strings.HasPrefix(arg, "-") {
				return args[i:]
			}
		}
	}
	return nil
}

// programOf splits a command line, as ps prints it, into the lowercase name of
// the file it starts with and the words after it. ps does not quote, so an
// absolute path may go on over several words: it ends where a regular file of
// that name exists, with one of the mode bits in perm if any are given (a
// program is executable, a script need not be). When none does (the program
// was replaced while it runs), it ends where it names Codex, or else at the
// first word.
//
// Some lines stay ambiguous and are misread: a removed or inaccessible
// "/x/vim work/codex", and a node option's value with a space in it.
func programOf(command []string, perm os.FileMode) (string, []string) {
	if len(command) == 0 {
		return "", nil
	}
	// ends[i] is where the candidate of i+1 words ends in text.
	text, ends := command[0], []int{len(command[0])}
	if filepath.IsAbs(text) {
		for _, word := range command[1:] {
			if strings.HasPrefix(word, "-") || filepath.IsAbs(word) || len(text)+1+len(word) > maxProgramPath {
				break
			}
			text += " " + word
			ends = append(ends, len(text))
		}
	}
	name := func(i int) string { return strings.ToLower(filepath.Base(text[:ends[i]])) }
	for i, end := range ends {
		if info, err := os.Stat(text[:end]); err == nil && info.Mode().IsRegular() && (perm == 0 || info.Mode()&perm != 0) {
			return name(i), command[i+1:]
		}
	}
	for i := range ends {
		if codexProgram.MatchString(name(i)) {
			return name(i), command[i+1:]
		}
	}
	return name(0), command[1:]
}

// maxProgramPath is the longest path looked for in a command line: macOS's
// PATH_MAX. What follows the program can be a whole prompt.
const maxProgramPath = 1024

// codexProgram is a name Codex runs under: installed, as its npm script, or
// as a release binary, which is named for its platform.
var codexProgram = regexp.MustCompile(`^codex(\.js|-(aarch64|x86_64)-[a-z0-9_-]+)?$`)

func stringValue(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	value, _ := m[key].(string)
	return value
}

func firstNonempty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func repositoryStatus(cwd string) map[string]any {
	cmd := exec.Command("git", "status", "--porcelain")
	cmd.Dir = cwd
	raw, err := cmd.Output()
	if err != nil {
		return map[string]any{"available": false}
	}
	text := strings.TrimSpace(string(raw))
	changed := 0
	if text != "" {
		changed = len(strings.Split(text, "\n"))
	}
	return map[string]any{"clean": changed == 0, "changed_files": changed}
}

func statusType(value any) string {
	status, _ := value.(map[string]any)
	return stringValue(status, "type")
}

func number(value any) (int64, bool) {
	switch value := value.(type) {
	case float64:
		return int64(value), true
	case int64:
		return value, true
	case json.Number:
		n, err := value.Int64()
		return n, err == nil
	default:
		return 0, false
	}
}

func backoff(failures int) time.Duration {
	if failures > 5 {
		failures = 5
	}
	return time.Duration(1<<failures) * 100 * time.Millisecond
}

func wait(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
