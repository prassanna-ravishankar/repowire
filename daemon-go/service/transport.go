package service

// transport.go owns WebSocketTransport, the concrete per-connection socket
// registry that the router and delivery services send frames through. It
// implements peer.Transport (the registry's liveness/sever seam) so the same
// transport instance is both the registry's runtime-evidence source and the
// socket the hub package's /ws handler serves on.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
)

// ErrNotConnected is returned by Send when the target peer has no live socket.
var ErrNotConnected = errors.New("hub: peer not connected")

// ErrReceiptLost marks a frame that was written and whose delivery_ack nobody
// heard: the peer may have taken it. When its socket ended first, with no
// replacement taking the frame, it is wrapped together with ErrNotConnected,
// so a caller that queues on that still does; one that promises at most one
// dispatch reads it as an unknown outcome, not a refusal. When the caller gave
// up first, or the re-send to a replacement socket failed, it is wrapped with
// that error instead.
var ErrReceiptLost = errors.New("hub: delivery receipt lost with its socket")

// ErrTransportUnavailable means a socket existed but could not accept a write.
// Delivery treats it as unreachable, never as an authorization failure.
var ErrTransportUnavailable = errors.New("hub: transport unavailable")

// deliveryAckTimeout mirrors the Python transport's 0.75s best-effort window.
const deliveryAckTimeout = 750 * time.Millisecond

// pingTimeout mirrors the Python transport's default pong wait.
const pingTimeout = 5 * time.Second

// writeTimeout bounds each WebSocket write. The delivery ack timeout does not
// bound the write (#1362), so a wedged half-open socket needs its own deadline.
// A var so a test can wedge a write without waiting the full bound.
var writeTimeout = 10 * time.Second

// ConnectionInfo is the live socket record for one connected peer. SessionID IS
// the peer_id (the daemon-assigned identity), so it is typed proto.PeerID.
type ConnectionInfo struct {
	SessionID   proto.PeerID
	WS          *websocket.Conn
	PaneID      *string
	DisplayName proto.DisplayName
	ConnectedAt time.Time
	// HookVersion is what the connecting ws-hook declared in its connect frame
	// (0 when it declared none).
	HookVersion int
	// HookBuild is the build of the binary the ws-hook runs ("" when it
	// declared none: a hook older than #703).
	HookBuild string

	// AwaitReady marks a socket that is not ready for frames until its
	// owner calls Ready (the hub writes the connected frame first): every
	// frame sent to it waits for that, so none reaches the client ahead of
	// its connected frame. Without it the socket is ready on Connect.
	AwaitReady bool

	// gen orders the connections: a later Connect has a higher one. Set by
	// Connect.
	gen uint64

	// life is the socket's lifetime as the peer's connection: it ends when
	// the socket is replaced, disconnected or closed, and every wait and
	// every write on the socket ends with it (#1365). ready closes once the
	// socket may take frames. Both are set by Connect.
	life      context.Context
	endLife   context.CancelFunc
	ready     chan struct{}
	readyOnce sync.Once
}

// ended closes when the socket stops being the peer's connection.
func (c *ConnectionInfo) ended() <-chan struct{} { return c.life.Done() }

func (c *ConnectionInfo) markReady() {
	c.readyOnce.Do(func() { close(c.ready) })
}

func (c *ConnectionInfo) end() {
	if c.endLife != nil {
		c.endLife()
	}
}

// ackKey indexes an in-flight delivery ack by (peer, delivery id). Both halves
// matter: the same delivery_id can be reused across peers.
type ackKey struct {
	id         proto.PeerID
	deliveryID string
}

// WebSocketTransport owns every live socket and the in-flight pong/delivery-ack
// channels. All maps are guarded by mu. It implements peer.Transport so the
// registry can probe liveness and sever a retired peer's socket.
type WebSocketTransport struct {
	mu    sync.RWMutex
	conns map[proto.PeerID]*ConnectionInfo
	pongs map[proto.PeerID][]pongWaiter // every Ping waiting on the peer
	acks  map[ackKey]chan map[string]any
	// lastGen is the generation of the newest connection of any peer.
	lastGen uint64
}

var _ peer.Transport = (*WebSocketTransport)(nil)

// NewWebSocketTransport returns an empty transport ready to accept connections.
func NewWebSocketTransport() *WebSocketTransport {
	return &WebSocketTransport{
		conns: make(map[proto.PeerID]*ConnectionInfo),
		pongs: make(map[proto.PeerID][]pongWaiter),
		acks:  make(map[ackKey]chan map[string]any),
	}
}

// Connect stores a fresh connection. A connection it replaces ends at once,
// abandoning any write on it, and is closed in the background, so the new
// socket never waits on the old peer's close handshake (#1364) and the old
// peer, if still there, gets its close frame. Until that close completes the
// old socket can still send: what it reports about the peer is ignored
// (hub dispatch), and its pongs answer only its own pings.
func (t *WebSocketTransport) Connect(ctx context.Context, info *ConnectionInfo) {
	if info.life == nil {
		info.life, info.endLife = context.WithCancel(context.Background())
	}
	if info.ready == nil {
		info.ready = make(chan struct{})
		if !info.AwaitReady {
			info.markReady()
		}
	}
	t.mu.Lock()
	t.lastGen++
	info.gen = t.lastGen
	old := t.conns[info.SessionID]
	t.conns[info.SessionID] = info
	t.mu.Unlock()
	if old != nil && old != info {
		old.end()
		if old.WS != nil && old.WS != info.WS {
			go func() { _ = old.WS.Close(websocket.StatusNormalClosure, "superseded by reconnect") }()
		}
	}
}

// Ready marks ws, id's current socket, ready for frames (the connect
// handshake is done). A no-op for any other socket.
func (t *WebSocketTransport) Ready(id proto.PeerID, ws *websocket.Conn) {
	t.mu.RLock()
	info, ok := t.conns[id]
	t.mu.RUnlock()
	if ok && info.WS == ws {
		info.markReady()
	}
}

// Disconnect removes the connection ONLY if the stored socket is the same one
// the caller holds. This is the guard for the old-handler-removing-the-new-
// connection race: a stale ws goroutine tearing down must not evict the fresh
// reconnect that already took its place. Returns true when it actually removed.
func (t *WebSocketTransport) Disconnect(ctx context.Context, id proto.PeerID, ws *websocket.Conn) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	info, ok := t.conns[id]
	if !ok {
		return false
	}
	if info.WS != ws {
		// A newer connection replaced this one; the stale handler must not evict it.
		return false
	}
	delete(t.conns, id)
	info.end()
	return true
}

// Send writes a frame to the peer's socket as JSON.
func (t *WebSocketTransport) Send(ctx context.Context, id proto.PeerID, v any) error {
	_, err := t.send(ctx, id, v)
	return err
}

// send writes v to id's current socket and returns that connection.
func (t *WebSocketTransport) send(ctx context.Context, id proto.PeerID, v any) (*ConnectionInfo, error) {
	raw, err := proto.EncodeFrame(v)
	if err != nil {
		return nil, err
	}
	info := t.current(id)
	if info == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotConnected, id)
	}
	if err := awaitReady(ctx, info); err != nil {
		return info, err
	}
	return info, write(ctx, info, raw)
}

// awaitReady returns once info may take frames: no frame reaches a socket
// ahead of its connected frame. It waits holding no lock, so Connect, Ready
// and the socket's end go on meanwhile; a socket that ends first was never
// this frame's, and the hub bounds the handshake, so the wait ends.
func awaitReady(ctx context.Context, info *ConnectionInfo) error {
	select {
	case <-info.ready:
		return nil
	case <-info.ended():
		return fmt.Errorf("%w: %s: socket closed before its handshake", ErrNotConnected, info.SessionID)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// write sends one encoded frame. Encoding, and with it the refusal of a frame
// too large for any client to read (a *proto.FrameTooLargeError), happens
// before any wait: the peer is fine, so callers must neither mark it
// unreachable nor queue the frame.
//
// A write ends with its socket: one under way when the socket is replaced or
// disconnected is abandoned at once and fails as ErrNotConnected, never as
// ErrTransportUnavailable, since the peer did not refuse it.
func write(ctx context.Context, info *ConnectionInfo, raw []byte) error {
	if info.life.Err() != nil { // ended before the write began: nothing goes on it
		return fmt.Errorf("%w: %s: socket ended before the write", ErrNotConnected, info.SessionID)
	}
	writeCtx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	defer context.AfterFunc(info.life, cancel)()
	if err := info.WS.Write(writeCtx, websocket.MessageText, raw); err != nil {
		if info.life.Err() != nil {
			// Some or all of the frame may have gone out: it may have landed.
			return fmt.Errorf("%w: %w: %s: socket ended mid-write", ErrNotConnected, ErrReceiptLost, info.SessionID)
		}
		return fmt.Errorf("%w: %v", ErrTransportUnavailable, err)
	}
	return nil
}

// writeFor writes raw for a caller that may give up: a write cut short by
// the caller's own ctx says so, rather than blaming a socket that may be fine.
// Some or all of that frame may have gone out (ErrReceiptLost).
func writeFor(ctx context.Context, info *ConnectionInfo, raw []byte) error {
	if ctx.Err() != nil {
		return ctx.Err() // before the write began: nothing goes out
	}
	if err := write(ctx, info, raw); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("%w: %w", ErrReceiptLost, ctx.Err())
		}
		return err
	}
	return nil
}

// WriteOn writes raw to ws, which must still be id's socket, bound to that
// socket's life as every transport write is: a replay addressed to one socket
// never lands on, or waits behind, another.
func (t *WebSocketTransport) WriteOn(ctx context.Context, id proto.PeerID, ws *websocket.Conn, raw []byte) error {
	info := t.current(id)
	if info == nil || info.WS != ws {
		return fmt.Errorf("%w: %s: not its current socket", ErrNotConnected, id)
	}
	return write(ctx, info, raw)
}

// CurrentConn is id's live socket, or nil.
func (t *WebSocketTransport) CurrentConn(id proto.PeerID) *websocket.Conn {
	if info := t.current(id); info != nil {
		return info.WS
	}
	return nil
}

func (t *WebSocketTransport) current(id proto.PeerID) *ConnectionInfo {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.conns[id]
}

// atMostOnceKey marks a context whose sends are at most once.
type atMostOnceKey struct{}

// AtMostOnce marks ctx's sends as at most once, as a cross-machine send
// promises (#1369): a frame any write of which went through is never sent
// again, on a replacement socket or otherwise. If its socket ends before the
// ack, the send fails with ErrReceiptLost (uncertain) instead. A frame that
// never left (its socket ended before the write began) still moves to the
// replacement, which cannot deliver it twice.
func AtMostOnce(ctx context.Context) context.Context {
	return context.WithValue(ctx, atMostOnceKey{}, true)
}

func atMostOnce(ctx context.Context) bool {
	once, _ := ctx.Value(atMostOnceKey{}).(bool)
	return once
}

// SendAndWaitDeliveryAck sends a frame carrying a delivery_id and waits up to
// timeout for the matching delivery_ack. Best-effort: a timeout on a socket
// that stays open returns (nil, nil) rather than an error, since older hooks
// never ack. A socket that ends first never acks either (#472): when a newer
// connection replaced it, the frame is sent once more there, under the same
// delivery_id and the same overall timeout, unless ctx is AtMostOnce and the
// frame may have landed; when none did, the wait fails with
// ErrNotConnected, so the caller queues or fails the delivery instead of
// reporting it delivered. A frame without a string delivery_id is sent as a
// plain Send (no ack channel registered).
func (t *WebSocketTransport) SendAndWaitDeliveryAck(ctx context.Context, id proto.PeerID, v any, timeout time.Duration) (map[string]any, error) {
	deliveryID, ok := extractDeliveryID(v)
	if !ok || deliveryID == "" {
		return nil, t.Send(ctx, id, v)
	}
	if timeout <= 0 {
		timeout = deliveryAckTimeout
	}

	key := ackKey{id: id, deliveryID: deliveryID}
	ch := make(chan map[string]any, 1)
	t.mu.Lock()
	t.acks[key] = ch
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		delete(t.acks, key)
		t.mu.Unlock()
	}()

	// Encoding comes first, so a size refusal is never decided by timing
	// (#1362). Each send waits for its socket's handshake, writes (bounded by
	// writeTimeout alone), then waits timeout for the ack, the window starting
	// once the write returns. A socket that ends before its ack, during any of
	// these, gets the frame sent once more on the socket that replaced it
	// (#472, #1365); the re-send's handshake waits only as long as the window
	// it cut short had left. (nil, nil) means only that the first handshake or
	// an ack did not come in time; a failed write is reported.
	raw, err := proto.EncodeFrame(v)
	if err != nil {
		return nil, err
	}
	info := t.current(id)
	if info == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotConnected, id)
	}
	handshakeBy := time.Now().Add(timeout)
	resent, written := false, false
	// ended is the error for a frame whose socket ended before its ack and
	// went no further: a lost receipt once any write of it went through.
	ended := func(detail string) error {
		if written {
			return fmt.Errorf("%w: %w: %s: %s", ErrNotConnected, ErrReceiptLost, id, detail)
		}
		return fmt.Errorf("%w: %s: %s", ErrNotConnected, id, detail)
	}
	// gaveUp is the error for a caller whose ctx ended before the ack.
	gaveUp := func() error {
		if written {
			return fmt.Errorf("%w: %w", ErrReceiptLost, ctx.Err())
		}
		return ctx.Err()
	}
	// resend moves the frame to id's replacement socket, once; false when
	// there is none, the frame has already moved, or it may have landed and
	// the send is at most once.
	once := atMostOnce(ctx)
	resend := func(by time.Time) bool {
		next := t.current(id)
		if resent || next == nil || next == info || (once && written) {
			return false
		}
		resent, info, handshakeBy = true, next, by
		return true
	}
	for {
		readyCtx, cancelReady := context.WithDeadline(ctx, handshakeBy)
		err := awaitReady(readyCtx, info)
		cancelReady()
		by := handshakeBy // ended before its handshake: the replacement gets what is left
		if err == nil {
			err = writeFor(ctx, info, raw)
			by = time.Now().Add(timeout) // ended mid-write: no window had started
		}
		if err == nil || errors.Is(err, ErrReceiptLost) { // or cut mid-write: some of it may have gone out
			written = true
		}
		switch {
		case err == nil:
		case ctx.Err() != nil:
			return nil, gaveUp()
		case errors.Is(err, ErrNotConnected): // the socket ended before the frame was (wholly) on it
			if resend(by) {
				continue
			}
			return nil, ended("socket closed before delivery_ack")
		case errors.Is(err, context.DeadlineExceeded): // the handshake did not come in time
			if !resent {
				return nil, nil // no ack in time, as below
			}
			return nil, ended("socket closed before delivery_ack and its replacement was not ready")
		case written: // this write failed, but an earlier socket took the frame
			return nil, fmt.Errorf("%w: %w", ErrReceiptLost, err)
		default:
			return nil, err
		}

		window := time.NewTimer(timeout) // a fresh timer each send: no stale tick, in any timer mode
		windowEnd := time.Now().Add(timeout)
		select {
		case data := <-ch:
			window.Stop()
			return data, nil
		case <-window.C:
			if ctx.Err() != nil { // the caller gave up as the window closed
				return nil, gaveUp()
			}
			return nil, nil
		case <-ctx.Done():
			window.Stop()
			return nil, gaveUp()
		case <-info.ended():
			window.Stop()
			select {
			case data := <-ch: // the ack beat the close
				return data, nil
			default:
			}
			if resend(windowEnd) {
				continue
			}
			return nil, ended("socket closed before delivery_ack")
		}
	}
}

// ConnectionHookBuild reports the build the peer's live socket's ws-hook
// runs ("" when it declared none); false when it has no live socket.
func (t *WebSocketTransport) ConnectionHookBuild(id proto.PeerID) (string, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	info, ok := t.conns[id]
	if !ok {
		return "", false
	}
	return info.HookBuild, true
}

// ConnectionHookVersion reports the hook version the peer's live socket
// connected with.
func (t *WebSocketTransport) ConnectionHookVersion(id proto.PeerID) (int, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	info, ok := t.conns[id]
	if !ok {
		return 0, false
	}
	return info.HookVersion, true
}

// PendingDeliveryAcks counts frames sent to id that still await their
// delivery_ack.
func (t *WebSocketTransport) PendingDeliveryAcks(id proto.PeerID) int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	n := 0
	for key := range t.acks {
		if key.id == id {
			n++
		}
	}
	return n
}

// ExpectDeliveryAck registers for the delivery_ack of a frame written outside
// SendAndWaitDeliveryAck: the queue replay, which writes on the socket's own
// read goroutine and so must not block on an ack only that goroutine can
// receive. Register before the frame is written. wait blocks up to timeout and
// returns the ack, or nil when none came (an older client never acks); cancel
// drops the registration of a frame that was never written. Either releases it.
func (t *WebSocketTransport) ExpectDeliveryAck(id proto.PeerID, deliveryID string) (wait func(ctx context.Context, timeout time.Duration) map[string]any, cancel func()) {
	key := ackKey{id: id, deliveryID: deliveryID}
	ch := make(chan map[string]any, 1)
	t.mu.Lock()
	t.acks[key] = ch
	t.mu.Unlock()
	cancel = func() {
		t.mu.Lock()
		if t.acks[key] == ch {
			delete(t.acks, key)
		}
		t.mu.Unlock()
	}
	wait = func(ctx context.Context, timeout time.Duration) map[string]any {
		defer cancel()
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case data := <-ch:
			return data
		case <-timer.C:
		case <-ctx.Done():
		}
		// A receipt already here wins over the timeout or cancellation that
		// raced it: the runtime accepted, and that must not be lost.
		select {
		case data := <-ch:
			return data
		default:
			return nil
		}
	}
	return wait, cancel
}

// ResolveDeliveryAck hands a delivery_ack frame to whoever is waiting on it.
func (t *WebSocketTransport) ResolveDeliveryAck(id proto.PeerID, deliveryID string, data map[string]any) {
	if deliveryID == "" {
		return
	}
	t.mu.Lock()
	ch, ok := t.acks[ackKey{id: id, deliveryID: deliveryID}]
	if ok {
		delete(t.acks, ackKey{id: id, deliveryID: deliveryID})
	}
	t.mu.Unlock()
	if ok {
		ch <- data
	}
}

// pongWaiter is one Ping waiting for a pong from the socket it pinged.
type pongWaiter struct {
	ch chan map[string]any
	ws *websocket.Conn
}

// Ping sends a ping frame on id's current socket and waits up to timeout for
// that socket's pong. A pong from any other socket of the peer (one a
// reconnect replaced, still closing) does not answer it, and the wait ends
// with its socket.
func (t *WebSocketTransport) Ping(ctx context.Context, id proto.PeerID, timeout time.Duration) (map[string]any, error) {
	if timeout <= 0 {
		timeout = pingTimeout
	}
	w := pongWaiter{ch: make(chan map[string]any, 1)}
	t.mu.Lock()
	info, exists := t.conns[id]
	if !exists {
		t.mu.Unlock()
		return nil, fmt.Errorf("%w: %s", ErrNotConnected, id)
	}
	// Each Ping waits on its own channel: concurrent pings to one peer (the
	// reconcile sweep, a spawn's readiness check) must not take each other's
	// pong.
	w.ws = info.WS
	t.pongs[id] = append(t.pongs[id], w)
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		t.pongs[id] = slices.DeleteFunc(t.pongs[id], func(o pongWaiter) bool { return o.ch == w.ch })
		if len(t.pongs[id]) == 0 {
			delete(t.pongs, id)
		}
		t.mu.Unlock()
	}()

	raw, err := proto.EncodeFrame(map[string]any{"type": string(proto.FramePing)})
	if err != nil {
		return nil, err
	}
	if err := awaitReady(ctx, info); err != nil {
		return nil, err
	}
	if err := write(ctx, info, raw); err != nil {
		return nil, err
	}
	select {
	case data := <-w.ch:
		return data, nil
	case <-info.ended():
		return nil, fmt.Errorf("%w: %s: socket ended before its pong", ErrNotConnected, id)
	case <-time.After(timeout):
		return nil, fmt.Errorf("hub: ping timeout for %s", id)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ResolvePong hands a pong frame from ws to every Ping waiting on that
// socket: a pong answers whichever ping it follows, and proves the same
// liveness to all. A pong may have been produced before a later ping was
// sent, so its payload can be state from just before that ping. Of today's
// callers, the spawn readiness check reads none of it; the reconcile sweep
// reads pane_alive, and acts on a dead pane only after strikes across
// separate sweeps. Pings waiting on another socket of the peer keep waiting.
func (t *WebSocketTransport) ResolvePong(id proto.PeerID, ws *websocket.Conn, data map[string]any) {
	t.mu.Lock()
	var answered []pongWaiter
	t.pongs[id] = slices.DeleteFunc(t.pongs[id], func(w pongWaiter) bool {
		if w.ws == ws {
			answered = append(answered, w)
			return true
		}
		return false
	})
	if len(t.pongs[id]) == 0 {
		delete(t.pongs, id)
	}
	t.mu.Unlock()
	for _, w := range answered {
		w.ch <- data // buffered 1, and removed from the map before the send
	}
}

// ConnectionPaneID returns the pane_id recorded on the live connection, for
// truthful delivery-trace logging. ("", false) when not connected (or no pane).
// Mirrors the Python transport.get_connection_pane_id used in the delivery
// trace log line.
func (t *WebSocketTransport) ConnectionPaneID(id proto.PeerID) (string, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	info, ok := t.conns[id]
	if !ok || info.PaneID == nil {
		return "", false
	}
	return *info.PaneID, true
}

// IsConnected reports whether the peer has a live socket. Used by the registry's
// ghost-eviction pass.
func (t *WebSocketTransport) IsConnected(id proto.PeerID) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	_, ok := t.conns[id]
	return ok
}

// GetAllSessions returns the peer_ids of every connected peer.
func (t *WebSocketTransport) GetAllSessions() []proto.PeerID {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]proto.PeerID, 0, len(t.conns))
	for id := range t.conns {
		out = append(out, id)
	}
	return out
}

// Close severs a peer's socket (peer.Transport). It removes the record under
// lock and closes the underlying connection. Idempotent. Registry removal and
// terminal retirement both use this seam, so the close reason stays generic.
func (t *WebSocketTransport) Close(id proto.PeerID) error {
	t.mu.Lock()
	info, ok := t.conns[id]
	if ok {
		delete(t.conns, id)
	}
	t.mu.Unlock()
	if ok {
		info.end()
	}
	if ok && info.WS != nil {
		return info.WS.Close(websocket.StatusGoingAway, "peer removed by daemon")
	}
	return nil
}

// extractDeliveryID pulls the delivery_id out of an outbound frame regardless of
// whether it's a typed *proto.QueryFrame, a map, or carries no id at all.
func extractDeliveryID(v any) (string, bool) {
	switch f := v.(type) {
	case *proto.QueryFrame:
		if f.DeliveryID != nil {
			return *f.DeliveryID, true
		}
		return "", false
	case proto.QueryFrame:
		if f.DeliveryID != nil {
			return *f.DeliveryID, true
		}
		return "", false
	case map[string]any:
		if id, ok := f["delivery_id"].(string); ok {
			return id, true
		}
		return "", false
	}
	return "", false
}

// ConnectionGeneration returns the generation of id's current connection when
// ws is that connection's socket. Of two connections the later one has the
// higher generation.
func (t *WebSocketTransport) ConnectionGeneration(id proto.PeerID, ws *websocket.Conn) (uint64, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	c := t.conns[id]
	if ws == nil || c == nil || c.WS != ws {
		return 0, false
	}
	return c.gen, true
}

// IsCurrentConnection rejects frames from a replaced socket sharing a peer ID.
func (t *WebSocketTransport) IsCurrentConnection(id proto.PeerID, ws *websocket.Conn) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	c := t.conns[id]
	return ws != nil && c != nil && c.WS == ws
}
