package peer

import (
	"fmt"
	"sort"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

// registry_read.go holds the addressing-side resolvers that take a human string
// (peer_id OR display_name) rather than a canonical proto.PeerID, plus the
// orchestrator/heartbeat accessors the routes need. Identity-keyed lookups
// (GetPeer(proto.PeerID), GetPeerByPane, GetAllPeers) live in registry.go /
// events.go; this file deliberately does NOT redeclare them.

// defaultHeartbeatInterval mirrors config.models DaemonConfig.heartbeat_interval.
const defaultHeartbeatInterval = 30 * time.Second

// HeartbeatTolerance is how stale a peer's last_seen may get before it counts as
// dead: two heartbeat intervals. Mirrors PeerRegistry.heartbeat_tolerance.
func (r *Registry) HeartbeatTolerance() time.Duration {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.heartbeatInterval * 2
}

func (r *Registry) GetMapping(id proto.PeerID) (*proto.SessionMapping, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	m, ok := r.mappings[id]
	if !ok {
		return nil, false
	}
	copy := *m
	return &copy, true
}

// ResolvePeer resolves an addressing string (peer_id OR display_name), optionally
// scoped to a circle, to the canonical peer. Unlike events.go's best-effort
// ResolveByIdentifier, this is the FAIL-LOUD resolver the route group uses: an
// unscoped display_name matching >1 viable peer that pane ownership can't
// disambiguate returns an error (→ HTTP 409), never a silent guess (issue #136
// misroute). (nil,nil) means "no such peer" (→ HTTP 404). Mirrors
// PeerRegistry._lookup_peer_unlocked.
func (r *Registry) ResolvePeer(identifier string, circle *string) (*proto.Peer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	// Clone at the PUBLIC boundary only: resolvePeerLocked returns a live pointer
	// because identity-mutating wrappers (touch/description) resolve then mutate
	// under one write lock. Off-lock route callers must get a snapshot instead.
	p, err := r.resolvePeerLocked(identifier, circle)
	return clonePeer(p), err
}

// resolvePeerLocked is ResolvePeer's body; callers must hold at least the read
// lock. Factored out so identity-mutating wrappers (touch/description) can
// resolve then mutate under one write lock without a lock upgrade.
func (r *Registry) resolvePeerLocked(identifier string, circle *string) (*proto.Peer, error) {
	// peer_id hit is unambiguous.
	if ps, ok := r.peers[proto.PeerID(identifier)]; ok {
		return ps.peer, nil
	}

	var matches []*proto.Peer
	for _, ps := range r.peers {
		if string(ps.peer.DisplayName) == identifier {
			matches = append(matches, ps.peer)
		}
	}
	if len(matches) == 0 {
		return nil, nil
	}
	if circle != nil {
		filtered := matches[:0:0]
		for _, p := range matches {
			if p.Circle == *circle {
				filtered = append(filtered, p)
			}
		}
		if len(filtered) == 0 {
			// Human and service peers are intentionally addressable across
			// circles. Fall back only when the global name is unique and the
			// target's role is itself circle-bypassing; ordinary agents remain
			// strictly scoped and ambiguous names still fail loud.
			if len(matches) == 1 && matches[0].Role.BypassesCircles() {
				return matches[0], nil
			}
			return nil, nil
		}
		matches = filtered
	}
	if len(matches) == 1 {
		return matches[0], nil
	}

	// Prefer non-offline candidates; fall back to all matches.
	var active []*proto.Peer
	for _, p := range matches {
		if p.Status != proto.StatusOffline {
			active = append(active, p)
		}
	}
	candidates := active
	if len(candidates) == 0 {
		candidates = matches
	}

	// Ambiguous: >1 viable candidate, no explicit circle. Pane ownership is the
	// only safe tiebreaker; anything else is a guess (issue #136). Refuse loud.
	if circle == nil && len(candidates) > 1 {
		var paned []*proto.Peer
		for _, p := range candidates {
			if p.PaneID != nil && *p.PaneID != "" {
				paned = append(paned, p)
			}
		}
		if len(paned) == 1 {
			return paned[0], nil
		}
		circleSet := map[string]struct{}{}
		for _, p := range candidates {
			circleSet[p.Circle] = struct{}{}
		}
		circles := make([]string, 0, len(circleSet))
		for c := range circleSet {
			circles = append(circles, c)
		}
		sort.Strings(circles)
		return nil, fmt.Errorf(
			"ambiguous peer name %q: matches in circles %v. Specify a circle= or pass a peer_id",
			identifier, circles,
		)
	}

	// Circle-scoped (or single active) preference: connected, then pane-owned,
	// then most-recently-seen. Mirrors _lookup_peer_unlocked.preference.
	best := candidates[0]
	bestKey := r.preferenceKey(best)
	for _, p := range candidates[1:] {
		k := r.preferenceKey(p)
		if k.greater(bestKey) {
			best, bestKey = p, k
		}
	}
	return best, nil
}

// preferenceKey ranks a peer for tie-breaking: (connected, pane-owned, last_seen).
type preferenceKey struct {
	connected bool
	paned     bool
	lastSeen  int64
}

func (a preferenceKey) greater(b preferenceKey) bool {
	if a.connected != b.connected {
		return a.connected
	}
	if a.paned != b.paned {
		return a.paned
	}
	return a.lastSeen > b.lastSeen
}

func (r *Registry) preferenceKey(p *proto.Peer) preferenceKey {
	connected := r.transport != nil && r.transport.IsConnected(p.PeerID)
	var ls int64
	if p.LastSeen != nil {
		ls = p.LastSeen.UnixNano()
	}
	return preferenceKey{
		connected: connected,
		paned:     p.PaneID != nil && *p.PaneID != "",
		lastSeen:  ls,
	}
}

// GetOrchestrator returns the live orchestrator for a circle, or (nil,false).
// Live = role=orchestrator, status online/busy, and either a fresh last_seen or
// a connected transport. A live socket is stronger liveness evidence than the
// request-driven heartbeat timestamp, which may remain unchanged while an idle
// orchestrator is still connected. When several match, the
// most-recently-seen wins.
func (r *Registry) GetOrchestrator(circle string) (*proto.Peer, bool) {
	tolerance := r.HeartbeatTolerance()
	r.mu.RLock()
	defer r.mu.RUnlock()
	now := time.Now().UTC()
	var best *proto.Peer
	for _, ps := range r.peers {
		p := ps.peer
		if p.Circle != circle || p.Role != proto.RoleOrchestrator {
			continue
		}
		if p.Status != proto.StatusOnline && p.Status != proto.StatusBusy {
			continue
		}
		fresh := p.LastSeen != nil && now.Sub(*p.LastSeen) <= tolerance
		connected := r.transport != nil && r.transport.IsConnected(p.PeerID)
		if !fresh && !connected {
			continue
		}
		if best == nil || lastSeenAfter(p, best) {
			best = p
		}
	}
	if best == nil {
		return nil, false
	}
	return clonePeer(best), true // snapshot for the off-lock route reader
}

// Retirement is id's retirement: "none", "soft" or "hard" (an operator close,
// final for every client).
func (r *Registry) Retirement(id proto.PeerID) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.retirementLocked(id)
}

// MappingFor finds the durable identity identifier (a peer_id or
// display_name) names, within circle when given, for a peer that is not
// live (offline since a restart). ambiguous reports several matches.
func (r *Registry) MappingFor(identifier string, circle *string) (m *proto.SessionMapping, ambiguous bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if hit, ok := r.mappings[proto.PeerID(identifier)]; ok {
		copy := *hit
		return &copy, false
	}
	var found *proto.SessionMapping
	for _, candidate := range r.mappings {
		if string(candidate.DisplayName) != identifier || (circle != nil && candidate.Circle != *circle) {
			continue
		}
		if found != nil {
			return nil, true
		}
		copy := *candidate
		found = &copy
	}
	return found, false
}

// ResolveAddress resolves an address a message is sent to or from: a peer,
// or the human through one of its surface aliases (humanAliasLocked).
// Lifecycle and identity changes resolve with ResolvePeer, which never
// aliases, so "slack" can never retire or rename the human.
func (r *Registry) ResolveAddress(identifier string, circle *string) (*proto.Peer, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, err := r.resolveAddressLocked(identifier, circle)
	return clonePeer(p), err
}

func (r *Registry) resolveAddressLocked(identifier string, circle *string) (*proto.Peer, error) {
	p, err := r.resolvePeerLocked(identifier, circle)
	if p == nil && err == nil {
		p = r.humanAliasLocked(identifier)
	}
	return p, err
}

// humanAliasLocked resolves a surface's name ("dashboard", "telegram",
// "slack") or "human" to the human peer when no peer holds that name (#740):
// the surfaces are doors to the human, so a message sent through one is the
// human's. nil when there is no human peer.
func (r *Registry) humanAliasLocked(identifier string) *proto.Peer {
	name := proto.DisplayName(identifier)
	if r.human == "" || (name != "human" && !humanSurfaceNames[name]) {
		return nil
	}
	if ps, ok := r.peers[r.human]; ok {
		return ps.peer
	}
	return nil
}
