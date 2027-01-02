package hub

import (
	"cmp"
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/uuid"

	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// validNameRe / maxNameLen mirror daemon/routes/_shared.py exactly so circle and
// display_name validation matches the Python daemon byte-for-byte.
var validNameRe = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

const maxNameLen = 64

// flushWriteTimeout bounds each queued-delivery replay write on the connect
// path: a wedged client must not park the connect handshake forever.
const flushWriteTimeout = 10 * time.Second

// connectedWriteTimeout bounds the connected frame's write: frames to a new
// socket wait for it, so a handshake must end one way or the other.
const connectedWriteTimeout = 10 * time.Second

// defaultQueueMax duplicates service/delivery.go's defaultQueueMax (the queued-
// delivery producer's per-peer cap): the connect-path flush lists at most this
// many rows. Not worth an exported seam for one shared magic number.
const defaultQueueMax = 50

func isValidIdentifier(v string) bool {
	return v != "" && len(v) <= maxNameLen && validNameRe.MatchString(v)
}

// HandleWS is the unified /ws endpoint for every agent runtime. It mirrors the
// Python websocket_endpoint: accept, require a connect frame, authenticate,
// validate, register through the registry FSM, then run the read loop until the
// socket drops — at which point the deferred teardown severs the transport and
// cancels any in-flight queries to this peer.
func (h *Hub) HandleWS(w http.ResponseWriter, r *http.Request) {
	h.wsHandlers.Add(1)
	defer h.wsHandlers.Done()
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	// Lazy repair piggy-backs on a real request; never a timer.
	h.reg.LazyRepairAsync(context.Background())

	ctx := r.Context()
	var sessionID proto.PeerID
	var gen uint64 // the generation of this socket, once it is attached
	registered := false

	defer func() {
		// IDENTITY-CHECKED teardown: only remove the socket we own. A pane-backed
		// runtime can outlive its sidecar connection, so lazy repair owns the
		// runtime-evidence check before changing that peer's lifecycle status.
		if registered {
			if removed := h.transport.Disconnect(ctx, sessionID, conn); removed {
				p, _ := h.reg.GetPeer(sessionID)
				if transportOwnsLifecycle(p) {
					// A reconnect since Disconnect keeps the peer online (#1617).
					h.reg.SocketDetached(ctx, sessionID, gen)
				}
				h.syncInboxPresence(sessionID)
			}
		}
		_ = conn.CloseNow()
	}()

	// First frame must be connect.
	_, raw, err := conn.Read(ctx)
	if err != nil {
		return
	}
	ftype, err := proto.ParseEnvelope(raw)
	if err != nil || ftype != proto.FrameConnect {
		_ = wsjson.Write(ctx, conn, proto.ErrorFrame{Type: proto.FrameError, Error: "First message must be connect"})
		_ = conn.Close(4000, "First message must be connect")
		return
	}

	var cf proto.ConnectFrame
	if err := json.Unmarshal(raw, &cf); err != nil {
		_ = wsjson.Write(ctx, conn, proto.ErrorFrame{Type: proto.FrameError, Error: "Malformed connect frame"})
		_ = conn.Close(4000, "Malformed connect")
		return
	}

	// Authentication: constant-time compare when a token is configured.
	if h.authToken != "" {
		if cf.AuthToken == nil || !hmac.Equal([]byte(*cf.AuthToken), []byte(h.authToken)) {
			_ = wsjson.Write(ctx, conn, proto.ErrorFrame{Type: proto.FrameError, Error: "Authentication failed"})
			_ = conn.Close(4001, "Authentication failed")
			log.Printf("ws: connection rejected: invalid or missing auth_token")
			return
		}
	}

	// Validate circle. A pane-backed client's circle is decided by the
	// pane's live evidence (verifiedPaneIdentity), so a stale or unusable one
	// it remembered (a rex label such as "Client Work" from an older hook) is
	// not refused here (#1493).
	circle := cf.Circle
	paneBacked := cf.PaneID != nil && *cf.PaneID != ""
	if paneBacked && !isValidIdentifier(circle) {
		circle = ""
	}
	if circle == "" && !paneBacked {
		_ = wsjson.Write(ctx, conn, proto.ErrorFrame{Type: proto.FrameError, Error: "Circle is required; start in a named tmux session or use a spawn hint"})
		_ = conn.Close(4002, "Missing circle")
		return
	}
	if !paneBacked && !isValidIdentifier(circle) {
		_ = wsjson.Write(ctx, conn, proto.ErrorFrame{Type: proto.FrameError, Error: "Invalid circle format"})
		_ = conn.Close(4002, "Invalid circle")
		return
	}

	// Validate circle_source (None|tmux|spawn_hint|fallback).
	if cf.CircleSource != nil && !validCircleSource(*cf.CircleSource) {
		_ = wsjson.Write(ctx, conn, proto.ErrorFrame{Type: proto.FrameError, Error: "Invalid circle_source"})
		_ = conn.Close(4002, "Invalid circle_source")
		return
	}

	// Validate display_name.
	if !isValidIdentifier(string(cf.DisplayName)) {
		_ = wsjson.Write(ctx, conn, proto.ErrorFrame{Type: proto.FrameError, Error: "Invalid display_name format"})
		_ = conn.Close(4002, "Invalid display_name")
		return
	}

	// Validate backend. mcp-http is a daemon-owned identity, not a ws runtime.
	backend := cf.Backend
	if backend == "" {
		backend = proto.AgentClaudeCode
	}
	if !backend.Valid() {
		_ = wsjson.Write(ctx, conn, proto.ErrorFrame{Type: proto.FrameError, Error: "Invalid backend"})
		_ = conn.Close(4002, "Invalid backend")
		return
	}
	if backend == proto.AgentMCPHTTP || backend == proto.AgentHuman {
		_ = wsjson.Write(ctx, conn, proto.ErrorFrame{Type: proto.FrameError, Error: string(backend) + " is not a WebSocket backend"})
		_ = conn.Close(4002, "Invalid backend")
		return
	}

	// Validate role.
	requestedRole := cf.Role
	role := requestedRole
	if role == "" {
		role = proto.RoleAgent
	}
	if !role.Valid() {
		_ = wsjson.Write(ctx, conn, proto.ErrorFrame{Type: proto.FrameError, Error: "Invalid role"})
		_ = conn.Close(4002, "Invalid role")
		return
	}

	path := cf.Path
	if path != nil && *path != "" {
		normalized, err := filepath.Abs(*path)
		if err != nil {
			_ = wsjson.Write(ctx, conn, proto.ErrorFrame{Type: proto.FrameError, Error: "Invalid path"})
			_ = conn.Close(4003, "Invalid path")
			return
		}
		normalized = filepath.Clean(normalized)
		if normalized == string(os.PathSeparator) {
			_ = wsjson.Write(ctx, conn, proto.ErrorFrame{Type: proto.FrameError, Error: "Invalid path: root directory not allowed"})
			_ = conn.Close(4003, "Invalid path")
			log.Printf("ws: registration rejected: invalid path %s", *path)
			return
		}
		path = &normalized
	}
	circleSource := derefString(cf.CircleSource)
	var verdict paneVerdict
	claim := service.RuntimeClaim{Session: derefString(cf.RuntimeSession), AgentPID: derefInt(cf.AgentPID)}
	if cf.PaneID != nil && *cf.PaneID != "" {
		// The hook names its agent's runtime session (absent from hooks
		// before #1550): a resumed agent's record can be judged on either
		// path, whichever registers first.
		v := h.verifiedPaneIdentity(proto.PaneOf(derefString(cf.TmuxSocket), *cf.PaneID), backend, derefString(path), circle, requestedRole, claim)
		if v.status != http.StatusOK {
			// A pane on another tmux server stays refused however often the
			// client retries: final, so it stops and says so (#1399).
			frame := proto.ErrorFrame{Type: proto.FrameError, Error: v.detail}
			if v.code == codeForeignTmuxServer {
				frame.Code, frame.Final = v.code, true
			}
			_ = wsjson.Write(ctx, conn, frame)
			_ = conn.Close(4003, "Unverified pane identity")
			return
		}
		circle, role, verdict = v.circle, v.role, v
		if v.locator != "" {
			cf.TmuxSession = &v.locator
		}
		circleSource = "tmux"
		if h.spawn.boundary == proto.CircleBoundaryWindow {
			circleSource = "tmux_window"
		}
	} else if h.spawn != nil && !proto.IsMobileBridge(cf.DisplayName, path, role) {
		if cf.PeerID == nil {
			_ = wsjson.Write(ctx, conn, proto.ErrorFrame{Type: proto.FrameError, Error: "Pane-less WebSocket registration requires an existing peer identity"})
			_ = conn.Close(4003, "Unverified pane-less identity")
			return
		}
		mapping, ok := h.reg.GetMapping(*cf.PeerID)
		mappingPath := ""
		if ok && mapping.Path != nil {
			mappingPath = *mapping.Path
		}
		if !ok || mapping.DisplayName != cf.DisplayName || mapping.Backend != backend || mapping.Circle != circle || mapping.Role != role || service.NormPath(mappingPath) != service.NormPath(derefString(path)) {
			_ = wsjson.Write(ctx, conn, proto.ErrorFrame{Type: proto.FrameError, Error: "Pane-less WebSocket identity does not match its durable mapping"})
			_ = conn.Close(4003, "Pane-less identity mismatch")
			return
		}
	}

	machine := h.machineName()
	params := peer.AllocateParams{
		Circle:        circle,
		CircleSource:  circleSource,
		Backend:       backend,
		Model:         cf.Model,
		Path:          path,
		PaneID:        cf.PaneID,
		TmuxSocket:    cf.TmuxSocket,
		TmuxSession:   cf.TmuxSession,
		Machine:       machine,
		Role:          role,
		ClaimedPeerID: cf.PeerID,
		AgentPID:      cf.AgentPID,
		HookVersion:   cf.HookVersion != nil,
		Provenance:    cf.Provenance,
		// Lazy repair (started above) must not demote the peer before its
		// socket is attached below.
		AttachingSocket: true,
	}
	if cf.Provenance != nil && !cf.Provenance.Source.Valid() {
		_ = wsjson.Write(ctx, conn, proto.ErrorFrame{Type: proto.FrameError, Error: "Invalid provenance.source"})
		_ = conn.Close(4002, "Invalid provenance")
		return
	}
	if proto.IsMobileBridge(cf.DisplayName, path, role) {
		params.PreferredDisplayName = &cf.DisplayName
	}
	if len(cf.ModelDetails) > 0 || len(cf.Capabilities) > 0 || cf.HookVersion != nil {
		md := map[string]any{}
		if cf.HookVersion != nil {
			md["hook_version"] = *cf.HookVersion
		}
		if len(cf.Capabilities) > 0 {
			md["capabilities"] = cf.Capabilities
		}
		if len(cf.ModelDetails) > 0 {
			md["model_details"] = cf.ModelDetails
		}
		params.Metadata = md
	}

	params.ClaimedPeerID = paneConfirmedClaim(cf.PaneID, cf.TmuxSocket, cf.AgentPID, cf.PeerID)
	var epoch epochVerdict
	framePane := proto.PaneOf(derefString(cf.TmuxSocket), derefString(cf.PaneID))
	if framePane.ID != "" {
		claimed := proto.PeerID("")
		if params.ClaimedPeerID != nil {
			claimed = *params.ClaimedPeerID
		}
		if epoch = h.epochs.judge(epochConnect{peer: claimed, pane: framePane, epoch: cf.HookEpoch}, h.epochLapse); epoch.refuse {
			h.refuseStaleHook(ctx, conn, framePane, cf.AgentPID, claimed, derefString(cf.HookBuild))
			return
		}
	}
	if cf.PaneID != nil && *cf.PaneID != "" {
		if code := h.paneConnectRefusal(ctx, *cf.PaneID, cf.AgentPID, params.ClaimedPeerID, derefString(cf.HookBuild), slices.Contains(cf.Capabilities, proto.CapThreadSteering)); code != "" {
			h.refusePaneConnect(ctx, conn, code, params.ClaimedPeerID)
			return
		}
	}

	peerID, assignedName, err := h.reg.AllocateAndRegister(ctx, params)
	if err != nil {
		if errors.Is(err, peer.ErrPeerRetired) || errors.Is(err, peer.ErrPeerClosed) {
			// One code for every client (running ws-hooks stop on it); final marks
			// an operator close, which no live agent or certificate can recover.
			_ = wsjson.Write(ctx, conn, proto.ErrorFrame{Type: proto.FrameError, Code: "peer_retired",
				Error: err.Error(), Final: errors.Is(err, peer.ErrPeerClosed)})
			_ = conn.Close(4004, "Peer retired")
			log.Printf("ws: connect rejected (retired peer_id)")
			return
		}
		_ = wsjson.Write(ctx, conn, proto.ErrorFrame{Type: proto.FrameError, Error: "Registration failed"})
		_ = conn.Close(4002, "Registration failed")
		return
	}
	if cf.PaneID != nil && *cf.PaneID != "" {
		h.commitPlace(peerID, proto.PaneOf(derefString(cf.TmuxSocket), *cf.PaneID), verdict, claim, false)
	}
	sessionID = peerID
	registered = true
	if framePane.ID != "" && cf.HookEpoch != nil && (params.ClaimedPeerID == nil || *params.ClaimedPeerID != peerID) {
		// The registry assigned another identity than the one claimed: the
		// epoch goes with the identity this connection holds.
		epoch = h.epochs.judge(epochConnect{peer: peerID, pane: framePane, epoch: cf.HookEpoch}, h.epochLapse)
	}
	if cf.NativeName != nil {
		assignedName, _ = h.reg.ApplyNativeName(ctx, peerID, *cf.NativeName)
	}

	// The registry is the source of truth for pane ownership: it may have rejected
	// the connect-frame pane (sticky orchestrator / unproven live-holder claim) and
	// registered the peer pane-less. Record the pane the registry ACTUALLY assigned,
	// not the raw frame, so delivery tracing / pane_injected stays truthful.
	connPane := cf.PaneID
	if p, ok := h.reg.GetPeer(peerID); ok {
		connPane = p.PaneID
	}

	liveSince := time.Now().UTC() // before Connect: items stored from here on are pushed live
	if h.beforeConnect != nil {
		h.beforeConnect(peerID)
	}
	h.transport.Connect(ctx, &service.ConnectionInfo{
		SessionID:   peerID,
		WS:          conn,
		PaneID:      connPane,
		DisplayName: assignedName,
		ConnectedAt: liveSince,
		HookVersion: derefInt(cf.HookVersion),
		HookBuild:   derefString(cf.HookBuild),
		AwaitReady:  true,
	})
	gen, _ = h.transport.ConnectionGeneration(peerID, conn) // 0 when a newer connect replaced it already
	h.reg.SocketAttached(peerID, gen)                       // registered attaching, so lazy repair could not demote it meanwhile
	if epoch.handover {
		h.endOtherHooksOnPane(peerID, framePane)
	}

	// Every frame to this socket waits for Ready, so the handshake is
	// bounded: a client that does not take its connected frame in time ends
	// the socket (the deferred Disconnect), and the frames waiting with it.
	connectedCtx, cancelConnected := context.WithTimeout(ctx, connectedWriteTimeout)
	err = wsjson.Write(connectedCtx, conn, proto.ConnectedFrame{
		Type:        proto.FrameConnected,
		SessionID:   peerID,
		DisplayName: assignedName,
		HookEpoch:   epoch.current,
	})
	cancelConnected()
	if err != nil {
		return
	}
	h.transport.Ready(peerID, conn)
	log.Printf("ws: connected %s@%s (%s, %s)", assignedName, circle, peerID, backend)
	h.syncInboxPresence(peerID)
	h.catchUpInbox(peerID, liveSince)

	// Flush-on-connect: the moment a polling peer (re)connects, its durable
	// queued-delivery queue is replayed onto its connection. This is the
	// consumer for service/delivery.go's queueNotify producer — a
	// no-live-transport notify is enqueued, and reconnecting drains it here. The
	// seed gate already guards live deliveries (service/delivery.go's
	// gateOnSeedSettled); a peer that just completed the connect handshake is
	// past pending_first_turn registration, so we replay without re-gating.
	// The replay runs on the peer's replay worker, as turn-end replays do, so
	// the read loop below starts at once: a blocked socket never holds back
	// the acks, pongs and status this connection sends (#1095). A write
	// failure stops the replay, and rows not taken survive for the next one.
	//
	// A spawn's opening message held for this peer goes first, live, and the
	// queue replays behind it: a follow-up the spawner sent while the runtime
	// sat at a first-run prompt must not become its first prompt. The live send
	// waits for its delivery ack, which only the read loop below receives, so
	// it runs beside it. Nothing the read loop handles assumes the replay has
	// run; coder/websocket allows the concurrent writes.
	if h.seedHeldFor(peerID) {
		h.bg.start(func(context.Context) {
			h.seedConnected(h.seedContext(), peerID)
			h.requestReplay(peerID)
		})
	} else {
		h.requestReplay(peerID)
	}

	admission := h.commandAdmissionFor(ctx, sessionID)
	// Read loop: dispatch frames by type until the socket drops.
	for {
		_, raw, err := conn.Read(ctx)
		if err != nil {
			return
		}
		h.dispatchConnected(ctx, sessionID, conn, raw, admission)
	}
}

// lockQueue serializes the consumers of id's durable queue: the socket
// replay (flushQueuedDeliveries) and the Stop drain (drainReadable).
func (h *Hub) lockQueue(id proto.PeerID) (unlock func()) {
	lock, _ := h.replaying.LoadOrStore(id, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	return lock.(*sync.Mutex).Unlock
}

// reportStatus applies a runtime's status report. When it ends the turn, the
// durable queue (a busy peer's waiting mail) is replayed over the peer's
// socket first, while the peer still reads as busy, so a live send cannot
// overtake older queued mail; once more after the flip catches a row queued
// meanwhile. A hook session's Stop drains the queue before it reports, so
// this finds it empty; a runtime with no turn-end drain (OpenCode, Pi, a
// session without a pane) gets its mail here rather than at its next
// reconnect. The replays run on the peer's replay worker, never on the
// caller (the peer's socket read loop): the first is waited on for at most
// replayWait, so a blocked socket delays the flip by that much and never
// stalls the read loop's acks and pongs (#1010).
func (h *Hub) reportStatus(ctx context.Context, id proto.PeerID, status *proto.PeerStatus, turn *proto.TurnState,
	report func(context.Context, proto.PeerID, *proto.PeerStatus, *proto.TurnState) error) {
	endsTurn := (status == nil || *status == proto.StatusOnline) && (turn == nil || *turn != proto.TurnWorking) &&
		(status != nil || (turn != nil && *turn == proto.TurnIdle))
	if endsTurn {
		wait := time.NewTimer(cmp.Or(h.replayWait, defaultReplayWait))
		select {
		case <-h.requestReplay(id):
		case <-wait.C:
			log.Printf("ws: replay for %s still running after %s; reporting its status anyway", id, cmp.Or(h.replayWait, defaultReplayWait))
		case <-ctx.Done():
		}
		wait.Stop()
	}
	if err := report(ctx, id, status, turn); errors.Is(err, peer.ErrSupersededSocket) {
		return // nothing changed: no turn ended, so nothing to replay for it
	}
	if endsTurn {
		h.requestReplay(id)
	}
}

// defaultReplayWait bounds how long a turn-ending report waits for its
// replay before the peer reads idle (Hub.replayWait overrides it).
const defaultReplayWait = 2 * time.Second

// replayer is one peer's replay worker: at most one replay runs, and the
// requests made meanwhile share the one run after it.
type replayer struct {
	mu      sync.Mutex
	running bool
	next    chan struct{} // closed when the run serving the pending requests ends; nil when none is pending
}

// requestReplay asks id's replay worker for a replay of its queue and
// returns a channel closed once a replay that started after this request
// has finished. Requests made while one runs coalesce into a single run
// after it. The worker exits when nothing is pending: no goroutine idles.
func (h *Hub) requestReplay(id proto.PeerID) <-chan struct{} {
	v, _ := h.replayers.LoadOrStore(id, &replayer{})
	r := v.(*replayer)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.next == nil {
		r.next = make(chan struct{})
	}
	done := r.next
	if !r.running {
		r.running = true
		if !h.bg.start(func(ctx context.Context) { h.runReplays(ctx, r, id) }) {
			// Shutting down: nothing replays, and nobody waits for it.
			r.running, r.next = false, nil
			close(done)
		}
	}
	return done
}

// runReplays serves id's pending replay requests, one run at a time. ctx is
// the hub's background context: CloseBackground cancels it, and a run cut
// short leaves its rows queued for the next start.
func (h *Hub) runReplays(ctx context.Context, r *replayer, id proto.PeerID) {
	for {
		r.mu.Lock()
		done := r.next
		if done == nil {
			r.running = false
			r.mu.Unlock()
			return
		}
		r.next = nil
		r.mu.Unlock()
		h.replayQueue(ctx, id)
		close(done)
	}
}

func (h *Hub) replayQueue(ctx context.Context, id proto.PeerID) {
	if h.reg == nil || h.transport == nil || h.store == nil {
		return
	}
	p, ok := h.reg.GetPeer(id)
	if !ok {
		return
	}
	if conn := h.transport.CurrentConn(id); conn != nil {
		h.flushQueuedDeliveries(ctx, conn, id, p.DisplayName)
	}
}

// queuedSenderRole is "human" for a queued row the human peer sent, so a
// replayed frame keeps the human framing the live frame would have had.
func (h *Hub) queuedSenderRole(fromPeerID *string) string {
	if human, _ := h.inbox.Human(); human != "" && fromPeerID != nil && *fromPeerID == string(human) {
		return string(proto.RoleHuman)
	}
	return ""
}

// syncInboxPresence republishes the human peer's live surfaces when an inbox
// surface connects or drops. Event-driven; there is no presence timer.
func (h *Hub) syncInboxPresence(id proto.PeerID) {
	if h.inbox == nil {
		return
	}
	if p, ok := h.reg.GetPeer(id); ok && proto.IsInboxSurface(p) {
		h.inbox.SyncPresence(context.Background())
	}
}

// catchUpInbox sends a reconnecting inbox surface what it missed. The pushes
// run in the background and need this connection's read loop for receipts.
func (h *Hub) catchUpInbox(id proto.PeerID, liveSince time.Time) {
	if h.inbox == nil {
		return
	}
	if p, ok := h.reg.GetPeer(id); ok {
		h.inbox.CatchUp(p, liveSince)
	}
}

func transportOwnsLifecycle(p *proto.Peer) bool {
	return p == nil || p.PaneID == nil || *p.PaneID == ""
}

// flushQueuedDeliveries replays the durable queued-delivery queue for the freshly
// connected peer onto this connection. notify rows become a notify frame, ask rows
// an ask frame — the same wire shapes router.SendNotification / router.SendAsk put
// on the wire (clients depend on them). The store is the nil-checked *state.Store
// threaded via WithReadDeps; nil → no-op. It LISTS first and deletes each row only
// after its frame is successfully written, so a write failure on a dropping socket
// leaves unsent rows for the next reconnect (no data loss). It never kills the
// connect path.
func (h *Hub) flushQueuedDeliveries(ctx context.Context, conn *websocket.Conn, id proto.PeerID, toName proto.DisplayName) {
	if h.store == nil || h.acpInbox(id) {
		return
	}
	// A row is listed before it is deleted, so no other consumer of this
	// peer's queue (another replay, the Stop drain) may run meanwhile.
	unlock := h.lockQueue(id)
	defer unlock()
	// List, write, then delete; never drain-then-replay, which loses a row
	// whose write fails. A client that reports receipts (delivery_receipts)
	// has its row deleted only once it takes the frame: one it refuses, or
	// never acks, stays for the next replay or its Stop hook, up to
	// state.MaxReplayAttempts, and is then given up as lost (#1009). A
	// client without receipts has its row deleted once the frame is written.
	// Replay is inbound delivery, so it obeys the same gate as a fresh notify.
	// Demotion drops the queue asynchronously; checking the live verdict here
	// makes the replay safe whichever lands first, and drops what it finds.
	if h.replayGate(ctx, id, "ws_replay") {
		return
	}
	// A client that refuses every frame would turn each replayed row into a
	// failed receipt after its row was deleted: the mail would be lost. Its
	// rows wait for its Stop hook, the one way that session takes mail.
	receipts := false
	if p, ok := h.reg.GetPeer(id); ok {
		if service.RefusesFrames(p.Metadata) {
			return
		}
		receipts = h.transport != nil && proto.HasCapability(p.Metadata, proto.CapDeliveryReceipts)
	}
	pending, err := h.store.ListDeliveries(ctx, string(id), defaultQueueMax, time.Time{})
	if err != nil {
		log.Printf("ws: flush-on-connect list for %s failed: %v", id, err)
		return
	}
	for _, d := range pending {
		if receipts {
			if h.heldOn(id, d.DeliveryID, conn) {
				continue // already on this connection, its receipt awaited
			}
			// A settled ask's copy is discarded whatever its attempts: the
			// ask did not go unanswered for want of it.
			if h.dropSettledAskCopy(ctx, id, d) {
				continue
			}
			if state.ReplayAttempts(d) >= state.MaxReplayAttempts {
				h.loseQueued(ctx, id, d, state.ReplayAttempts(d))
				continue
			}
		}
		frame, ok := h.queuedFrame(ctx, id, toName, d)
		if !ok {
			continue
		}
		// The batch is a snapshot; the verdict can change while it is being
		// written. Re-check before every frame and stop on denial (the rest of
		// the batch is dropped by the gate). A frame already in flight stands.
		if h.replayGate(ctx, id, "ws_replay") {
			return
		}
		raw, err := proto.EncodeFrame(frame)
		if err != nil {
			parkQueued(ctx, h.store, h.reg, id, d, err)
			continue // the rows after it still go
		}
		// Register for the frame's receipt before it can arrive.
		var awaitAck func(context.Context, time.Duration) map[string]any
		cancelAck := func() {}
		if h.transport != nil {
			awaitAck, cancelAck = h.transport.ExpectDeliveryAck(id, d.DeliveryID)
		}
		// A row whose receipt will be awaited is held before its frame can
		// arrive, so no other consumer sees it unheld while it is in flight.
		key := heldKey{id, d.DeliveryID}
		if receipts {
			h.holding.Store(key, conn)
		}
		// Every replayed row is held in the queue through its write, and
		// with receipts until its receipt, so the expiry sweep, the cap and
		// a loss leave its exit to this replay's decision (#1470).
		token := "ws-replay-" + uuid.NewString()
		if queued, err := h.store.HoldDelivery(ctx, d.DeliveryID, token, time.Time{}); err != nil || !queued {
			if err != nil {
				log.Printf("ws: %v", err)
			}
			cancelAck()
			h.holding.CompareAndDelete(key, conn)
			continue // gone meanwhile, or not held: not sent
		}
		if h.beforeReplayWrite != nil {
			h.beforeReplayWrite(d)
		}
		writeCtx, cancel := context.WithTimeout(ctx, flushWriteTimeout)
		err = h.transport.WriteOn(writeCtx, id, conn, raw)
		cancel()
		if err != nil {
			cancelAck()
			h.releaseHeld(ctx, key, conn, token)
			log.Printf("ws: flush-on-connect replay to %s stopped after write failure (%s): %v", id, d.DeliveryID, err)
			return // row NOT deleted — a later reconnect retries it
		}
		if receipts {
			// The frame is on the wire, so its attempt counts even when
			// shutdown cancels ctx meanwhile: CloseBackground joins this
			// worker before the store closes.
			countCtx, cancelCount := context.WithTimeout(context.WithoutCancel(ctx), flushWriteTimeout)
			err := h.store.CountReplayAttempt(countCtx, d.DeliveryID)
			cancelCount()
			if err != nil {
				log.Printf("ws: %v", err)
			}
			if !h.bg.start(func(ctx context.Context) { h.settleHeld(ctx, key, conn, token, d, awaitAck) }) {
				cancelAck()
				h.releaseHeld(ctx, key, conn, token) // kept for the next start
			}
			continue
		}
		// Delete only after the frame is on the wire, even when shutdown
		// cancels ctx meanwhile: the frame went, so its row leaves dequeued.
		if !h.finishTaken(ctx, key, conn, token) {
			cancelAck()
			continue
		}
		if awaitAck == nil {
			h.queuedDelivered(ctx, d)
			continue
		}
		// The receipt comes in on the read loop this replay runs on, so it is
		// awaited beside it, never here.
		if !h.bg.start(func(ctx context.Context) { h.settleReplayed(ctx, id, d, awaitAck) }) {
			cancelAck()
		}
	}
}

// defaultHeldAckTimeout bounds the wait for the receipt of a frame whose row
// is kept until it comes: long enough for a slow runtime inbox, so a frame
// being taken is not replayed again.
const defaultHeldAckTimeout = 30 * time.Second

// heldKey names a replayed row awaiting its receipt.
type heldKey struct {
	peer     proto.PeerID
	delivery string
}

// held reports whether a replayed row of id awaits its receipt on any
// connection.
func (h *Hub) held(id proto.PeerID, deliveryID string) bool {
	_, ok := h.holding.Load(heldKey{id, deliveryID})
	return ok
}

// heldOn reports whether the row awaits its receipt on conn. One held on an
// earlier connection is replayed again: that frame died with its socket.
func (h *Hub) heldOn(id proto.PeerID, deliveryID string, conn *websocket.Conn) bool {
	c, ok := h.holding.Load(heldKey{id, deliveryID})
	return ok && c == conn
}

// releaseHeld ends a hold that did not hand its row over: the row is given
// back in the queue, to go again or expire, and is no longer held here.
func (h *Hub) releaseHeld(ctx context.Context, key heldKey, conn *websocket.Conn, token string) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flushWriteTimeout)
	defer cancel()
	if err := h.store.ReleaseClaim(rctx, key.delivery, token); err != nil {
		log.Printf("ws: %v", err)
	}
	h.holding.CompareAndDelete(key, conn)
}

// settleHeld settles a replayed row once its receipt comes, deciding once
// how it leaves the queue. Taken: the row is deleted (dequeued) and the mail
// read. Refused, or no receipt in time: the hold is released and the row
// stays for the next replay or the Stop drain, or expires; a refusal is
// journaled as injection_failed, as a refused live send is.
func (h *Hub) settleHeld(ctx context.Context, key heldKey, conn *websocket.Conn, token string, d state.QueuedDelivery, awaitAck func(context.Context, time.Duration) map[string]any) {
	ack := awaitAck(ctx, cmp.Or(h.replayAckTimeout, defaultHeldAckTimeout))
	if ack == nil || service.ReceiptFailed(ack) {
		defer func() {
			h.releaseHeld(ctx, key, conn, token)
			// The last replay allowed ended untaken: it is given up now, not
			// at a replay that may never come (the peer may stay idle). Not
			// when shutdown cut the wait short (nothing was decided), and
			// a copy whose ask moved or closed is dropped, not lost.
			if ctx.Err() == nil && state.ReplayAttempts(d)+1 >= state.MaxReplayAttempts && !h.held(key.peer, key.delivery) {
				lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flushWriteTimeout)
				defer cancel()
				if !h.dropSettledAskCopy(lctx, key.peer, d) {
					h.loseQueued(lctx, key.peer, d, state.ReplayAttempts(d)+1) // this replay was the last
				}
			}
		}()
	} else {
		defer h.holding.CompareAndDelete(key, conn)
	}
	if ack == nil {
		log.Printf("ws: no receipt for replayed %s %s from %s on that connection; it goes again on the next replay unless taken meanwhile", d.Kind, d.DeliveryID, key.peer)
		return
	}
	// The receipt is kept as the row's delete is, even when shutdown
	// cancels ctx now: a row gone with no receipt would read unconfirmed.
	rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), flushWriteTimeout)
	recordDeliveryOutcome(rctx, h.deliveryTraces, d.TraceID(), string(d.Kind), string(key.peer), derefString(d.FromPeerID), "ws_replay", ack)
	rcancel()
	if service.ReceiptFailed(ack) {
		detail, _ := ack["detail"].(string)
		log.Printf("ws: replayed %s %s refused by %s, left queued for the next replay or its Stop hook: %s", d.Kind, d.DeliveryID, key.peer, detail)
		return
	}
	// Taken: the row leaves dequeued even when shutdown cancels ctx now.
	if h.finishTaken(ctx, key, conn, token) {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flushWriteTimeout)
		defer cancel()
		h.queuedDelivered(wctx, d)
	}
}

// finishTaken deletes a held row its frame was handed over for (dequeued),
// with a context shutdown cannot cancel. A delete that still fails gives the
// row back, so it goes again (delivery is at least once) rather than wait
// out its hold and expire as if never taken. It reports whether the row left.
func (h *Hub) finishTaken(ctx context.Context, key heldKey, conn *websocket.Conn, token string) bool {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flushWriteTimeout)
	defer cancel()
	if _, err := h.store.DeleteDelivery(wctx, key.delivery); err != nil {
		log.Printf("ws: delete taken replay %s for %s failed, it goes again: %v", key.delivery, key.peer, err)
		h.releaseHeld(wctx, key, conn, token)
		return false
	}
	return true
}

// loseQueued gives up a row replayed state.MaxReplayAttempts times and never
// taken: it leaves the queue as lost, is journaled (delivery_lost), and its
// sender learns it: an ask's waiting asker is warned undelivered (the ask
// stays open), and the human's own mail reads lost. A row's own expiry still removes it first when that comes
// sooner, as expired. Only an exit recorded as lost is reported lost: a copy
// of an ask settled meanwhile leaves as dropped (#1470).
func (h *Hub) loseQueued(ctx context.Context, id proto.PeerID, d state.QueuedDelivery, attempts int) {
	outcome, err := h.store.LoseDelivery(ctx, d.DeliveryID, time.Time{})
	if err != nil {
		log.Printf("ws: %v", err)
	}
	// Only a loss is reported; past its TTL the row left as expired, and its
	// asker is warned all the same.
	if outcome == state.QueueLost {
		log.Printf("ws: gave up %s %s for %s after %d replays", d.Kind, d.DeliveryID, id, attempts)
		h.reg.AddEvent(ctx, "delivery_lost", map[string]any{
			"delivery_id": d.DeliveryID, "peer_id": string(id), "kind": string(d.Kind),
			"from_peer_id": d.FromPeerID, "attempts": attempts, "message_id": queuedMessageID(d),
		})
	}
	if d.Kind == state.DeliveryAsk && d.CorrelationID != nil && h.ask != nil && h.ask.asks != nil {
		// The loss is on the ask's trace: its waiting asker is warned now.
		// The row is gone, so this finishes even when the replay is
		// cancelled (shutdown) meanwhile.
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		h.ask.asks.NoteUndelivered(wctx, *d.CorrelationID)
	}
	if outcome != state.QueueLost || h.inbox == nil || h.messages == nil {
		return
	}
	if msg, _ := h.messages.Get(ctx, queuedMessageID(d)); msg != nil && msg.TraceID != "" && h.lookup().IsHuman(msg.FromPeerID) {
		h.inbox.MarkSentLost(ctx, msg.TraceID, "not taken after "+strconv.Itoa(state.MaxReplayAttempts)+" tries")
	}
}

// defaultReplayAckTimeout bounds the wait for a replayed frame's receipt
// (Hub.replayAckTimeout overrides it). Nothing blocks on it; a client that
// never acks has its mail counted read after it.
const defaultReplayAckTimeout = 5 * time.Second

// settleReplayed records a replayed frame's outcome once its receipt comes:
// taken (or no receipt, from a client that never sends one) is read, and a
// refusal stays unread in the peer's inbox, journaled as injection_failed,
// as a refused live send does.
func (h *Hub) settleReplayed(ctx context.Context, id proto.PeerID, d state.QueuedDelivery, awaitAck func(context.Context, time.Duration) map[string]any) {
	ack := awaitAck(ctx, cmp.Or(h.replayAckTimeout, defaultReplayAckTimeout))
	recordDeliveryOutcome(ctx, h.deliveryTraces, d.TraceID(), string(d.Kind), string(id), derefString(d.FromPeerID), "ws_replay", ack)
	if service.ReceiptFailed(ack) {
		detail, _ := ack["detail"].(string)
		log.Printf("ws: replayed %s %s refused by %s, left unread: %s", d.Kind, d.DeliveryID, id, detail)
		return
	}
	h.queuedDelivered(ctx, d)
}

// queuedDelivered records that a queued delivery's body reached its peer
// (replayed on connect, or handed to its Stop hook): its message is read,
// which is the read receipt of the human's mail. A queued nudge is not.
func (h *Hub) queuedDelivered(ctx context.Context, d state.QueuedDelivery) {
	if nudge, _ := d.Metadata[service.QueuedNudgeKey].(bool); nudge {
		return
	}
	h.messages.MarkReadByID(ctx, queuedMessageID(d))
}

// parkQueued parks a queued delivery whose frame cannot be encoded for the
// wire, normally one over proto.FrameReadLimit from before text limits. It is
// logged and journaled (delivery_parked) only when this call parks it, so a
// reconnect never repeats either.
func parkQueued(ctx context.Context, store interface {
	ParkDelivery(ctx context.Context, deliveryID string, size int) (bool, error)
}, events interface {
	AddEvent(ctx context.Context, typ string, payload map[string]any) string
}, id proto.PeerID, d state.QueuedDelivery, cause error) {
	parked, err := store.ParkDelivery(ctx, d.DeliveryID, frameSize(cause))
	if err != nil {
		log.Printf("ws: park undeliverable %s for %s failed: %v", d.DeliveryID, id, err)
		return
	}
	if parked {
		journalParked(ctx, events, id, d, cause)
	}
}

// journalParked logs and journals a row this daemon just parked; callers
// journal only rows their own update parked, so it happens once.
func journalParked(ctx context.Context, events interface {
	AddEvent(ctx context.Context, typ string, payload map[string]any) string
}, id proto.PeerID, d state.QueuedDelivery, cause error) {
	reason := "unreadable frame"
	if cause != nil {
		reason = cause.Error()
	}
	log.Printf("ws: parked queued %s for %s: %s", d.DeliveryID, id, reason)
	events.AddEvent(ctx, "delivery_parked", map[string]any{
		"delivery_id": d.DeliveryID, "peer_id": string(id), "kind": string(d.Kind),
		"from_peer_id": d.FromPeerID, "bytes": frameSize(cause), "reason": reason,
	})
}

// frameSize is the encoded size a FrameTooLargeError reports, or 0.
func frameSize(err error) int {
	var tooBig *proto.FrameTooLargeError
	if errors.As(err, &tooBig) {
		return tooBig.Size
	}
	return 0
}

// replayGate is dropQueuedIfNotAddressable unless a test installed an
// override (to demote deterministically between two replay writes).
func (h *Hub) replayGate(ctx context.Context, id proto.PeerID, via string) bool {
	if h.replayGateOverride != nil {
		return h.replayGateOverride(ctx, id, via)
	}
	return h.dropQueuedIfNotAddressable(ctx, id, via)
}

// dropQueuedIfNotAddressable reports whether id cannot take direct input and,
// if so, deletes its queued deliveries instead of replaying them, recording
// the drop as a peer_not_addressable event (fail loud, never strand).
func (h *Hub) dropQueuedIfNotAddressable(ctx context.Context, id proto.PeerID, via string) bool {
	p, ok := h.reg.GetPeer(id)
	if !ok || proto.RequireAddressable(nil, p) == nil {
		return false
	}
	n, err := h.store.DeleteDeliveriesForPeer(ctx, string(id))
	if err != nil {
		log.Printf("%s: drop queued deliveries for non-addressable %s failed: %v", via, id, err)
	}
	if n > 0 {
		h.reg.AddEvent(ctx, "peer_not_addressable", map[string]any{
			"peer_id": string(p.PeerID), "peer_name": string(p.DisplayName), "reason": p.AddressableReason,
			"deliveries_dropped": n, "via": via,
		})
	}
	return true
}

// dispatch routes one inbound frame to the right handler. Unknown / malformed
// frames are logged, not fatal — a single bad message must not kill the loop.
func (h *Hub) dispatch(ctx context.Context, id proto.PeerID, raw []byte) {
	h.dispatchConnected(ctx, id, nil, raw, nil)
}

func (h *Hub) dispatchConnected(ctx context.Context, id proto.PeerID, conn *websocket.Conn, raw []byte, admission *commandAdmission) {
	ftype, err := proto.ParseEnvelope(raw)
	if err != nil {
		log.Printf("ws: malformed frame from %s: %v", id, err)
		return
	}
	// A socket a reconnect replaced can still be open, and send, while its
	// close runs in the background (#1364): what it reports about the peer
	// is stale. Its delivery_acks and pongs still count; an ack can beat the
	// close. Activity has its own check (ingestCommand).
	if conn != nil && (ftype == proto.FrameStatus || ftype == proto.FrameSurfaceRelease) && !h.transport.IsCurrentConnection(id, conn) {
		log.Printf("ws: %s from %s's superseded socket ignored", ftype, id)
		return
	}
	switch ftype {
	case proto.FrameActivity:
		h.ingestCommand(ctx, id, conn, raw, admission)
	case proto.FrameStatus:
		var f proto.StatusFrame
		if err := json.Unmarshal(raw, &f); err != nil {
			log.Printf("ws: bad status frame from %s: %v", id, err)
			return
		}
		status := normalizeStatus(f.Status)
		var turn *proto.TurnState
		if f.TurnState != nil && validTurnState(*f.TurnState) {
			turn = f.TurnState
		}
		h.reportStatus(ctx, id, &status, turn, func(ctx context.Context, id proto.PeerID, st *proto.PeerStatus, ts *proto.TurnState) error {
			if conn == nil {
				return h.reg.ReportStatus(ctx, id, st, ts)
			}
			// Checked again where it applies: the report may have waited
			// on its replay while a reconnect replaced its socket. A
			// reconnect after this check is the registry's to refuse.
			gen, ok := h.transport.ConnectionGeneration(id, conn)
			err := peer.ErrSupersededSocket
			if ok {
				err = h.reg.ReportSocketStatus(ctx, id, gen, st, ts)
			}
			if errors.Is(err, peer.ErrSupersededSocket) {
				log.Printf("ws: status from %s's superseded socket ignored", id)
			}
			return err
		})

	case proto.FramePong:
		h.transport.ResolvePong(id, conn, decodeMap(raw))

	case proto.FrameDeliveryAck:
		data := decodeMap(raw)
		deliveryID, _ := data["delivery_id"].(string)
		if deliveryID == "" {
			log.Printf("ws: delivery_ack from %s missing delivery_id, dropping", id)
			return
		}
		h.transport.ResolveDeliveryAck(id, deliveryID, data)

	case proto.FrameSurfaceRelease:
		// An inbox surface's quiet window ended by its clock; the inbox
		// checks its own before releasing anything (#476).
		if h.inbox != nil {
			if p, ok := h.reg.GetPeer(id); ok {
				h.inbox.SurfaceRelease(p)
			}
		}

	case proto.FrameError:
		var f proto.ErrorFrame
		_ = json.Unmarshal(raw, &f)
		log.Printf("ws: client %s reported error: %s", id, f.Error)

	default:
		log.Printf("ws: unknown message type from %s: %s", id, ftype)
	}
}

// normalizeStatus mirrors the Python status_map: idle -> online; anything
// unrecognized -> online. busy/offline pass through.
func normalizeStatus(s proto.PeerStatus) proto.PeerStatus {
	switch s {
	case proto.StatusBusy:
		return proto.StatusBusy
	case proto.StatusOffline:
		return proto.StatusOffline
	case proto.StatusOnline, "idle":
		return proto.StatusOnline
	}
	return proto.StatusOnline
}

// validTurnState mirrors the Python turn_state allowlist (the empty "unknown"
// state is never accepted off the wire).
func validTurnState(ts proto.TurnState) bool {
	switch ts {
	case proto.TurnIdle, proto.TurnWorking, proto.TurnAwaitingInput, proto.TurnPendingFirstTurn:
		return true
	}
	return false
}

// decodeMap best-effort decodes a frame to a generic map for pong/delivery_ack,
// which the transport hands back to waiters verbatim.
func decodeMap(raw []byte) map[string]any {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return map[string]any{}
	}
	return m
}

// paneConfirmedClaim is the peer_id a pane-backed connect claims: the identity
// the pane's hook last confirmed for this very agent process when its metadata
// names one, else the frame's claim. A ws-hook started under an older identity
// resends that one on every reconnect; after a daemon restart nothing live
// contradicts it, and the registry's name reclaim then picks whichever mapping
// holds the folder name, so the session came back under an identity it once
// held. The registry's claim checks still apply to the result.
func paneConfirmedClaim(paneID, socket *string, agentPID *int, claim *proto.PeerID) *proto.PeerID {
	if paneID == nil || agentPID == nil {
		return claim
	}
	confirmed, ok := service.PaneConfirmedPeer(proto.PaneOf(derefString(socket), *paneID), *agentPID)
	if !ok || (claim != nil && *claim == confirmed) {
		return claim
	}
	if claim != nil {
		log.Printf("ws: pane %s last confirmed %s for agent pid %d; claiming it instead of %s", *paneID, confirmed, *agentPID, *claim)
	}
	return &confirmed
}

// dropSettledAskCopy discards d when it is a copy of an ask that closed or
// moved away from id while it waited, recording it as dropped (ask_settled)
// rather than raising it as an open ask. It reports whether d was such a copy.
func (h *Hub) dropSettledAskCopy(ctx context.Context, id proto.PeerID, d state.QueuedDelivery) bool {
	if d.Kind != state.DeliveryAsk || d.CorrelationID == nil || h.ask == nil || h.ask.asks == nil {
		return false
	}
	ask, ok := h.ask.asks.Get(*d.CorrelationID)
	if ok && !ask.Closed && ask.ToPeerID == id {
		return false
	}
	if _, err := h.store.DropDelivery(ctx, d.DeliveryID, "ask_settled"); err != nil {
		log.Printf("ws: drop settled ask copy %s for %s failed: %v", d.DeliveryID, id, err)
	}
	return true
}

// queuedFrame is the frame a queued delivery is replayed as: notify rows a
// notify frame, ask rows an ask frame, the same wire shapes
// router.SendNotification / router.SendAsk put on the wire. An ask that
// closed or moved while the peer was away is settled: its row is dropped and
// there is no frame. A row an ACP peer's inbox queued from a live frame is
// sent as that frame (service.QueuedFrame).
func (h *Hub) queuedFrame(ctx context.Context, id proto.PeerID, toName proto.DisplayName, d state.QueuedDelivery) (map[string]any, bool) {
	if h.dropSettledAskCopy(ctx, id, d) {
		return nil, false
	}
	if frame, ok := service.QueuedFrame(d); ok {
		return frame, true
	}
	var frame map[string]any
	switch d.Kind {
	case state.DeliveryNotify:
		frame = map[string]any{
			"type":        string(proto.FrameNotify),
			"delivery_id": d.DeliveryID,
			"from_peer":   d.FromPeerName,
			"to_peer":     string(toName),
			"text":        d.Text,
		}
	case state.DeliveryAsk:
		question := h.queuedQuestion(d)
		// The reply hint the live frame carries (router.SendAsk) and the
		// Stop drain adds, naming the recipient's message.
		text := d.Text
		if hintID := firstNonempty(queuedMessageID(d), derefString(d.CorrelationID)); hintID != "" {
			text += "\n" + proto.AskHint(hintID, question)
		}
		frame = map[string]any{
			"type":        string(proto.FrameAsk),
			"delivery_id": d.DeliveryID,
			"from_peer":   d.FromPeerName,
			"to_peer":     string(toName),
			"text":        text,
		}
		if d.CorrelationID != nil {
			frame["correlation_id"] = *d.CorrelationID
		}
	default:
		return nil, false
	}
	if role := h.queuedSenderRole(d.FromPeerID); role != "" {
		frame["from_role"] = role
	}
	if len(d.Attachments) > 0 {
		frame["attachments"] = d.Attachments
	}
	if mid := queuedMessageID(d); mid != "" {
		frame["message_id"] = mid
	}
	if brief, _ := d.Metadata[proto.BriefKey].(bool); brief {
		frame[proto.BriefKey] = true
	}
	return frame, true
}
