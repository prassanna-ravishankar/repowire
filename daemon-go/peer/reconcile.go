package peer

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

// reconcile.go extends the Registry with the Python-parity lazy_repair passes
// (demote-unsafe-connected, repair-stale-busy, evict-stale, ask TTL eviction)
// and the in-process demote exemption. It also defines the three injected seams
// the passes need: a PaneProbe (runtime evidence for offline peers), an
// AskTracker (asks to evict or close with a peer), and a PeerDelivery (the
// notify path that tells an asker its ask was closed).
//
// ponytail: the tracker is `*service.AskTracker`, but importing it here would
// couple peer to service. We invert the dependency exactly like Store: peer
// DEFINES the AskTracker/PeerDelivery interfaces here, service IMPLEMENTS them,
// main WIRES them. The interface surface
// is the minimal honest subset of the Python AskTracker the reconciler calls —
// upgrade path is to grow it as new passes need more methods, never to import
// hub from peer.

// ---------------------------------------------------------------------------
// Injected seams.
// ---------------------------------------------------------------------------

// PaneProbe reports runtime evidence for an OFFLINE peer: the recorded agent_pid
// is alive OR the tmux pane still exists. It is the binding-evidence half of the
// evict/reap gate (agent_pid liveness is the PID half). Injected like
// Liveness/Transport; the production impl shells out to ps/tmux, tests fake it.
//
// Distinct from Transport.Ping: demoteUnsafeConnectedPeers probes a CONNECTED
// peer's self-report (pong.pane_alive) over the socket, NOT this probe.
type PaneProbe interface {
	// HasRuntimeEvidence reports whether the recorded agent_pid is alive OR the
	// tmux pane still exists for this peer (the offline-peer gate). An error
	// means the pane's server did not answer: nothing is known, and the peer
	// is spared (#1496).
	HasRuntimeEvidence(p *proto.Peer) (bool, error)
}

// AskTracker is the minimal subset of the Python AskTracker the reconciler uses.
// All methods are best-effort and must not panic on a missing/closed ask. The
// Ask is mutated only inside the tracker's own lock.
type AskTracker interface {
	// EvictExpired drops TTL-expired asks.
	EvictExpired() int

	// ForgetPeer drops every ask involving this peer (bounds tracker memory by
	// the live peer set). Returns count dropped.
	ForgetPeer(id proto.PeerID) int

	// CloseInboundForPeer closes every open ask addressed TO this peer with
	// reason (waiters are cancelled with it) and returns what was closed so the
	// registry can tell each asker. Used when a peer stops being addressable.
	CloseInboundForPeer(id proto.PeerID, reason string) []ClosedAsk
}

// ClosedAsk identifies an ask the tracker closed on the registry's behalf.
type ClosedAsk struct {
	CorrelationID string
	FromPeerID    proto.PeerID
}

// DeliveryQueue is the durable one-shot delivery store seam: work queued for a
// peer that can no longer take input is dropped, never stranded.
type DeliveryQueue interface {
	DropDeliveriesForPeer(ctx context.Context, peerID proto.PeerID) (int, error)
}

// PeerDelivery is the notify seam that tells an asker its ask was closed
// because its recipient went away. bypassCircle is always true here (the notice
// is owed to the asker regardless of circle membership).
type PeerDelivery interface {
	Notify(ctx context.Context, from proto.PeerID, to proto.PeerID, text string, bypassCircle bool) error
}

// ---------------------------------------------------------------------------
// New contradiction codes (mirror daemon/diagnostics.py).
// ---------------------------------------------------------------------------

const (
	ContradictionOnlineButNoWS = "ONLINE_BUT_NO_WS"
	ContradictionPaneMissing   = "PANE_MISSING"
	ContradictionAgentPIDDead  = "AGENT_PID_DEAD"

	severityError = "error"
)

// ---------------------------------------------------------------------------
// reconcileState bundles the fields reconcile.go adds to the Registry. It is
// embedded as a value on Registry (set via WithReconciliation) so the existing
// registry.go struct literal stays untouched except for one field.
// ---------------------------------------------------------------------------

// reconcileState is the additional registry state the reconciler owns. Guarded
// by the Registry mutex for the maps it shares; the contradiction set has its
// own lock so emit-once works without holding the big lock.
type reconcileState struct {
	asks      AskTracker
	delivery  PeerDelivery
	queue     DeliveryQueue
	paneProbe PaneProbe

	staleBusyTTL time.Duration
	evictMaxAge  time.Duration

	paneStrikes map[proto.PeerID]int

	// spared records offline peers already reported as spared-with-evidence so
	// the event marks the transition, not every repair pass.
	spared map[proto.PeerID]struct{}

	contraMu      sync.Mutex
	contraEmitted map[contraKey]struct{}
}

type contraKey struct {
	id   proto.PeerID
	code string
}

// WithReconciliation configures the lifecycle-reconciliation seams before the
// registry begins serving requests. All args are nil-safe.
func (r *Registry) WithReconciliation(
	asks AskTracker,
	delivery PeerDelivery,
	paneProbe PaneProbe,
	staleBusyTTL, evictMaxAge time.Duration,
) {
	r.rec.asks = asks
	r.rec.delivery = delivery
	r.rec.paneProbe = paneProbe
	r.rec.staleBusyTTL = staleBusyTTL
	r.rec.evictMaxAge = evictMaxAge
}

// WithDeliveryQueue wires the durable delivery store so demotion can drop
// queued work for a peer that can no longer take input. nil-safe.
func (r *Registry) WithDeliveryQueue(q DeliveryQueue) { r.rec.queue = q }

// ---------------------------------------------------------------------------
// Contradiction helpers (transition-only dedup; parallel diagnostics.py).
// ---------------------------------------------------------------------------

// emitContradictionCode emits a fail-loud peer_contradiction once per
// (peer_id, code) transition. Safe without the registry lock (the contra set has
// its own lock; appendEvent does not touch registry state).
func (r *Registry) emitContradictionCode(ctx context.Context, p *proto.Peer, code, severity, detail string) {
	rec := r.rec
	key := contraKey{id: p.PeerID, code: code}
	rec.contraMu.Lock()
	if _, seen := rec.contraEmitted[key]; seen {
		rec.contraMu.Unlock()
		return
	}
	rec.contraEmitted[key] = struct{}{}
	rec.contraMu.Unlock()
	r.appendEvent(ctx, Event{
		Type:      "peer_contradiction",
		Timestamp: time.Now().UTC(),
		PeerID:    p.PeerID,
		PeerName:  p.DisplayName,
		SessionID: p.PeerID,
		Payload:   map[string]any{"code": code, "severity": severity, "detail": detail},
	})
}

// clearContradiction forgets one contradiction so a recurrence re-emits once.
func (r *Registry) clearContradiction(id proto.PeerID, code string) {
	rec := r.rec
	rec.contraMu.Lock()
	delete(rec.contraEmitted, contraKey{id: id, code: code})
	rec.contraMu.Unlock()
}

// clearAllContradictions drops all contradiction state for a peer (on reap).
func (r *Registry) clearAllContradictions(id proto.PeerID) {
	rec := r.rec
	rec.contraMu.Lock()
	for k := range rec.contraEmitted {
		if k.id == id {
			delete(rec.contraEmitted, k)
		}
	}
	rec.contraMu.Unlock()
}

// ---------------------------------------------------------------------------
// 2. demoteUnsafeConnectedPeers — 3-strike PANE_MISSING terminal demote.
// ---------------------------------------------------------------------------

// demoteUnsafeConnectedPeers pings pane-backed CONNECTED peers and 3-strikes them
// out on contradicted pane death. Three honest "pane gone" verdicts RETIRE the
// identity so the reporting ws-hook cannot reconnect it back to life. Returns the
// number of peers demoted.
func (r *Registry) demoteUnsafeConnectedPeers(ctx context.Context) int {
	rec := r.rec
	if r.transport == nil {
		return 0
	}

	r.mu.RLock()
	var targets []proto.PeerID
	for id, ps := range r.peers {
		if ps.state != StateOnline && ps.state != StateBusy {
			continue
		}
		if ps.peer.PaneID == nil || *ps.peer.PaneID == "" {
			continue
		}
		if ps.peer.Backend == proto.AgentOpenCode {
			continue
		}
		if !r.transport.IsConnected(id) {
			continue
		}
		targets = append(targets, id)
	}
	// GC strike state for peers no longer tracked.
	for id := range rec.paneStrikes {
		if _, ok := r.peers[id]; !ok {
			delete(rec.paneStrikes, id)
		}
	}
	r.mu.RUnlock()

	count := 0
	for _, id := range targets {
		pong, err := r.transport.Ping(ctx, id, time.Second)
		// Ping failure (timeout/error) is inconclusive: no strike, no recovery.
		if err != nil {
			continue
		}
		alive, present := pong["pane_alive"].(bool)
		switch {
		case present && alive:
			// Recovery: clear strike + contradiction so a future PANE_MISSING re-emits.
			delete(rec.paneStrikes, id)
			r.clearContradiction(id, ContradictionPaneMissing)
			continue
		case !present:
			// Inconclusive (hook's tmux/ps shell-out failed): neither strike nor recovery.
			continue
		}
		// alive == false: a contradicted pane death.
		strikes := rec.paneStrikes[id] + 1
		rec.paneStrikes[id] = strikes
		if strikes < proto.PaneUnsafeStrikeLimit {
			continue
		}
		delete(rec.paneStrikes, id)
		r.mu.RLock()
		ps, ok := r.peers[id]
		var peerCopy *proto.Peer
		if ok {
			peerCopy = clonePeer(ps.peer) // value snapshot — read off-lock below
		}
		r.mu.RUnlock()
		if peerCopy != nil {
			detail := "connected pane is no longer alive"
			if peerCopy.PaneID != nil {
				detail = "connected pane " + *peerCopy.PaneID + " is no longer alive"
			}
			r.emitContradictionCode(ctx, peerCopy, ContradictionPaneMissing, severityError, detail)
		}
		// Terminal: retire the identity (terminal=true).
		_, _ = r.MarkOffline(ctx, id, true)
		count++
	}

	if count > 0 {
		log.Printf("demoted %d unsafe connected peers", count)
	}
	return count
}

// ---------------------------------------------------------------------------
// 3. repairStaleBusyPeers — BUSY+working+stale -> ONLINE.
// ---------------------------------------------------------------------------

// repairStaleBusyPeers is a demand-driven fallback for interrupts/cancels where a
// backend never emits Stop/AfterAgent. It drives Busy--Stop-->Online through the
// FSM, ignoring awaiting_input and any peer with recent progress. Returns count.
func (r *Registry) repairStaleBusyPeers(ctx context.Context) int {
	rec := r.rec
	if rec.staleBusyTTL <= 0 {
		return 0
	}
	cutoff := time.Now().UTC().Add(-rec.staleBusyTTL)

	r.mu.Lock()
	type repaired struct {
		id      proto.PeerID
		name    proto.DisplayName
		payload map[string]any
	}
	var done []repaired
	now := time.Now().UTC()
	for id, ps := range r.peers {
		if ps.state != StateBusy || ps.peer.TurnState != proto.TurnWorking {
			continue
		}
		if ps.peer.LastSeen == nil || !ps.peer.LastSeen.Before(cutoff) {
			continue
		}
		next, err := Apply(ps.state, EventStop)
		if err != nil {
			r.emitContradictionLocked(ctx, id, ps.peer.DisplayName, ps.state, EventStop)
			continue
		}
		ps.state = next
		if s, ok := next.ToStatus(); ok {
			ps.peer.Status = s
		}
		ps.peer.TurnState = proto.TurnIdle
		ps.peer.LastSeen = &now
		done = append(done, repaired{id, ps.peer.DisplayName, withPeerStatus(map[string]any{"reason": "stale_busy_repair"}, ps.peer)})
	}
	r.mu.Unlock()

	for _, d := range done {
		r.appendEvent(ctx, Event{Type: "peer_status", Timestamp: now, PeerID: d.id, PeerName: d.name, SessionID: d.id,
			Payload: d.payload})
	}
	if len(done) > 0 {
		log.Printf("repaired %d stale busy peers", len(done))
	}
	return len(done)
}

// ---------------------------------------------------------------------------
// 4. evictStalePeers + evictExpiredAsks.
// ---------------------------------------------------------------------------

// runtimeEvidenceIDs probes paneProbe.HasRuntimeEvidence for every candidate with
// agent_pid>0 OR a pane_id, off the registry lock and in parallel (mirroring the
// Python asyncio.gather to_thread fan-out). Returns the set of peers WITH
// evidence (spared), and those whose place's server did not answer: nothing is
// known of them, so a caller leaves them as they are, neither spared with
// evidence nor removed (#1496). A nil paneProbe yields empty sets (no peer
// spared).
func (r *Registry) runtimeEvidenceIDs(candidates []*proto.Peer) (evidence, unanswered map[proto.PeerID]struct{}) {
	rec := r.rec
	out := make(map[proto.PeerID]struct{})
	unanswered = make(map[proto.PeerID]struct{})
	if rec.paneProbe == nil {
		return out, unanswered
	}
	type result struct {
		id         proto.PeerID
		has, known bool
	}
	var wg sync.WaitGroup
	resCh := make(chan result, len(candidates))
	for _, p := range candidates {
		if !((p.AgentPID != nil && *p.AgentPID > 0) || (p.PaneID != nil && *p.PaneID != "")) {
			continue
		}
		wg.Add(1)
		go func(peer *proto.Peer) {
			defer wg.Done()
			has, err := rec.paneProbe.HasRuntimeEvidence(peer)
			if err != nil {
				log.Printf("reconcile: runtime evidence for %s could not be read (%v); it is left as it is", peer.PeerID, err)
			}
			resCh <- result{peer.PeerID, has, err == nil}
		}(p)
	}
	wg.Wait()
	close(resCh)
	for res := range resCh {
		switch {
		case !res.known:
			unanswered[res.id] = struct{}{}
		case res.has:
			out[res.id] = struct{}{}
		}
	}
	return out, unanswered
}

// answered is peers without those in unanswered: a pass decides nothing about
// a peer whose runtime evidence could not be read.
func answered(peers []*proto.Peer, unanswered map[proto.PeerID]struct{}) []*proto.Peer {
	if len(unanswered) == 0 {
		return peers
	}
	out := make([]*proto.Peer, 0, len(peers))
	for _, p := range peers {
		if _, ok := unanswered[p.PeerID]; !ok {
			out = append(out, p)
		}
	}
	return out
}

// runtimeMarker is the (agent_pid, pane_id) tuple used as the TOCTOU guard: a
// peer whose runtime changed in the probe window must survive.
func runtimeMarker(p *proto.Peer) (int, string, string) {
	pid := 0
	if p.AgentPID != nil {
		pid = *p.AgentPID
	}
	pane := ""
	if p.PaneID != nil {
		pane = *p.PaneID
	}
	return pid, pane, runtimeKey(p)
}

// evictStalePeers hard-prunes long-OFFLINE peers past prune_max_age_hours,
// gated on runtime evidence (agent_pid liveness + binding evidence). A peer WITH
// evidence is SPARED; a peer WITHOUT is EVICTED (deleted, NOT retired — that
// asymmetry vs reap is intentional). Returns count evicted.
func (r *Registry) evictStalePeers(ctx context.Context) int {
	rec := r.rec
	if rec.evictMaxAge <= 0 {
		return 0
	}

	r.mu.RLock()
	cutoff := time.Now().UTC().Add(-rec.evictMaxAge)
	var stale []*proto.Peer
	for _, ps := range r.peers {
		if ps.state != StateOffline {
			continue
		}
		if ps.peer.LastSeen == nil || !ps.peer.LastSeen.Before(cutoff) {
			continue
		}
		// Snapshot a VALUE COPY under the lock. The off-lock evidence probe must
		// not read the live *proto.Peer (data race vs allocate/reconnect/status
		// writers), and the TOCTOU guard below must compare the snapshot against
		// the CURRENT live peer — a shared pointer would make that guard a no-op.
		stale = append(stale, clonePeer(ps.peer))
	}
	r.mu.RUnlock()

	r.forgetFreshSpares()
	evidence, unanswered := r.runtimeEvidenceIDs(stale)
	stale = answered(stale, unanswered)

	// Re-validate under the second lock (TOCTOU guard).
	r.mu.Lock()
	cutoff = time.Now().UTC().Add(-rec.evictMaxAge)
	spared, evicted := r.partitionStaleByEvidenceLocked(stale, cutoff, evidence)
	for _, peer := range evicted {
		delete(r.peers, peer.PeerID)
		delete(r.mappings, peer.PeerID)
		r.clearAllContradictions(peer.PeerID)
	}
	r.mu.Unlock()

	for _, peer := range spared {
		if rec.markSpared(peer.PeerID) {
			r.emitOfflineStillHasEvidence(ctx, peer, "stale_evict_with_runtime_evidence", cutoff, rec.evictMaxAge)
		}
	}
	for _, peer := range evicted {
		rec.clearSpared(peer.PeerID)
	}

	// evict simply deletes (no retirement).
	if rec.asks != nil {
		for _, peer := range evicted {
			rec.asks.ForgetPeer(peer.PeerID)
		}
	}

	for _, peer := range evicted {
		if err := r.store.DeleteMapping(ctx, peer.PeerID); err != nil {
			log.Printf("repowire: stale-evict DeleteMapping failed for %s: %v", peer.PeerID, err)
		}
	}
	if len(evicted) > 0 {
		log.Printf("evicted %d stale offline peers", len(evicted))
	}
	if len(spared) > 0 {
		log.Printf("spared %d long-offline peers with runtime evidence", len(spared))
	}
	return len(evicted)
}

// runtimeKey identifies the live runtime a peer record claims: machine + backend
// + pid, plus the runtime session for session-scoped bridges. A session-scoped
// record without a session id is keyed to itself and never competes. Empty
// when the record carries no pid.
func runtimeKey(p *proto.Peer) string {
	if p.AgentPID == nil || *p.AgentPID <= 0 {
		return ""
	}
	key := fmt.Sprintf("%s|%s|%d", p.Machine, p.Backend, *p.AgentPID)
	if !processScopedBackends[p.Backend] {
		session := runtimeSessionID(p.Metadata)
		if session == "" {
			session = "peer:" + string(p.PeerID)
		}
		key += "|" + session
	}
	return key
}

// ownsRuntime reports whether candidate is the rightful holder of its runtime
// among holders: no live (non-stale) holder exists, and it is the most recently
// seen stale holder (ties broken by peer_id for determinism).
func ownsRuntime(candidate *proto.Peer, holders []*proto.Peer, stale map[proto.PeerID]*proto.Peer) bool {
	for _, h := range holders {
		if h.PeerID == candidate.PeerID {
			continue
		}
		if _, isStale := stale[h.PeerID]; !isStale {
			return false
		}
		if lastSeenAfter(h, candidate) || (!lastSeenAfter(candidate, h) && h.PeerID < candidate.PeerID) {
			return false
		}
	}
	return true
}

// partitionStaleByEvidenceLocked revalidates the probe snapshot and splits it
// into peers that still own live runtime evidence and peers safe to remove.
// Peers changed during the probe are omitted from both sets and survive.
func (r *Registry) partitionStaleByEvidenceLocked(stale []*proto.Peer, cutoff time.Time, evidence map[proto.PeerID]struct{}) (spared, doomed []*proto.Peer) {
	currentStale := make(map[proto.PeerID]*proto.Peer, len(stale))
	for _, peer := range stale {
		ps, ok := r.peers[peer.PeerID]
		if !ok || ps.state != StateOffline || ps.peer.LastSeen == nil || !ps.peer.LastSeen.Before(cutoff) {
			continue
		}
		curPID, curPane, curRuntime := runtimeMarker(ps.peer)
		oldPID, oldPane, oldRuntime := runtimeMarker(peer)
		if curPID == oldPID && curPane == oldPane && curRuntime == oldRuntime {
			currentStale[peer.PeerID] = ps.peer
		}
	}
	holders := make(map[string][]*proto.Peer)
	for _, ps := range r.peers {
		if key := runtimeKey(ps.peer); key != "" {
			holders[key] = append(holders[key], ps.peer)
		}
	}
	for _, peer := range stale {
		current, ok := currentStale[peer.PeerID]
		if !ok {
			continue
		}
		if _, ok := evidence[peer.PeerID]; ok && ownsRuntime(current, holders[runtimeKey(current)], currentStale) {
			spared = append(spared, clonePeer(current))
		} else {
			doomed = append(doomed, current)
		}
	}
	return spared, doomed
}

// forgetSparedExcept drops spare markers for peers no longer in the stale set,
// so a peer that went fresh and later crosses the cutoff again is reported as a
// new transition.
func (rec *reconcileState) forgetSparedExcept(stale []*proto.Peer) {
	rec.contraMu.Lock()
	defer rec.contraMu.Unlock()
	keep := make(map[proto.PeerID]struct{}, len(stale))
	for _, p := range stale {
		keep[p.PeerID] = struct{}{}
	}
	for id := range rec.spared {
		if _, ok := keep[id]; !ok {
			delete(rec.spared, id)
		}
	}
}

// forgetFreshSpares resets transition markers only after a peer is no longer
// stale for either reap path. The two passes use different age thresholds, so
// either pass's candidate list alone would make the other re-emit every run.
func (r *Registry) forgetFreshSpares() {
	now := time.Now().UTC()
	reapCutoff := now.Add(-r.reapTTL)
	evictCutoff := now.Add(-r.rec.evictMaxAge)
	r.mu.RLock()
	var stale []*proto.Peer
	for _, ps := range r.peers {
		if ps.state != StateOffline || ps.peer.LastSeen == nil {
			continue
		}
		if ps.peer.LastSeen.Before(reapCutoff) ||
			(r.rec.evictMaxAge > 0 && ps.peer.LastSeen.Before(evictCutoff)) {
			stale = append(stale, ps.peer)
		}
	}
	r.mu.RUnlock()
	r.rec.forgetSparedExcept(stale)
}

// markSpared records a spare and reports whether it is a new transition.
func (rec *reconcileState) markSpared(id proto.PeerID) bool {
	rec.contraMu.Lock()
	defer rec.contraMu.Unlock()
	if rec.spared == nil {
		rec.spared = make(map[proto.PeerID]struct{})
	}
	if _, seen := rec.spared[id]; seen {
		return false
	}
	rec.spared[id] = struct{}{}
	return true
}

// clearSpared forgets a spare so a later re-spare is reported again.
func (rec *reconcileState) clearSpared(id proto.PeerID) {
	rec.contraMu.Lock()
	defer rec.contraMu.Unlock()
	delete(rec.spared, id)
}

// evictExpiredAsks drops TTL-expired asks as part of lazy repair.
func (r *Registry) evictExpiredAsks() {
	if rec := r.rec; rec.asks != nil {
		rec.asks.EvictExpired()
	}
}

// emitOfflineStillHasEvidence records the spare event for an offline peer that
// still has runtime evidence (not deleted).
func (r *Registry) emitOfflineStillHasEvidence(ctx context.Context, p *proto.Peer, reason string, cutoff time.Time, ttl time.Duration) {
	var lastSeen any
	if p.LastSeen != nil {
		lastSeen = p.LastSeen.Format(time.RFC3339)
	}
	var pane any
	if p.PaneID != nil {
		pane = *p.PaneID
	}
	var pid any
	if p.AgentPID != nil {
		pid = *p.AgentPID
	}
	r.appendEvent(ctx, Event{
		Type:      "offline_peer_still_has_runtime_evidence",
		Timestamp: time.Now().UTC(),
		PeerID:    p.PeerID,
		PeerName:  p.DisplayName,
		SessionID: p.PeerID,
		Payload: map[string]any{
			"peer_id":      string(p.PeerID),
			"display_name": string(p.DisplayName),
			"backend":      string(p.Backend),
			"path":         p.Path,
			"pane_id":      pane,
			"agent_pid":    pid,
			"last_seen":    lastSeen,
			"cutoff":       cutoff.Format(time.RFC3339),
			"ttl_seconds":  ttl.Seconds(),
			"reason":       reason,
		},
	})
}
