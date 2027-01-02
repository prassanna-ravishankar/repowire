package peer

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/repowire/repowire/daemon-go/proto"
)

// Liveness probes whether a recorded agent process is still running. Injected so
// the registry stays testable; the production impl in main shells out to the OS
// (syscall.Kill(pid, 0)).
type Liveness interface {
	PIDAlive(pid int) bool
}

// Transport is the subset of the WebSocket hub the registry needs to reconcile
// liveness and sever a retired peer's socket. Injected; the hub implements it.
type Transport interface {
	IsConnected(proto.PeerID) bool
	Close(proto.PeerID) error
	// Ping probes a CONNECTED peer's self-report (pong.pane_alive) used by
	// demoteUnsafeConnectedPeers. Best-effort: timeout/error is inconclusive.
	Ping(ctx context.Context, id proto.PeerID, timeout time.Duration) (map[string]any, error)
}

// ProcessProbe resolves process ancestry and a tmux pane's root pid for the
// destructive pane-claim proof: it tells a process that genuinely runs in a pane
// from a subprocess that merely inherited TMUX_PANE. Injected like Liveness;
// production shells out to ps/tmux, tests fake it. Best-effort by contract — an
// unprobeable result (ok=false) lets a claim through, matching the Python guard's
// safe default. A nil probe on the Registry behaves the same way.
type ProcessProbe interface {
	// Ancestors returns the ancestor pids of pid (excluding itself). ok=false when
	// the process table is unprobeable (inconclusive).
	Ancestors(pid int) (map[int]struct{}, bool)
	// PaneRootPID returns the tmux pane's root process pid. ok=false when the pane
	// is unprobeable.
	PaneRootPID(paneID string) (int, bool)
}

// SessionIndex reads the durable runtime-session bindings (session_bindings)
// so registration can key identity on the runtime session a registrant
// reports. Injected like ProcessProbe; nil disables session-keyed reclaim.
type SessionIndex interface {
	// PeerForRuntimeSession returns the peer most recently bound to backend's
	// runtime session and that binding's project path; "" when unbound.
	PeerForRuntimeSession(ctx context.Context, backend proto.AgentType, runtimeSessionID string) (proto.PeerID, string, error)
	// RuntimeSessionOf returns the newest runtime session bound to the peer;
	// "" when it has none.
	RuntimeSessionOf(ctx context.Context, id proto.PeerID) (string, error)
}

// paneHeartbeatTolerance bounds how stale a peer's LastSeen may be before it is
// no longer "live" for pane-ownership decisions.
// ponytail: 2× the 30s default heartbeat (Python heartbeat_tolerance). Not yet
// config-driven — wire from DaemonConfig.heartbeat_interval when config lands.
const paneHeartbeatTolerance = 60 * time.Second

// AllocateParams carries everything allocate_and_register needs. Identity-
// sensitive routing only ever flows through proto.PeerID (ClaimedPeerID); the
// human-facing DisplayName is derived, never an input key for routing.
type AllocateParams struct {
	// AttachingSocket marks a registration by a WebSocket connect: lazy repair
	// leaves the peer alone until SocketAttached.
	AttachingSocket bool
	Circle          string
	// CircleSource distinguishes current placement (tmux/tmux_window/spawn_hint)
	// from fallback values restored from durable identity.
	CircleSource string
	Backend      proto.AgentType
	// PreferredDisplayName is reserved for daemon-owned service peers whose
	// stable public address is part of the protocol (currently telegram/slack).
	// Ordinary runtime peers leave this nil and keep the derived
	// {folder}-{backend} naming scheme.
	PreferredDisplayName *proto.DisplayName
	Model                *string
	Path                 *string
	PaneID               *string
	// TmuxSocket is the tmux server PaneID belongs to; nil from a client
	// that does not send it (#1033).
	TmuxSocket    *string
	TmuxSession   *string
	Machine       string
	Role          proto.PeerRole
	ClaimedPeerID *proto.PeerID
	// FreshPeerID mints a new id and takes nothing back: no pid holder, no
	// session binding, no offline peer or mapping on the name tuple. For a
	// registrant whose identity was decided before it got here (an agy
	// adoption, always a new peer): reclaim would hand it an unrelated or
	// former peer's id and mail. Not with ClaimedPeerID.
	FreshPeerID bool
	Metadata    map[string]any
	AgentPID    *int
	// TurnState, when supplied, is applied to the peer on both fresh registration
	// and same-id reconnect (parity with the Python initial turn_state). nil leaves
	// the peer's turn_state untouched on reconnect / zero on fresh.
	TurnState *proto.TurnState
	// Provenance, when supplied, is a fresh classification and replaces the
	// stored one outright (a runtime re-read its own verdict). nil preserves
	// what is known; only an unknown source is then filled by inference from
	// Metadata / HookVersion.
	Provenance *proto.Provenance
	// HookVersion reports that a runtime hook registered the peer; used only
	// to infer Source when it is unknown.
	HookVersion bool
	// ParentPID is the registering hook's parent process id (SessionStart hooks
	// send it). Used only by the direct-child pane-hijack guard: a claimant whose
	// parent_pid is the live pane holder's agent_pid is a subprocess inheriting
	// TMUX_PANE, and is rejected.
	ParentPID *int
	// RuntimeIdentityVerified is set only after the daemon has validated its own
	// unexpired birth certificate for this exact backend/session/path. It lets
	// session-native runtimes without a per-thread PID recover a soft retirement;
	// hard operator retirement remains final.
	RuntimeIdentityVerified bool
	// IdentityProof marks a running runtime proving who it is (its MCP shim,
	// on each tool call), not a (re)start: the peer's turn goes on, so a busy
	// peer stays busy (#1167).
	IdentityProof bool
}

// ErrPeerRetired is returned by AllocateAndRegister when a claim names a retired
// peer_id without proof of a live agent — an orphan ws-hook trying to resurrect
// a terminally-offlined identity.
var ErrPeerRetired = fmt.Errorf("peer: retired peer_id cannot be reclaimed without a live agent")

// ErrPeerClosed is returned when a claim names a peer_id an operator closed
// (kill_peer, DELETE /peers/{name}). No proof reclaims it; the peer_closed token
// tells a runtime bridge to stop re-registering the runtime behind it.
var ErrPeerClosed = fmt.Errorf("peer: peer_closed: an operator closed this peer_id; its runtime must not re-register it")

// ErrReservedPeerID refuses a claim of an id reserved for peers on other
// machines (proto.RemotePeerID).
var ErrReservedPeerID = fmt.Errorf("peer: remote: peer ids name peers on other machines and cannot be claimed")

// ErrPaneHijackRejected is returned when a fresh SessionStart claims a pane held
// by a live peer whose agent is the claimant's parent process — a subprocess
// inheriting TMUX_PANE trying to register on its parent's pane. A hard rejection
// (mapped to 409) so the hook leaves the incumbent untouched.
var ErrPaneHijackRejected = fmt.Errorf("peer: pane claim rejected (direct-child hijack)")

// ErrSupersededSocket is returned for a status report whose socket a newer one
// has replaced.
var ErrSupersededSocket = errors.New("peer: status from a superseded socket")

// peerState pairs the wire-facing proto.Peer with its authoritative lifecycle
// state. The FSM state is the source of truth; proto.Peer.Status is a projection
// kept in lockstep via Apply -> ToStatus, never assigned independently.
type peerState struct {
	peer  *proto.Peer
	state LifecycleState
	// attaching: registered by a WebSocket connect whose socket is not
	// attached yet, so lazy repair must not read the missing socket as a ghost.
	attaching bool
	// socketGen is the generation of the newest socket attached to the peer
	// (0: none), so a report from an older one is refused (#1371).
	socketGen uint64
	// derivedDescription: the description was derived (from the spawn task
	// or the runtime's own title), not set by the agent or the human, so a
	// newer derived one replaces it. Live only: after a restart a derived
	// description is kept until the agent or the human sets one.
	derivedDescription bool
}

// Registry is the lifecycle heart: peer state keyed by PeerID, a separate
// DisplayName index for addressing, durable mappings, retirement records, and
// demand-driven lazy_repair. All routing-sensitive lookups use PeerID.
type Registry struct {
	mu              sync.RWMutex
	peers           map[proto.PeerID]*peerState
	mappings        map[proto.PeerID]*proto.SessionMapping
	mappingsDirty   bool
	mappingsVersion uint64
	retired         map[proto.PeerID]Retirement
	// legacyPaneLogged records the peers a pane match has already been logged
	// for as resting on an unknown tmux socket (#1033).
	legacyPaneLogged map[proto.PeerID]bool

	store     Store
	live      Liveness
	transport Transport
	proc      ProcessProbe // optional; nil → pane-claim proof defaults to "let through"
	sessions  SessionIndex // optional; nil → no session-keyed reclaim

	repairMu   sync.Mutex
	lastRepair time.Time

	retiredTTL        time.Duration
	reapTTL           time.Duration
	heartbeatInterval time.Duration

	// rec holds the lifecycle-reconciliation seams + state (AskTracker,
	// PaneProbe, PeerDelivery, strike counters, contradiction dedup).
	rec *reconcileState

	// evlog is the in-memory dashboard event buffer (last 500, mirrors the
	// Python EventLog).
	evlog *eventBuffer

	// observers see every event appended to the live window (ObserveEvents).
	observersMu sync.Mutex
	observers   []func(Event)

	// OnOffline is a hook the hub sets so a terminal/transport offline can
	// cascade query cancellation (the hub owns the QueryTracker). The registry
	// stays query-agnostic. Called with the registry lock released.
	OnOffline func(proto.PeerID)
	// OnRegistered observes every successful registration (new or reconnect)
	// with a snapshot of the peer, after the registry lock is released. The
	// agent container binds its exit watch here (rfcs/agent-container.md).
	OnRegistered func(proto.Peer)

	// OnTerminalOffline observes conclusive executor death after transport
	// teardown and query cancellation. The daemon wires this to durable-job
	// completion so assigned work cannot remain delivered/running forever.
	// Called with the registry lock released.
	OnTerminalOffline func(proto.PeerID, string)

	// closeMu/closed/wg track detached goroutines spawned via spawnTracked
	// (LazyRepairAsync) so Close can join them before the caller
	// closes the underlying Store. See spawnTracked and Close.
	closeMu sync.Mutex
	closed  bool
	wg      sync.WaitGroup

	// human is the daemon-owned human peer. Inbox surfaces (the phone
	// bridges) resolve to it in CheckAccess, so "telegram" stays a working
	// address and a message typed on the phone comes from the human.
	human proto.PeerID

	// runID names this registry's run (one daemon run), so the journal's
	// registration records show restart boundaries; decisionSeq orders the
	// run's registrations; deciding is the registration in progress, under
	// r.mu (registration_decision.go).
	runID       string
	decisionSeq int64
	deciding    *registrationDecision
}

const (
	defaultRetiredTTL = 72 * time.Hour
	defaultReapTTL    = 30 * time.Minute // spike value; config later
	repairDebounce    = 30 * time.Second
)

// NewRegistry hydrates the in-memory state from the Store: live mappings plus
// retirement records still inside the TTL window.
func NewRegistry(ctx context.Context, store Store, live Liveness, transport Transport) (*Registry, error) {
	r := &Registry{
		peers:             make(map[proto.PeerID]*peerState),
		mappings:          make(map[proto.PeerID]*proto.SessionMapping),
		retired:           make(map[proto.PeerID]Retirement),
		legacyPaneLogged:  make(map[proto.PeerID]bool),
		store:             store,
		live:              live,
		transport:         transport,
		retiredTTL:        defaultRetiredTTL,
		reapTTL:           defaultReapTTL,
		heartbeatInterval: defaultHeartbeatInterval,
		rec: &reconcileState{
			paneStrikes:   make(map[proto.PeerID]int),
			contraEmitted: make(map[contraKey]struct{}),
		},
		evlog: &eventBuffer{},
		runID: "run-" + uuid.NewString()[:12],
	}

	mappings, err := store.LoadMappings(ctx)
	if err != nil {
		return nil, fmt.Errorf("load mappings: %w", err)
	}
	for _, m := range mappings {
		r.mappings[m.SessionID] = m
	}

	cutoff := time.Now().UTC().Add(-r.retiredTTL)
	retired, err := store.LoadRetired(ctx, cutoff)
	if err != nil {
		return nil, fmt.Errorf("load retired: %w", err)
	}
	for id, retirement := range retired {
		r.retired[id] = retirement
	}
	return r, nil
}

// ConfigureDurations applies the daemon's liveness/read-repair TTLs.
func (r *Registry) ConfigureDurations(heartbeatInterval, reapTTL time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if heartbeatInterval > 0 {
		r.heartbeatInterval = heartbeatInterval
	}
	r.reapTTL = reapTTL
}

// AllocateAndRegister allocates (or reclaims) a peer identity and registers it
// ONLINE. Returns the canonical PeerID and the assigned DisplayName.
func (r *Registry) AllocateAndRegister(ctx context.Context, params AllocateParams) (proto.PeerID, proto.DisplayName, error) {
	if params.TmuxSocket != nil {
		// Stored canonical, so every comparison is of one spelling (#1033).
		socket := proto.CanonicalSocket(*params.TmuxSocket)
		params.TmuxSocket = &socket
		if socket == "" {
			params.TmuxSocket = nil
		}
	}
	id, name, err := r.allocateAndRegister(ctx, params)
	if err == nil && r.OnRegistered != nil {
		if p, ok := r.GetPeer(id); ok && p != nil {
			r.OnRegistered(*p)
		}
	}
	return id, name, err
}

func (r *Registry) allocateAndRegister(ctx context.Context, params AllocateParams) (id proto.PeerID, name proto.DisplayName, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UTC()
	recoveredRetirement := false
	claimPath := ""
	if params.Path != nil {
		claimPath = *params.Path
	}
	// Every registration, refused or not, is journaled with the evidence it
	// carried and each step's verdict (#493).
	r.beginDecisionLocked(params, claimPath, now)
	defer func() { r.finishDecisionLocked(ctx, id, name, err) }()
	if params.ClaimedPeerID != nil && proto.IsRemotePeerID(*params.ClaimedPeerID) {
		r.noteLocked(stepRetirementGuard, "refused", *params.ClaimedPeerID, "reserved_remote_peer_id")
		return "", "", ErrReservedPeerID
	}
	if params.FreshPeerID && params.ClaimedPeerID != nil {
		return "", "", fmt.Errorf("register: a fresh peer id cannot also claim %s", *params.ClaimedPeerID)
	}
	var holder *peerState
	if !params.FreshPeerID {
		holder = r.liveRuntimeHolderLocked(params, claimPath)
	}

	// (a) Retirement guard. A claim naming a retired peer_id is an orphan ws-hook
	// reconnect unless it proves a live agent or presents a daemon-validated
	// runtime identity. Checked against `retired` (not `peers`) so it covers ids
	// already evicted from the registry. A stale claim attached to a different
	// live runtime holder is ignored rather than blocking or unretiring that id.
	if params.ClaimedPeerID != nil && (holder == nil || holder.peer.PeerID == *params.ClaimedPeerID) {
		if retirement, isRetired := r.retired[*params.ClaimedPeerID]; isRetired {
			if retirement.Hard {
				r.noteLocked(stepRetirementGuard, "refused", *params.ClaimedPeerID, "hard_retired")
				return "", "", ErrPeerClosed
			}
			livePID := params.AgentPID != nil && r.pidAliveLocked(*params.AgentPID)
			if !livePID && !params.RuntimeIdentityVerified {
				r.noteLocked(stepRetirementGuard, "refused", *params.ClaimedPeerID, "soft_retired_without_proof")
				return "", "", ErrPeerRetired
			}
			proof := "live_agent_pid"
			if !livePID {
				proof = "verified_runtime_identity"
			}
			r.noteLocked(stepRetirementGuard, "unretired", *params.ClaimedPeerID, proof)
			r.unretireLocked(ctx, *params.ClaimedPeerID)
			recoveredRetirement = true
		}
	}

	displayName := r.buildDisplayName(params, false)

	// (a2) Runtime identity: one live process is one peer. Hooks, the MCP stdio
	// proxy, and ws reconnects all register the same agent independently and in
	// any order; whichever lands first owns the identity and the rest converge on
	// it instead of minting a suffixed twin that displaces the first record. The
	// pid is the strongest evidence a registrant carries, so it wins over a
	// stale peer_id claim. Session-scoped runtimes (one process, many sessions)
	// additionally need the runtime session id to agree.
	switch {
	case holder != nil:
		id = holder.peer.PeerID
		if bound, ok := r.placeholderYieldsLocked(ctx, params, holder, claimPath); ok {
			id = bound
			r.noteLocked(stepRuntimePID, "selected", id, "session_bound_peer_takes_back_its_process")
			if _, isRetired := r.retired[id]; isRetired {
				r.unretireLocked(ctx, id)
				recoveredRetirement = true
			}
		} else {
			r.noteLocked(stepRuntimePID, "selected", id, "live_runtime_pid_holder")
			if params.ClaimedPeerID != nil && *params.ClaimedPeerID != id {
				r.noteLocked(stepClaim, "rejected", *params.ClaimedPeerID, "pid_held_by_another_peer")
				log.Printf("repowire: runtime pid %d already registered as %s (%s); ignoring peer_id claim %s",
					*params.AgentPID, holder.peer.DisplayName, id, *params.ClaimedPeerID)
			}
		}
	case params.AgentPID == nil || *params.AgentPID <= 0:
		r.noteLocked(stepRuntimePID, "skipped", "", "no_agent_pid")
	default:
		r.noteLocked(stepRuntimePID, "skipped", "", "no_peer_holds_the_pid")
	}

	// (b) Name-collision reclaim: reuse an existing identity when the runtime
	// peer_id matches, or an existing peer holding the target display_name is
	// Offline (clean takeover).
	if id == "" && params.ClaimedPeerID != nil {
		cid := *params.ClaimedPeerID
		// Reuse a claimed peer_id ONLY when it still describes the same identity:
		// same backend and a compatible path. Stale pane/cert metadata from another
		// workspace or backend must not take over a live id — that reintroduces the
		// misbind class one level above routing. Mirrors PeerRegistry's stale-claim
		// guards (live peer + persisted mapping). On mismatch, fall through to
		// reclaim/mint.
		if ps, ok := r.peers[cid]; ok {
			if !claimMatchesIdentity(ps.peer.Backend, ps.peer.Path, params.Backend, claimPath) {
				r.noteLocked(stepClaim, "rejected", cid, "stale_claim_backend_or_path")
				log.Printf("repowire: ignoring stale peer_id claim %s (existing=%s backend=%s/%s path=%q/%q)",
					cid, ps.peer.DisplayName, ps.peer.Backend, params.Backend, ps.peer.Path, claimPath)
			} else if params.AgentPID != nil && r.liveElsewhereLocked(ps, params) {
				// A different live process holds the id: a twin (#503), not a
				// reconnect. Reusing it would flip the peer between the two panes on
				// every reconnect; the twin gets its own id and rewrites its pane
				// metadata, which separates the pair for good.
				r.noteLocked(stepClaim, "rejected", cid, "fork_live_in_another_process")
				log.Printf("repowire: peer_id claim %s from pid %d refused; held by live pid %d",
					cid, *params.AgentPID, *ps.peer.AgentPID)
				r.appendEvent(ctx, Event{Type: "peer_id_claim_rejected", Timestamp: now, PeerID: cid, PeerName: ps.peer.DisplayName, SessionID: cid,
					Payload: map[string]any{"holder_pid": *ps.peer.AgentPID, "claimant_pid": *params.AgentPID, "claimant_pane": params.PaneID}})
			} else {
				id = cid
				r.noteLocked(stepClaim, "selected", cid, "claimed_registered_peer")
			}
		} else if m, ok := r.mappings[cid]; ok {
			mPath := ""
			if m.Path != nil {
				mPath = *m.Path
			}
			if claimMatchesIdentity(m.Backend, mPath, params.Backend, claimPath) {
				id = cid
				r.noteLocked(stepClaim, "selected", cid, "claimed_durable_mapping")
			} else {
				r.noteLocked(stepClaim, "rejected", cid, "stale_claim_backend_or_path")
				log.Printf("repowire: ignoring stale persisted peer_id claim %s (mapping=%s backend=%s/%s path=%q/%q)",
					cid, m.DisplayName, m.Backend, params.Backend, mPath, claimPath)
			}
		} else {
			r.noteLocked(stepClaim, "skipped", cid, "unknown_peer_id")
		}
	} else if id == "" {
		r.noteLocked(stepClaim, "skipped", "", "no_claim")
	}

	// (b1) Runtime-session binding: the peer the reported runtime session is
	// already bound to (a resume, a bridge reconnect, a daemon restart) keeps
	// it. Checked before the name tuple, which cannot tell two sessions in one
	// workspace apart. A soft retirement is lifted: the binding matches the
	// same backend/session/path facts a birth certificate certifies.
	if id == "" && params.FreshPeerID {
		r.noteLocked(stepSessionBinding, "skipped", "", "fresh_peer_id")
	} else if id == "" {
		bound, why := r.sessionBoundPeerLocked(ctx, params, claimPath)
		switch {
		case bound == "":
			r.noteLocked(stepSessionBinding, "skipped", "", why)
		case why != "":
			r.noteLocked(stepSessionBinding, "rejected", bound, why)
		default:
			id = bound
			r.noteLocked(stepSessionBinding, "selected", id, "runtime_session_binding")
			if _, isRetired := r.retired[id]; isRetired {
				r.unretireLocked(ctx, id)
				recoveredRetirement = true
			}
		}
	}

	// (b2) Name-tuple reclaim: an offline peer, then a durable mapping (after a
	// restart r.mappings is hydrated but r.peers is empty), so the (e)
	// mapping-wins block restores role/circle/description. Parity with
	// PeerRegistry._find_or_allocate_mapping, plus a uniqueness rule: several
	// candidates are ambiguous, and the registrant gets a fresh id.
	var ambiguous []proto.PeerID
	if id == "" && !params.FreshPeerID {
		id, ambiguous = r.reclaimByTupleLocked(ctx, params, displayName, claimPath)
	}

	// (c) Mint a fresh peer_id when not reclaiming/adopting. A minted id never
	// shares its address with an identity it declined to reclaim.
	if id == "" {
		id = proto.PeerID(fmt.Sprintf("repow-%s-%s", params.Circle, uuid.NewString()[:8]))
		r.noteLocked(stepMint, "selected", id, "minted")
		if r.nameHeldLocked(displayName, params.Circle) {
			displayName = r.buildDisplayName(params, true)
		}
		if len(ambiguous) > 0 {
			candidates := make([]string, len(ambiguous))
			for i, c := range ambiguous {
				candidates[i] = string(c)
			}
			r.appendEvent(ctx, Event{Type: "identity_reclaim_ambiguous", Timestamp: now, PeerID: id, PeerName: displayName, SessionID: id,
				Payload: map[string]any{"display_name": string(displayName), "circle": params.Circle, "backend": string(params.Backend), "candidates": candidates}})
		}
	}

	// (d) In-place reconnect when the id names a LIVE peer. Preserve durable
	// identity fields except when fresh runtime placement explicitly relocates the
	// circle; merge metadata. A reconnect that omits role/circle/metadata must not
	// demote, relocate, or strip the peer.
	if existing, isLive := r.peers[id]; isLive {
		// A (re)register means the hook just (re)started: reset to ONLINE, parity
		// with PeerRegistry assigning initial_status on reconnect. Stale BUSY must
		// not survive a reconnect (a genuine in-progress turn re-reports BUSY via
		// the next UserPromptSubmit); the pane-handoff initial-OFFLINE case is
		// applied afterward by the route's post-register MarkOffline.
		target := existing.state
		switch existing.state {
		case StateOffline:
			if n, err := Apply(StateOffline, EventReconnect); err == nil {
				target = n
			}
		case StateBusy:
			if params.IdentityProof {
				break // a tool call mid-turn: the turn is still running
			}
			if n, err := Apply(StateBusy, EventStop); err == nil {
				target = n
			}
		case StateRetired:
			// Soft retirement keeps the peer record until lazy reaping. Only the
			// proof accepted by the retirement guard may revive that retained FSM;
			// a contradictory retired record without proof stays retired.
			if recoveredRetirement {
				if n, err := Apply(StateRetired, EventReclaimWithLiveAgent); err == nil {
					target = n
				}
			}
		}
		existing.state = target
		// Only the connect that set it clears it (SocketAttached); another
		// registration meanwhile must not reopen the demotion window.
		existing.attaching = existing.attaching || params.AttachingSocket
		if status, ok := target.ToStatus(); ok {
			existing.peer.Status = status
		}
		existing.peer.LastSeen = &now
		if circleSourceOverridesMapping(params.CircleSource) {
			existing.peer.Circle = params.Circle
		}
		if params.Model != nil {
			existing.peer.Model = params.Model
		}
		if params.PaneID != nil {
			// A known socket is never downgraded to unknown: an update that
			// names the same pane without one (a hook that could not tell its
			// server) keeps it (#1231). A new pane takes the update's.
			samePane := existing.peer.PaneID != nil && *existing.peer.PaneID == *params.PaneID
			if params.TmuxSocket != nil || !samePane {
				existing.peer.TmuxSocket = params.TmuxSocket
			}
			existing.peer.PaneID = params.PaneID
			// Displace any OTHER peer still holding this pane (stale after a
			// restart in the same tmux pane), parity with PeerRegistry._release_pane.
			if *params.PaneID != "" {
				r.releasePaneLocked(ctx, paneOfParams(params), id, now)
			}
		}
		if params.TmuxSession != nil {
			existing.peer.TmuxSession = params.TmuxSession
		}
		if params.Machine != "" && params.Machine != "unknown" {
			existing.peer.Machine = params.Machine
		}
		if params.AgentPID != nil {
			existing.peer.AgentPID = params.AgentPID
		}
		if params.TurnState != nil {
			existing.peer.TurnState = *params.TurnState
		}
		if len(params.Metadata) > 0 {
			merged := make(map[string]any, len(existing.peer.Metadata)+len(params.Metadata))
			for k, v := range existing.peer.Metadata {
				merged[k] = v
			}
			for k, v := range params.Metadata {
				merged[k] = v
			}
			existing.peer.Metadata = merged
		}
		wasProvenance := existing.peer.Provenance
		existing.peer.Provenance = existing.peer.Provenance.Merge(params.Provenance).InferSource(existing.peer.Metadata, params.HookVersion)
		r.demoteIfLostInputLocked(ctx, existing.peer, wasProvenance)
		if m := r.mappings[id]; m != nil {
			m.UpdatedAt = now
			m.Provenance = existing.peer.Provenance
			if circleSourceOverridesMapping(params.CircleSource) {
				m.Circle = params.Circle
			}
			if params.Model != nil {
				m.Model = params.Model
			}
			if params.AgentPID != nil {
				m.AgentPID = params.AgentPID
			}
			r.markMappingsDirtyLocked()
		}
		if r.rec != nil {
			r.rec.clearSpared(id)
		}
		r.deciding.kind = "reconnect"
		r.appendEvent(ctx, Event{Type: "peer_online", Timestamp: now, PeerID: id, PeerName: existing.peer.DisplayName, SessionID: id, Payload: withPeerStatus(r.decisionRefLocked(), existing.peer)})
		return id, existing.peer.DisplayName, nil
	}

	// (d.5) Pane-claim evidence gates — a FRESH registration (the id is not a live
	// peer) claiming a pane. Env inheritance (TMUX_PANE) is NOT proof of running in
	// the pane. Mirrors PeerRegistry: (1) reject a direct-child hijack hard; (2)
	// never displace a sticky orchestrator; (3) require proof before taking a live
	// holder's pane, else register pane-less. Pane ownership transfer is destructive
	// — fail loud (event) and keep the incumbent rather than silently stealing.
	effectivePane := params.PaneID
	if effectivePane != nil && *effectivePane != "" {
		pane := *effectivePane
		// (1) Direct-child hijack: claimant's parent_pid IS the live holder's agent.
		if params.ParentPID != nil {
			for _, ps := range r.peers {
				if !r.holdsPaneLocked(ps, paneOfParams(params)) {
					continue
				}
				if ps.peer.AgentPID == nil || *ps.peer.AgentPID != *params.ParentPID {
					continue
				}
				connected := r.transport != nil && r.transport.IsConnected(ps.peer.PeerID)
				if !recentlySeen(ps.peer, now) && !connected {
					continue
				}
				r.noteLocked(stepPane, "refused", ps.peer.PeerID, "claimant_is_a_child_of_the_pane_holder")
				r.appendEvent(ctx, Event{Type: "pane_claim_rejected", Timestamp: now, PeerID: ps.peer.PeerID, PeerName: ps.peer.DisplayName, SessionID: ps.peer.PeerID,
					Payload: map[string]any{"pane_id": pane, "holder_peer_id": string(ps.peer.PeerID), "claimant_parent_pid": *params.ParentPID, "holder_agent_pid": *ps.peer.AgentPID, "outcome": "registration_rejected"}})
				return "", "", fmt.Errorf("%w: pane %s held by %s (%s); claimant parent_pid=%d matches holder agent_pid=%d",
					ErrPaneHijackRejected, pane, ps.peer.DisplayName, ps.peer.PeerID, *params.ParentPID, *ps.peer.AgentPID)
			}
		}
		// (2) Sticky orchestrator: reuse the configured orchestrator workspace
		// identity; otherwise do not displace and register pane-less.
		if h := r.isFreshOrchestratorPaneLocked(paneOfParams(params), now); h != nil {
			// A twin run by another live process is not the orchestrator (#503).
			twin := params.AgentPID != nil && r.liveElsewhereLocked(h, params)
			if h.peer.Backend == params.Backend && h.peer.Circle == params.Circle && !twin {
				h.peer.LastSeen = &now
				if params.Model != nil {
					h.peer.Model = params.Model
				}
				if params.TurnState != nil && h.peer.TurnState != *params.TurnState {
					h.peer.TurnState = *params.TurnState
					r.appendEvent(ctx, Event{Type: "peer_status", Timestamp: now, PeerID: h.peer.PeerID, PeerName: h.peer.DisplayName, SessionID: h.peer.PeerID,
						Payload: withPeerStatus(nil, h.peer)})
				}
				r.noteLocked(stepPane, "selected", h.peer.PeerID, "sticky_orchestrator_pane")
				r.deciding.kind = "sticky_orchestrator"
				return h.peer.PeerID, h.peer.DisplayName, nil
			}
			r.noteLocked(stepPane, "rejected", h.peer.PeerID, "sticky_orchestrator_holds_the_pane")
			log.Printf("repowire: sticky orchestrator %s (%s) holds pane %s; registering claimant pane-less",
				h.peer.DisplayName, h.peer.PeerID, pane)
			effectivePane = nil
		}
	}
	// (3) Destructive pane-claim proof against a live holder.
	if effectivePane != nil && *effectivePane != "" {
		pane := *effectivePane
		if holder := r.livePaneHolderLocked(paneOfParams(params), now); holder != nil {
			if proven, why := r.paneClaimProvenLocked(pane, holder.peer, params.AgentPID); !proven {
				r.noteLocked(stepPane, "rejected", holder.peer.PeerID, why)
				log.Printf("repowire: rejecting pane claim for %s: held by live %s (%s); %s — registering pane-less",
					pane, holder.peer.DisplayName, holder.peer.PeerID, why)
				r.appendEvent(ctx, Event{Type: "pane_claim_rejected", Timestamp: now, PeerID: holder.peer.PeerID, PeerName: holder.peer.DisplayName, SessionID: holder.peer.PeerID,
					Payload: map[string]any{"pane_id": pane, "holder_peer_id": string(holder.peer.PeerID), "reason": why, "outcome": "registered_pane_less"}})
				effectivePane = nil
			}
		}
	}

	// (e) Fresh registration, or reclaim of an OFFLINE/evicted id. Restore the
	// durable fields (role/circle/model) from a persisted mapping when the request
	// omits them, so reclaiming a known id never silently demotes role or moves
	// circle.
	next, err := Apply(StateUnregistered, EventConnect)
	if err != nil {
		// Unreachable for a well-formed FSM; fail loud rather than paper over.
		r.emitContradiction(ctx, id, displayName, "Unregistered", EventConnect)
		return "", "", fmt.Errorf("allocate: %w", err)
	}
	status, _ := next.ToStatus()

	// When a persisted mapping exists for this id (a RECLAIM of a known identity —
	// daemon restart or offline takeover), it restores role/description/name and
	// the circle when the caller only has a fallback. Fresh tmux or spawn placement
	// wins because the runtime may have moved since the mapping was written. model:
	// caller wins, else mapping. No mapping → a truly fresh mint uses caller values.
	role, circle, model, description := params.Role, params.Circle, params.Model, ""
	var descriptionSetAt *time.Time
	provenance := proto.DefaultProvenance()
	if m := r.mappings[id]; m != nil {
		role, description, displayName = m.Role, m.Description, m.DisplayName
		descriptionSetAt = m.DescriptionSetAt
		provenance = m.Provenance
		if !circleSourceOverridesMapping(params.CircleSource) {
			circle = m.Circle
		}
		if model == nil {
			model = m.Model
		}
	}

	p := &proto.Peer{
		PeerID:      id,
		DisplayName: displayName,
		Backend:     params.Backend,
		Circle:      circle,
		Role:        role,
		Status:      status,
		Model:       model,
		PaneID:      effectivePane,
		TmuxSocket:  socketIfPane(effectivePane, params.TmuxSocket),
		TmuxSession: params.TmuxSession,
		Machine:     params.Machine,
		Metadata:    params.Metadata,
		Description: description,
		AgentPID:    params.AgentPID,
		LastSeen:    &now,
		Provenance:  provenance.Merge(params.Provenance).InferSource(params.Metadata, params.HookVersion),
	}
	if params.TurnState != nil {
		p.TurnState = *params.TurnState
	}
	if params.Path != nil {
		p.Path = *params.Path
	}
	r.peers[id] = &peerState{peer: p, state: next, attaching: params.AttachingSocket}

	// A proven pane claim displaces any other (non-sticky) peer still holding it.
	if effectivePane != nil && *effectivePane != "" {
		r.releasePaneLocked(ctx, proto.PeerPane(p), id, now)
	}

	// Persist mapping in-memory; disk flush is deferred to lazy_repair.
	r.mappings[id] = &proto.SessionMapping{
		SessionID:   id,
		DisplayName: displayName,
		Circle:      circle,
		Backend:     params.Backend,
		Path:        params.Path,
		Role:        role,
		UpdatedAt:   now,
		Description: description,
		Model:       model,
		AgentPID:    params.AgentPID,
		Provenance:  p.Provenance,

		DescriptionSetAt: descriptionSetAt,
	}
	r.markMappingsDirtyLocked()

	r.deciding.kind = "registered"
	r.appendEvent(ctx, Event{Type: "peer_online", Timestamp: now, PeerID: id, PeerName: displayName, SessionID: id, Payload: withPeerStatus(r.decisionRefLocked(), p)})
	return id, displayName, nil
}

func circleSourceOverridesMapping(source string) bool {
	return source == "tmux" || source == "tmux_window" || source == "spawn_hint"
}

// spawnTracked runs f in a background goroutine that Close can join. No-op
// after Close (the goroutine is simply never started).
//
// The closed-gate is load-bearing, not decorative: srv.Shutdown stops accepting
// new connections but does not drain already-hijacked WS connections (the read
// loop owns the socket once the handshake completes), so a live WS handler can
// still call into the registry and spawn a tracked goroutine WHILE Close() is
// running. Without the gate that races either a wg.Add after Wait has already
// returned (sync.WaitGroup panics on that) or an untracked goroutine that
// outlives Close() and hits store.Close() mid-flight.
func (r *Registry) spawnTracked(f func()) {
	r.closeMu.Lock()
	if r.closed {
		r.closeMu.Unlock()
		return
	}
	r.wg.Add(1)
	r.closeMu.Unlock()
	go func() {
		defer r.wg.Done()
		f()
	}()
}

// LazyRepairAsync is the tracked async form of LazyRepair. Every fire-and-forget
// call site (health, /ws, /events, messaging routes) must spawn through this,
// not a bare `go r.LazyRepair(...)`, so Close can join the goroutine before the
// caller closes the Store.
func (r *Registry) LazyRepairAsync(ctx context.Context) {
	r.spawnTracked(func() { r.LazyRepair(ctx) })
}

// Close joins every goroutine spawned via spawnTracked (LazyRepairAsync). Call after stopping the dispatch loops and PeerDelivery,
// before store.Close() — a tracked goroutine racing a closed SQLite store would
// panic or error mid-write.
func (r *Registry) Close() {
	r.closeMu.Lock()
	r.closed = true
	r.closeMu.Unlock()
	r.wg.Wait()
	r.persistMappings(context.Background())
}

// claimMatchesIdentity reports whether a claimed peer_id may be reused for an
// incoming registration: same backend, and a compatible path (a path matches
// when either side is unset, mirroring the Python guard). Same rule for a live
// peer and a persisted mapping.
func claimMatchesIdentity(existingBackend proto.AgentType, existingPath string, claimBackend proto.AgentType, claimPath string) bool {
	sameBackend := existingBackend == claimBackend
	samePath := existingPath == "" || claimPath == "" || existingPath == claimPath
	return sameBackend && samePath
}

// processScopedBackends run one agent per OS process, so the agent pid alone
// identifies the runtime. Bridges that host many sessions in one process
// (OpenCode, Pi, Codex App Server) are session-scoped: same pid, distinct
// runtime_session_id, distinct peers.
var processScopedBackends = map[proto.AgentType]bool{proto.AgentClaudeCode: true}

// liveRuntimeHolderLocked returns the non-retired peer already registered for
// the claimant's live process, or nil. Same machine, same backend, same pid,
// compatible path; session-scoped backends also require matching runtime
// session ids when both sides carry one. Must hold r.mu.
func (r *Registry) liveRuntimeHolderLocked(params AllocateParams, claimPath string) *peerState {
	if params.AgentPID == nil || *params.AgentPID <= 0 {
		return nil
	}
	incomingSession := runtimeSessionID(params.Metadata)
	var holder *peerState
	for _, ps := range r.peers {
		p := ps.peer
		if ps.state == StateRetired || p.AgentPID == nil || *p.AgentPID != *params.AgentPID || p.Backend != params.Backend {
			continue
		}
		if params.Machine != "" && p.Machine != "" && params.Machine != "unknown" && p.Machine != "unknown" && p.Machine != params.Machine {
			continue
		}
		if !claimMatchesIdentity(p.Backend, p.Path, params.Backend, claimPath) {
			continue
		}
		if !processScopedBackends[params.Backend] {
			// Session-scoped: the pid is shared by every session the bridge hosts,
			// so only an exact session match identifies the runtime. A registration
			// without a session id (ws reconnect) defers to its claimed peer_id.
			if incomingSession == "" || runtimeSessionID(p.Metadata) != incomingSession {
				continue
			}
		}
		if holder == nil || runtimeHolderPreferred(ps, holder) {
			holder = ps
		}
	}
	return holder
}

func runtimeHolderPreferred(candidate, current *peerState) bool {
	candidateLive := candidate.state != StateOffline
	currentLive := current.state != StateOffline
	if candidateLive != currentLive {
		return candidateLive
	}
	if lastSeenAfter(candidate.peer, current.peer) {
		return true
	}
	if lastSeenAfter(current.peer, candidate.peer) {
		return false
	}
	return candidate.peer.PeerID < current.peer.PeerID
}

// WithProcessProbe injects the ps/tmux probe the destructive pane-claim proof
// uses. Optional: a nil probe makes the proof "let through" on the can't-decide
// path (the Python best-effort default), but production should wire it.
func (r *Registry) WithProcessProbe(p ProcessProbe) { r.proc = p }

// WithSessionIndex injects the durable runtime-session index registration
// consults before the name tuple. Optional: nil keeps tuple-only reclaim.
func (r *Registry) WithSessionIndex(s SessionIndex) { r.sessions = s }

// recentlySeen reports whether a peer's LastSeen is within heartbeat tolerance.
func recentlySeen(p *proto.Peer, now time.Time) bool {
	return p.LastSeen != nil && now.Sub(*p.LastSeen) <= paneHeartbeatTolerance
}

// livePaneHolderLocked returns the pane's holder when it is live with a
// verifiably-alive agent process, else nil. "Live" = status Online/Busy, a
// recorded agent_pid still running, and either heartbeat-fresh or transport-
// connected. A holder whose agent is gone is the legitimate pane-reuse case.
// Must hold r.mu.
func (r *Registry) livePaneHolderLocked(pane proto.Pane, now time.Time) *peerState {
	for _, ps := range r.peers {
		if !r.holdsPaneLocked(ps, pane) {
			continue
		}
		if ps.peer.Status != proto.StatusOnline && ps.peer.Status != proto.StatusBusy {
			continue
		}
		if ps.peer.AgentPID == nil || !r.pidAliveLocked(*ps.peer.AgentPID) {
			continue
		}
		connected := r.transport != nil && r.transport.IsConnected(ps.peer.PeerID)
		if recentlySeen(ps.peer, now) || connected {
			return ps
		}
	}
	return nil
}

// isFreshOrchestratorPaneLocked returns the live orchestrator holding paneID, or
// nil. Used to make orchestrator pane ownership sticky against displacement by a
// temporary same-pane peer. Must hold r.mu.
func (r *Registry) isFreshOrchestratorPaneLocked(pane proto.Pane, now time.Time) *peerState {
	for _, ps := range r.peers {
		if !r.holdsPaneLocked(ps, pane) {
			continue
		}
		if ps.peer.Role != proto.RoleOrchestrator {
			continue
		}
		if ps.peer.Status != proto.StatusOnline && ps.peer.Status != proto.StatusBusy {
			continue
		}
		if recentlySeen(ps.peer, now) {
			return ps
		}
	}
	return nil
}

// paneClaimProvenLocked decides whether a fresh claim may displace a live pane
// holder. Env inheritance is not proof: proof requires the claimant's agent
// process to actually run in the pane — it is the holder's own agent, or its
// ancestor chain reaches the pane root pid without passing through the holder's
// agent. Probes are best-effort; an inconclusive probe (or a claimant that
// reported no agent_pid) lets the claim through. Must hold r.mu.
func (r *Registry) paneClaimProvenLocked(paneID string, holder *proto.Peer, claimantPID *int) (bool, string) {
	if claimantPID == nil {
		return true, ""
	}
	if holder.AgentPID != nil && *claimantPID == *holder.AgentPID {
		return true, ""
	}
	if r.proc == nil {
		return true, ""
	}
	ancestors, ok := r.proc.Ancestors(*claimantPID)
	if !ok {
		return true, ""
	}
	if holder.AgentPID != nil {
		if _, isSubprocess := ancestors[*holder.AgentPID]; isSubprocess {
			return false, fmt.Sprintf("claimant agent_pid=%d is a subprocess of the live holder's agent_pid=%d", *claimantPID, *holder.AgentPID)
		}
	}
	paneRoot, ok := r.proc.PaneRootPID(paneID)
	if !ok {
		return true, ""
	}
	if *claimantPID == paneRoot {
		return true, ""
	}
	if _, inTree := ancestors[paneRoot]; inTree {
		return true, ""
	}
	return false, fmt.Sprintf("claimant agent_pid=%d is not in pane %s's process tree (pane_pid=%d)", *claimantPID, paneID, paneRoot)
}

// releasePaneLocked clears paneID from any peer that holds it (except newID) and
// drives that peer OFFLINE through the FSM — losing the pane means its ws-hook is
// no longer the live owner. A fresh orchestrator is never flipped or detached:
// pane ownership is sticky for it. Must hold r.mu. Mirrors PeerRegistry._release_pane.
func (r *Registry) releasePaneLocked(ctx context.Context, pane proto.Pane, newID proto.PeerID, now time.Time) {
	paneID := pane.ID
	for sid, ps := range r.peers {
		if sid == newID || !r.holdsPaneLocked(ps, pane) {
			continue
		}
		isFreshOrch := ps.peer.Role == proto.RoleOrchestrator &&
			(ps.peer.Status == proto.StatusOnline || ps.peer.Status == proto.StatusBusy) &&
			recentlySeen(ps.peer, now)
		if isFreshOrch {
			log.Printf("repowire: _release_pane preserving fresh orchestrator %s (%s) on pane %s", ps.peer.DisplayName, ps.peer.PeerID, paneID)
			continue
		}
		next, err := Apply(ps.state, EventPaneDisplaced)
		if err != nil {
			r.emitContradictionLocked(ctx, ps.peer.PeerID, ps.peer.DisplayName, ps.state, EventPaneDisplaced)
			continue
		}
		ps.state = next
		if status, ok := next.ToStatus(); ok {
			ps.peer.Status = status
		}
		ps.peer.PaneID = nil
		ps.peer.TmuxSocket = nil
		ps.peer.LastSeen = &now
		r.appendEvent(ctx, Event{Type: "peer_offline", Timestamp: now, PeerID: ps.peer.PeerID, PeerName: ps.peer.DisplayName, SessionID: ps.peer.PeerID,
			Payload: withPeerStatus(map[string]any{"reason": "pane_displaced", "pane_id": paneID, "new_peer_id": string(newID)}, ps.peer)})
	}
}

// buildDisplayName derives the addressing name, auto-suffixing past distinct
// LIVE peers that already hold the candidate (mirrors PeerRegistry.
// _build_display_name). Format: {folder}-{backend}, then {folder}-{N}-{backend}
// for N=2,3,… A candidate held only by an Offline peer (or by the same runtime
// session) is NOT suffixed — that peer is a clean-takeover/reconnect target and
// the base name is reclaimed by reclaimByTupleLocked / the ClaimedPeerID
// path. Without this loop two live peers on the same path collide on one
// display_name and ask/notify addressing becomes ambiguous. strict (a freshly
// minted id) treats every holder, offline peer or durable mapping, as a
// blocker. Must hold lock.
func (r *Registry) buildDisplayName(params AllocateParams, strict bool) proto.DisplayName {
	folder := nameFolder(params)
	base := string(baseDisplayName(params))
	preferred := params.PreferredDisplayName != nil && *params.PreferredDisplayName != ""
	incomingSession := runtimeSessionID(params.Metadata)

	candidate := base
	for suffix := 2; ; suffix++ {
		if strict {
			if !r.nameHeldLocked(proto.DisplayName(candidate), params.Circle) {
				return proto.DisplayName(candidate)
			}
		} else {
			var blocker *peerState
			for _, ps := range r.peers {
				if ps.peer.DisplayName == proto.DisplayName(candidate) && ps.peer.Circle == params.Circle {
					blocker = ps
					break
				}
			}
			if blocker == nil {
				return proto.DisplayName(candidate)
			}
			// Same logical peer reconnecting (matching runtime session, not a
			// fork run by another live process) or a dead peer holding the name:
			// keep the base name. Identity reuse is decided by the caller; a mint
			// recomputes strictly.
			sameSession := incomingSession != "" && runtimeSessionID(blocker.peer.Metadata) == incomingSession &&
				!r.liveElsewhereLocked(blocker, params)
			if sameSession || blocker.state == StateOffline {
				return proto.DisplayName(candidate)
			}
		}
		// Held by a distinct live peer — try the next suffix.
		if preferred {
			candidate = fmt.Sprintf("%s-%d", base, suffix)
		} else {
			candidate = fmt.Sprintf("%s-%d-%s", folder, suffix, params.Backend)
		}
	}
}

// nameFolder is the folder part of a derived display name.
func nameFolder(params AllocateParams) string {
	if params.Path != nil && *params.Path != "" {
		return baseFolder(*params.Path)
	}
	return "peer"
}

// baseDisplayName is the name a registration proposes before any suffix: the
// preferred name when given, else {folder}-{backend}.
func baseDisplayName(params AllocateParams) proto.DisplayName {
	if params.PreferredDisplayName != nil && *params.PreferredDisplayName != "" {
		return *params.PreferredDisplayName
	}
	return proto.DisplayName(fmt.Sprintf("%s-%s", nameFolder(params), params.Backend))
}

// runtimeSessionID extracts the runtime (hook) session id from a peer's
// metadata. Mirrors PeerRegistry._runtime_session_id: two peers can't share a
// runtime session (except transiently during a fork), so it is a stable
// reconnect identity for name reclaim.
func runtimeSessionID(metadata map[string]any) string {
	if metadata == nil {
		return ""
	}
	for _, key := range []string{"hook_session_id", "runtime_session_id", "session_id"} {
		if v, ok := metadata[key].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// nameHeldLocked reports whether any peer or durable mapping in circle holds
// name. Must hold r.mu.
func (r *Registry) nameHeldLocked(name proto.DisplayName, circle string) bool {
	for _, ps := range r.peers {
		if ps.peer.DisplayName == name && ps.peer.Circle == circle {
			return true
		}
	}
	for _, m := range r.mappings {
		if m.DisplayName == name && m.Circle == circle {
			return true
		}
	}
	return false
}

// liveElsewhereLocked reports whether ps's agent is another running process:
// the registrant is a fork or a concurrent sibling, never a reconnect of ps.
// The process is probed whatever the record's state, since Offline also
// means a pane handoff, a WebSocket drop, or a daemon restart with the agent
// still running. Must hold r.mu.
func (r *Registry) liveElsewhereLocked(ps *peerState, params AllocateParams) bool {
	if ps == nil || ps.peer.AgentPID == nil {
		return false
	}
	if params.AgentPID != nil && *params.AgentPID == *ps.peer.AgentPID {
		return false
	}
	return r.pidAliveLocked(*ps.peer.AgentPID)
}

// sessionBoundPeerLocked returns the peer the registrant's runtime session is
// bound to in the durable session index, when that identity is still the same
// one: same backend, compatible path, not hard-retired, not live in another
// process (a fork shares its parent's session id briefly), and, for
// session-scoped backends, not since moved on to another session (older
// bindings can point several threads at one peer). It returns the bound
// peer and "" when the binding holds; otherwise why not, with the bound peer
// when there is one. Must hold r.mu.
func (r *Registry) sessionBoundPeerLocked(ctx context.Context, params AllocateParams, claimPath string) (proto.PeerID, string) {
	session := runtimeSessionID(params.Metadata)
	switch {
	case session == "":
		return "", "no_runtime_session"
	case r.sessions == nil:
		return "", "no_session_index"
	}
	id, boundPath, err := r.sessions.PeerForRuntimeSession(ctx, params.Backend, session)
	if err != nil {
		log.Printf("repowire: session binding lookup for %s session %s failed: %v", params.Backend, session, err)
		return "", "binding_lookup_failed"
	}
	if id == "" {
		return "", "session_not_bound"
	}
	if !claimMatchesIdentity(params.Backend, boundPath, params.Backend, claimPath) {
		return id, "bound_path_mismatch"
	}
	if retirement, ok := r.retired[id]; ok && retirement.Hard {
		return id, "hard_retired"
	}
	if r.otherSessionLocked(ctx, params, id) {
		return id, "bound_peer_runs_another_session"
	}
	if ps, ok := r.peers[id]; ok {
		if !claimMatchesIdentity(ps.peer.Backend, ps.peer.Path, params.Backend, claimPath) {
			return id, "bound_peer_backend_or_path_mismatch"
		}
		if r.liveElsewhereLocked(ps, params) {
			log.Printf("repowire: session %s is bound to %s, live in pid %d; registering the fork separately",
				session, id, *ps.peer.AgentPID)
			return id, "fork_live_in_another_process"
		}
	}
	return id, ""
}

// placeholderYieldsLocked handles a by-hand resume (#474). The MCP stdio
// proxy can register a runtime by pid before its SessionStart hook does, and
// it knows no session id, so it mints a peer for a process whose session is
// already bound to an offline peer. When the session's registration arrives,
// the pid holder is that placeholder: it carries no runtime session, while the
// session is bound to another peer. The bound peer takes the process back, and
// the placeholder is dissolved: removed and closed for good, so its cached
// certificate cannot revive it. A holder that already carries a session keeps
// the process (a /clear stays on one peer). Asks the placeholder sent or held
// are not handed on: it exists only from the proxy's first request
// (initialize) until SessionStart, a startup window. Its settings rows go with
// the hard close (Store.Retire). Must hold r.mu.
func (r *Registry) placeholderYieldsLocked(ctx context.Context, params AllocateParams, holder *peerState, claimPath string) (proto.PeerID, bool) {
	if runtimeSessionID(params.Metadata) == "" || runtimeSessionID(holder.peer.Metadata) != "" {
		return "", false
	}
	bound, why := r.sessionBoundPeerLocked(ctx, params, claimPath)
	if bound == "" || why != "" || bound == holder.peer.PeerID {
		return "", false
	}
	placeholder := holder.peer.PeerID
	r.noteLocked(stepRuntimePID, "yielded", placeholder, "placeholder_without_session")
	log.Printf("repowire: runtime pid %d registered as %s (%s) before its session; session %s is bound to %s, which takes it back",
		*params.AgentPID, holder.peer.DisplayName, placeholder, runtimeSessionID(params.Metadata), bound)
	delete(r.peers, placeholder)
	delete(r.mappings, placeholder)
	r.clearAllContradictions(placeholder)
	r.retireLocked(ctx, placeholder, true)
	if err := r.store.DeleteMapping(ctx, placeholder); err != nil {
		log.Printf("repowire: delete mapping for dissolved placeholder %s: %v", placeholder, err)
	}
	r.appendEvent(ctx, Event{Type: "runtime_placeholder_dissolved", Timestamp: time.Now().UTC(), PeerID: bound, SessionID: bound,
		Payload: map[string]any{"placeholder_peer_id": string(placeholder), "placeholder_name": string(holder.peer.DisplayName), "agent_pid": *params.AgentPID}})
	if r.transport != nil {
		// Off the lock: closing a socket can call back into the registry.
		go func() { _ = r.transport.Close(placeholder) }()
	}
	return bound, true
}

// otherSessionLocked reports whether candidate is known to run a different
// runtime session than the registrant. Only session-scoped backends (one
// bridge hosting many threads) refuse on it: there a session is the identity,
// while a Claude process keeps its peer across /clear. Must hold r.mu.
func (r *Registry) otherSessionLocked(ctx context.Context, params AllocateParams, candidate proto.PeerID) bool {
	incoming := runtimeSessionID(params.Metadata)
	if processScopedBackends[params.Backend] || incoming == "" {
		return false
	}
	known := ""
	if ps, ok := r.peers[candidate]; ok {
		known = runtimeSessionID(ps.peer.Metadata)
	}
	if known == "" && r.sessions != nil {
		var err error
		if known, err = r.sessions.RuntimeSessionOf(ctx, candidate); err != nil {
			log.Printf("repowire: session lookup for %s failed: %v", candidate, err)
		}
	}
	return known != "" && known != incoming
}

// reclaimByTupleLocked returns the one identity a registrant with no usable
// peer_id claim or session binding may take over by display name, circle,
// backend, and compatible path: an offline peer, else a durable mapping.
// Retired candidates (lifted only by the claim guard or a session binding),
// candidates known to run another session (session-scoped backends), and
// candidates live in another process are skipped. When more than one remains it returns them
// all and no id: the tuple cannot tell which runtime this is. Must hold r.mu.
// Every same-name candidate it passes over is noted with the reason.
func (r *Registry) reclaimByTupleLocked(ctx context.Context, params AllocateParams, name proto.DisplayName, claimPath string) (proto.PeerID, []proto.PeerID) {
	var offline []proto.PeerID
	for _, id := range slices.Sorted(maps.Keys(r.peers)) {
		ps := r.peers[id]
		if ps.state != StateOffline || ps.peer.DisplayName != name || ps.peer.Circle != params.Circle {
			continue
		}
		if why := r.tupleRejectionLocked(ctx, params, id, ps.peer.Backend, ps.peer.Path, claimPath); why != "" {
			r.noteLocked(stepNameTuple, "rejected", id, why)
			continue
		}
		offline = append(offline, id)
	}
	if len(offline) > 0 {
		return r.uniqueTupleCandidateLocked(offline, "offline_peer")
	}
	var mapped []proto.PeerID
	for _, id := range slices.Sorted(maps.Keys(r.mappings)) {
		m := r.mappings[id]
		if m.DisplayName != name || m.Circle != params.Circle {
			continue
		}
		mappingPath := ""
		if m.Path != nil {
			mappingPath = *m.Path
		}
		// A retired mapping is passed over before any process or session probe.
		var why string
		switch {
		case !claimMatchesIdentity(m.Backend, mappingPath, params.Backend, claimPath):
			why = "backend_or_path_mismatch"
		case r.isRetiredLocked(id):
			why = "retired"
		default:
			why = r.tupleRejectionLocked(ctx, params, id, m.Backend, mappingPath, claimPath)
		}
		if why != "" {
			r.noteLocked(stepNameTuple, "rejected", id, why)
			continue
		}
		mapped = append(mapped, id)
	}
	return r.uniqueTupleCandidateLocked(mapped, "durable_mapping")
}

// tupleRejectionLocked is why a same-name candidate may not be reclaimed by
// the tuple, or "". Must hold r.mu.
func (r *Registry) tupleRejectionLocked(ctx context.Context, params AllocateParams, id proto.PeerID, backend proto.AgentType, path, claimPath string) string {
	switch {
	case !claimMatchesIdentity(backend, path, params.Backend, claimPath):
		return "backend_or_path_mismatch"
	case r.liveElsewhereLocked(r.peers[id], params):
		return "fork_live_in_another_process"
	case r.otherSessionLocked(ctx, params, id):
		return "runs_another_session"
	}
	return ""
}

// uniqueTupleCandidateLocked is uniqueCandidate, noted: the one candidate is
// selected, several are ambiguous, none skips the step. Must hold r.mu.
func (r *Registry) uniqueTupleCandidateLocked(ids []proto.PeerID, kind string) (proto.PeerID, []proto.PeerID) {
	id, ambiguous := uniqueCandidate(ids)
	switch {
	case id != "":
		r.noteLocked(stepNameTuple, "selected", id, kind)
	case len(ambiguous) > 0:
		r.noteLocked(stepNameTuple, "ambiguous", "", "several_"+kind+"s", ambiguous...)
	default:
		r.noteLocked(stepNameTuple, "skipped", "", "no_candidate")
	}
	return id, ambiguous
}

func (r *Registry) isRetiredLocked(id proto.PeerID) bool {
	_, retired := r.retired[id]
	return retired
}

func uniqueCandidate(ids []proto.PeerID) (proto.PeerID, []proto.PeerID) {
	if len(ids) == 1 {
		return ids[0], nil
	}
	slices.Sort(ids)
	return "", ids
}

// MarkOffline drives the peer offline. terminal=true retires the identity, severs
// its transport, and records the retirement so an orphan ws-hook cannot
// resurrect it. Returns the number of cancelled queries (via OnOffline).
func (r *Registry) MarkOffline(ctx context.Context, id proto.PeerID, terminal bool) (int, error) {
	return r.MarkOfflineWithReason(ctx, id, terminal, "terminal_offline")
}

// MarkOfflineWithReason is MarkOffline with a truthful terminal cause for
// lifecycle observers. Non-terminal callers may pass an empty reason.
func (r *Registry) MarkOfflineWithReason(ctx context.Context, id proto.PeerID, terminal bool, reason string) (int, error) {
	return r.markOffline(ctx, id, terminal, reason, false, nil)
}

// SocketDetached drives the peer offline because its socket of generation gen
// ended. It does nothing when a newer socket is attached, or a connect has
// registered the peer and is about to attach one: the peer is that socket's.
func (r *Registry) SocketDetached(ctx context.Context, id proto.PeerID, gen uint64) {
	_, _ = r.markOffline(ctx, id, false, "", false, func(ps *peerState) bool {
		return ps.attaching || ps.superseded(gen)
	})
}

// ClosePeer is the explicit operator-close transition. Unlike a normal
// terminal offline, its durable tombstone rejects reconnect even when the old
// runtime PID remains alive (notably the pane-less Codex App Server bridge).
func (r *Registry) ClosePeer(ctx context.Context, id proto.PeerID, reason string) (int, error) {
	return r.markOffline(ctx, id, true, reason, true, nil)
}

// markOffline changes nothing when keep, called with the lock held, says so.
func (r *Registry) markOffline(ctx context.Context, id proto.PeerID, terminal bool, reason string, hardRetire bool, keep func(*peerState) bool) (int, error) {
	r.mu.Lock()
	ps, ok := r.peers[id]
	if !ok {
		// Terminal offline for an id already evicted must still retire it, or the
		// orphan it came from could re-register through a persisted mapping.
		if terminal {
			r.retireLocked(ctx, id, hardRetire)
		}
		r.mu.Unlock()
		return 0, nil
	}
	if keep != nil && keep(ps) {
		r.mu.Unlock()
		return 0, nil
	}

	event := EventTransportDisconnect
	if terminal {
		event = EventTerminalOffline
	}
	next, err := Apply(ps.state, event)
	if err != nil {
		r.emitContradiction(ctx, id, ps.peer.DisplayName, ps.state, event)
		if terminal {
			// Already retired: the FSM has nowhere to go, but an operator close
			// must still harden the retirement it finds.
			r.retireLocked(ctx, id, hardRetire)
		}
		r.mu.Unlock()
		return 0, nil // fail loud (event emitted), leave state unchanged
	}
	now := time.Now().UTC()
	ps.state = next
	if status, ok := next.ToStatus(); ok {
		ps.peer.Status = status
	}
	ps.peer.LastSeen = &now

	if terminal {
		r.retireLocked(ctx, id, hardRetire)
	}
	name := ps.peer.DisplayName
	r.mu.Unlock()

	if terminal && r.transport != nil {
		_ = r.transport.Close(id)
	}
	evType := "peer_offline"
	r.appendEvent(ctx, Event{Type: evType, Timestamp: now, PeerID: id, PeerName: name, SessionID: id})

	cancelled := 0
	if r.OnOffline != nil {
		r.OnOffline(id)
	}
	if terminal && r.OnTerminalOffline != nil {
		r.OnTerminalOffline(id, reason)
	}
	return cancelled, nil
}

// UpdateStatus applies a wire status frame through the FSM (e.g. a Stop hook
// reporting Online, a UserPromptSubmit reporting Busy). The status frame names a
// target PeerStatus; we translate it to the matching lifecycle event so illegal
// moves still fail loud.
func (r *Registry) UpdateStatus(ctx context.Context, id proto.PeerID, status proto.PeerStatus) error {
	_, err := r.updateStatus(ctx, id, 0, status)
	return err
}

// updateStatus applies a status and records peer_status, carrying the peer's
// turn state, reporting whether it recorded one. gen is as in
// ReportSocketStatus.
func (r *Registry) updateStatus(ctx context.Context, id proto.PeerID, gen uint64, status proto.PeerStatus) (bool, error) {
	r.mu.Lock()
	ps, ok := r.peers[id]
	if !ok {
		r.mu.Unlock()
		return false, nil
	}
	if ps.superseded(gen) {
		r.mu.Unlock()
		return false, ErrSupersededSocket
	}
	event, ok := statusToEvent(status)
	if !ok {
		r.mu.Unlock()
		return false, nil
	}
	next, err := Apply(ps.state, event)
	if err != nil {
		r.emitContradiction(ctx, id, ps.peer.DisplayName, ps.state, event)
		r.mu.Unlock()
		return false, nil
	}
	now := time.Now().UTC()
	ps.state = next
	if s, ok := next.ToStatus(); ok {
		ps.peer.Status = s
	}
	ps.peer.LastSeen = &now
	name, turn := ps.peer.DisplayName, ps.peer.TurnState
	r.mu.Unlock()

	r.appendEvent(ctx, Event{Type: "peer_status", Timestamp: now, PeerID: id, PeerName: name, SessionID: id, Payload: statusPayload(string(status), turn)})
	return true, nil
}

// SocketAttached ends the attaching window AllocateAndRegister opened for a
// WebSocket connect: the socket is live now, so lazy repair judges the peer
// by it again. gen is the socket's generation; from here on ReportSocketStatus
// refuses a report from an older one, and SocketDetached ignores its end.
func (r *Registry) SocketAttached(id proto.PeerID, gen uint64) {
	r.mu.Lock()
	if ps, ok := r.peers[id]; ok {
		ps.attaching = false
		ps.socketGen = max(ps.socketGen, gen) // two connects may get here out of order
	}
	r.mu.Unlock()
}

// superseded reports whether a newer socket than the one of generation gen is
// attached. A report that came from no socket has generation 0 and never is.
func (ps *peerState) superseded(gen uint64) bool {
	return gen != 0 && gen < ps.socketGen
}

// Attaching reports whether a WebSocket connect registered the peer and has
// not attached its socket yet.
func (r *Registry) Attaching(id proto.PeerID) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ps, ok := r.peers[id]
	return ok && ps.attaching
}

// statusToEvent maps a desired wire status onto the lifecycle event that reaches
// it from a live state. online->Stop (Busy->Online or Online->Online),
// busy->UserPromptSubmit, offline->TransportDisconnect.
func statusToEvent(status proto.PeerStatus) (LifecycleEvent, bool) {
	switch status {
	case proto.StatusOnline:
		return EventStop, true
	case proto.StatusBusy:
		return EventUserPromptSubmit, true
	case proto.StatusOffline:
		return EventTransportDisconnect, true
	}
	return "", false
}

// UpdateTurnState updates per-turn progress (orthogonal to lifecycle status)
// and reports whether it changed. It records no event; ReportStatus does.
func (r *Registry) UpdateTurnState(ctx context.Context, id proto.PeerID, ts proto.TurnState) bool {
	changed, _ := r.updateTurnState(id, 0, ts)
	return changed
}

// updateTurnState is UpdateTurnState for a report from the socket of
// generation gen, as in ReportSocketStatus.
func (r *Registry) updateTurnState(id proto.PeerID, gen uint64, ts proto.TurnState) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ps, ok := r.peers[id]
	if !ok {
		return false, nil
	}
	if ps.superseded(gen) {
		return false, ErrSupersededSocket
	}
	changed := ps.peer.TurnState != ts
	ps.peer.TurnState = ts
	now := time.Now().UTC()
	ps.peer.LastSeen = &now
	return changed, nil
}

// ReportStatus applies a runtime's report (a session update or a status
// frame): its turn state first, then its status, so the one peer_status it
// records carries both (#865: a surface applies the event in place instead of
// rereading every peer). A turn state that changed with no status records one
// too, with the status the peer has.
func (r *Registry) ReportStatus(ctx context.Context, id proto.PeerID, status *proto.PeerStatus, ts *proto.TurnState) error {
	return r.ReportSocketStatus(ctx, id, 0, status, ts)
}

// ReportSocketStatus is ReportStatus for a report read from the peer's socket
// of generation gen (0: not from a socket). Once a newer socket is attached it
// changes nothing and returns ErrSupersededSocket. That is checked under the
// lock of each write, so a stale report cannot land on top of what the
// replacement reported (#1371).
func (r *Registry) ReportSocketStatus(ctx context.Context, id proto.PeerID, gen uint64, status *proto.PeerStatus, ts *proto.TurnState) error {
	turnChanged := false
	if ts != nil {
		var err error
		if turnChanged, err = r.updateTurnState(id, gen, *ts); err != nil {
			return err
		}
	}
	if status != nil {
		recorded, err := r.updateStatus(ctx, id, gen, *status)
		if err != nil || recorded {
			return err
		}
	}
	if !turnChanged {
		return nil
	}
	r.mu.Lock()
	ps, ok := r.peers[id]
	if !ok {
		r.mu.Unlock()
		return nil
	}
	name, now := ps.peer.DisplayName, time.Now().UTC()
	payload := statusPayload(string(ps.peer.Status), ps.peer.TurnState)
	r.mu.Unlock()
	r.appendEvent(ctx, Event{Type: "peer_status", Timestamp: now, PeerID: id, PeerName: name, SessionID: id, Payload: payload})
	return nil
}

// withPeerStatus adds the peer's status and, when it has one, its turn state
// to an event's payload, so a surface patches the peer from the event rather
// than rereading /peers (#865). Called with the registry lock held.
func withPeerStatus(payload map[string]any, p *proto.Peer) map[string]any {
	if payload == nil {
		payload = map[string]any{}
	}
	if p == nil {
		return payload
	}
	if p.Status != "" {
		payload["status"] = string(p.Status)
	}
	if p.TurnState != "" {
		payload["turn_state"] = string(p.TurnState)
	}
	return payload
}

// statusPayload is a peer_status event's payload: the status, and the turn
// state when the peer has one.
func statusPayload(status string, turn proto.TurnState) map[string]any {
	payload := map[string]any{"status": status}
	if turn != "" {
		payload["turn_state"] = string(turn)
	}
	return payload
}

// SetCircle moves a peer between circles, keeping the durable mapping in sync —
// the stale-mapping bug fix: peer AND mapping under one lock.
func (r *Registry) SetCircle(ctx context.Context, id proto.PeerID, circle string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ps, ok := r.peers[id]
	if !ok {
		return
	}
	ps.peer.Circle = circle
	if m, ok := r.mappings[id]; ok {
		m.Circle = circle
		m.UpdatedAt = time.Now().UTC()
		r.markMappingsDirtyLocked()
	}
}

// UpdateTmuxSession refreshes the peer's runtime tmux locator after a rename.
func (r *Registry) UpdateTmuxSession(ctx context.Context, id proto.PeerID, tmuxSession string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ps, ok := r.peers[id]; ok {
		ps.peer.TmuxSession = &tmuxSession
	}
}

// UpdateDisplayName renames a peer in place, preserving PeerID and keeping the
// mapping in sync. Evicts Offline ghosts holding the same name in the circle;
// returns false if a live peer already holds the name or it is reserved for
// the human.
func (r *Registry) UpdateDisplayName(ctx context.Context, id proto.PeerID, name proto.DisplayName) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ps, ok := r.peers[id]
	if !ok {
		return false, nil
	}
	return r.renameLocked(ctx, ps, name), nil
}

// nativeNameKey is the metadata key holding the last session name the runtime
// reported, so a report that did not change is not re-derived.
const nativeNameKey = "native_name"

// NativeName is the session name the peer's runtime last reported, as
// written, or "" when it reported none. The display name is derived from it.
func NativeName(p *proto.Peer) string {
	if p == nil || p.Metadata == nil {
		return ""
	}
	name, _ := p.Metadata[nativeNameKey].(string)
	return name
}

// humanSurfaceNames are the addresses agents are told speak for the human
// (@dashboard, @telegram, @slack). No peer is renamed to one of them, nor to
// "human" or the human peer's own name (see reservedNameLocked), so an agent
// can never read as the human or shadow its alias.
var humanSurfaceNames = map[proto.DisplayName]bool{"dashboard": true, "telegram": true, "slack": true}

// reservedNameLocked reports whether name speaks for the human: a surface
// alias, "human", or the human peer's own name. The bridges and the human
// peer register under these names; nothing is renamed to one. Must hold r.mu.
func (r *Registry) reservedNameLocked(name proto.DisplayName) bool {
	if humanSurfaceNames[name] || name == "human" {
		return true
	}
	if ps, ok := r.peers[r.human]; ok && r.human != "" && ps.peer.DisplayName == name {
		return true
	}
	return false
}

// ApplyNativeName makes the runtime's own session name the peer's address: it
// is normalized, suffixed -2, -3, ... past a live holder in the circle or a
// name reserved for the human, and
// renamed in place (peer_id kept). It acts only when the native name differs
// from the last one seen, so runtimes may report it on every turn, and a
// suffixed name is not re-derived. Returns the peer's display name; ok is false
// when the peer is unknown.
func (r *Registry) ApplyNativeName(ctx context.Context, id proto.PeerID, native string) (proto.DisplayName, bool) {
	native = strings.TrimSpace(native)
	r.mu.Lock()
	defer r.mu.Unlock()
	ps, ok := r.peers[id]
	if !ok {
		return "", false
	}
	if native == "" || ps.peer.Metadata[nativeNameKey] == native {
		return ps.peer.DisplayName, true
	}
	if ps.peer.Metadata == nil {
		ps.peer.Metadata = map[string]any{}
	}
	ps.peer.Metadata[nativeNameKey] = native
	was := ps.peer.DisplayName
	base := NormalizeDisplayName(native)
	name := base
	for suffix := 2; !r.renameLocked(ctx, ps, name); suffix++ {
		name = proto.DisplayName(fmt.Sprintf("%s-%d", base, suffix))
	}
	if name == was {
		// The address stayed, so renameLocked said nothing, yet the label a
		// person reads comes from the native name and has changed ("Fix the
		// login flow" to "Fix: the login flow"). Open rosters refresh on
		// peer_updated.
		r.appendEvent(ctx, Event{Type: "peer_updated", Timestamp: time.Now().UTC(), PeerID: id, PeerName: name, SessionID: id,
			Payload: map[string]any{"native_name": native}})
	}
	return name, true
}

// renameLocked renames ps in place unless the name is reserved for the human
// or a live peer in its circle holds it; offline ghosts holding it are
// evicted. MUST be called with r.mu held.
func (r *Registry) renameLocked(ctx context.Context, ps *peerState, name proto.DisplayName) bool {
	if ps.peer.DisplayName == name {
		return true
	}
	if r.reservedNameLocked(name) {
		return false
	}
	id := ps.peer.PeerID
	var toEvict []proto.PeerID
	for otherID, other := range r.peers {
		if otherID == id || other.peer.DisplayName != name || other.peer.Circle != ps.peer.Circle {
			continue
		}
		if other.state == StateOffline {
			toEvict = append(toEvict, otherID)
		} else {
			return false
		}
	}
	for _, e := range toEvict {
		delete(r.peers, e)
	}
	from := ps.peer.DisplayName
	ps.peer.DisplayName = name
	now := time.Now().UTC()
	if m, ok := r.mappings[id]; ok {
		m.DisplayName = name
		m.UpdatedAt = now
		r.markMappingsDirtyLocked()
	}
	r.appendEvent(ctx, Event{Type: "peer_renamed", Timestamp: now, PeerID: id, PeerName: name, SessionID: id,
		Payload: map[string]any{"old_name": string(from), "new_name": string(name)}})
	return true
}

// clonePeer returns a value-copy snapshot safe to hand to off-lock callers: the
// struct is copied and the Metadata map cloned. Other fields are pointers the
// registry only ever REASSIGNS under r.mu (never mutates in place), so a shallow
// copy of them is a stable snapshot. MUST be called while holding r.mu. Read APIs
// return clones so hub code can't race a concurrent mutator on a live *proto.Peer.
func clonePeer(p *proto.Peer) *proto.Peer {
	if p == nil {
		return nil
	}
	cp := *p
	cp.Metadata = maps.Clone(p.Metadata)
	return &cp
}

// GetPeer returns a peer by PeerID. Routing-sensitive callers MUST hold a
// PeerID; the compiler refuses a DisplayName here.
func (r *Registry) GetPeer(id proto.PeerID) (*proto.Peer, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ps, ok := r.peers[id]
	if !ok {
		return nil, false
	}
	return clonePeer(ps.peer), true
}

// GetPeerByPane returns the peer occupying a tmux pane, or (nil,false). A pane
// is runtime addressing (a tmux %N in one server), not routing identity: the
// lookup walks the peers and matches by holdsPaneLocked. Used by the tmux
// lifecycle hooks, the CLI and the hooks to resolve a pane to its peer. A
// peer whose pane matches exactly wins over one matched without a socket.
func (r *Registry) GetPeerByPane(pane proto.Pane) (*proto.Peer, bool) {
	if pane.ID == "" {
		return nil, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var legacyMatch *peerState
	for _, ps := range r.peers {
		match, legacy := proto.PeerPane(ps.peer).Matches(pane)
		if !match {
			continue
		}
		if !legacy {
			return clonePeer(ps.peer), true
		}
		if legacyMatch == nil {
			legacyMatch = ps
		}
	}
	if legacyMatch == nil {
		return nil, false
	}
	r.noteLegacyPaneLocked(legacyMatch, pane)
	return clonePeer(legacyMatch.peer), true
}

// holdsPaneLocked reports whether ps holds pane (proto.Pane.Matches), and
// logs a match that rested on an unknown socket. Must hold r.mu for writing.
func (r *Registry) holdsPaneLocked(ps *peerState, pane proto.Pane) bool {
	match, legacy := proto.PeerPane(ps.peer).Matches(pane)
	if match && legacy {
		r.noteLegacyPaneLocked(ps, pane)
	}
	return match
}

// noteLegacyPaneLocked logs, once per peer, a pane match that rested on an
// unknown tmux socket: when these stop, unknown can refuse (#1033). Must hold
// r.mu for writing.
func (r *Registry) noteLegacyPaneLocked(ps *peerState, pane proto.Pane) {
	if r.legacyPaneLogged[ps.peer.PeerID] {
		return
	}
	r.legacyPaneLogged[ps.peer.PeerID] = true
	held := proto.PeerPane(ps.peer)
	log.Printf("repowire: pane %s matched %s (%s) by id alone: the tmux socket is unknown (peer %q, lookup %q); legacy pane rule (#1033)",
		pane.ID, ps.peer.DisplayName, ps.peer.PeerID, held.Socket, pane.Socket)
}

// paneOfParams is the pane a registration claims.
func paneOfParams(params AllocateParams) proto.Pane {
	var pane proto.Pane
	if params.PaneID != nil {
		pane.ID = *params.PaneID
	}
	if params.TmuxSocket != nil {
		pane.Socket = *params.TmuxSocket
	}
	return pane
}

// socketIfPane keeps the socket only with a pane: a claimant registered
// pane-less holds no server either.
func socketIfPane(pane, socket *string) *string {
	if pane == nil || *pane == "" {
		return nil
	}
	return socket
}

// LazyRepair is demand-driven maintenance: demote ghosts, reap dangling offline
// peers, persist mappings, prune expired retirements. Debounced to ~1x/30s and
// never run on a timer. All status changes go through Apply; an illegal move
// emits a contradiction and leaves state unchanged.
func (r *Registry) LazyRepair(ctx context.Context) {
	// lastRepair is read AND written only under repairMu, so the debounce is
	// race-free. (An unsynchronized pre-lock peek here raced the write below —
	// the TryLock is cheap enough that the peek bought nothing but a data race.)
	if !r.repairMu.TryLock() {
		return
	}
	defer r.repairMu.Unlock()
	if time.Since(r.lastRepair) < repairDebounce {
		return
	}
	r.lastRepair = time.Now()

	// Pass order mirrors Python lazy_repair. The recovery sweep inside
	// demoteDisconnected runs first (clearing connection contradictions for any
	// peer the transport reports connected), then the demote/repair/evict passes.
	r.demoteDisconnected(ctx)
	r.demoteUnsafeConnectedPeers(ctx)
	r.repairStaleBusyPeers(ctx)
	r.reapDangling(ctx)
	r.evictStalePeers(ctx)
	r.evictExpiredAsks()
	r.persistMappings(ctx)
	r.pruneRetired(ctx)
}

// InProcess reports whether p lives inside the daemon (the human, @jobs):
// its liveness is the daemon's, so it never has a WebSocket and is never
// held to having one (repowire#206).
func InProcess(p *proto.Peer) bool {
	return p != nil && p.Metadata != nil && p.Metadata["in_process"] != nil
}

// demoteDisconnected marks Online/Busy transport-owned peers OFFLINE when they
// have no live WebSocket. Two sub-passes mirror Python:
//
//   - NON-pane peers demote purely on no-WS (their inbound transport is gone).
//   - PANE-backed peers are probed for runtime evidence (agent_pid alive OR tmux
//     pane present); only a peer with NEITHER socket NOR evidence is a dead ghost.
//
// A recovery sweep runs first, clearing connection contradictions for any peer
// the transport reports connected, so a future recurrence re-emits exactly once.
//
// In-process @jobs service peers (metadata["in_process"] != nil) are exempt
// from BOTH sub-passes: their liveness is the daemon itself, not a WebSocket
// (repowire#206).
func (r *Registry) demoteDisconnected(ctx context.Context) {
	if r.transport == nil {
		return
	}

	r.mu.Lock()
	// Recovery: any peer with a live socket clears its connection contradictions.
	for id := range r.peers {
		if r.transport.IsConnected(id) {
			r.clearContradiction(id, ContradictionOnlineButNoWS)
			r.clearContradiction(id, ContradictionAgentPIDDead)
		}
	}
	var candidates []proto.PeerID
	var paneCandidates []*proto.Peer
	for id, ps := range r.peers {
		if ps.state != StateOnline && ps.state != StateBusy {
			continue
		}
		if ps.attaching || r.transport.IsConnected(id) {
			continue
		}
		if InProcess(ps.peer) {
			continue
		}
		if ps.peer.PaneID != nil && *ps.peer.PaneID != "" {
			// Value-copy snapshot: the evidence probe reads these off-lock, so it
			// must not touch the live *proto.Peer (race vs concurrent writers).
			cp := *ps.peer
			paneCandidates = append(paneCandidates, &cp)
		} else {
			candidates = append(candidates, id)
		}
	}
	r.mu.Unlock()

	// Pane-backed sub-pass: probe runtime evidence off the lock; a pane with no
	// evidence joins the demote set.
	evidence, unanswered := r.runtimeEvidenceIDs(paneCandidates)
	paneDead := make(map[proto.PeerID]struct{})
	for _, p := range answered(paneCandidates, unanswered) {
		if _, ok := evidence[p.PeerID]; ok {
			continue
		}
		candidates = append(candidates, p.PeerID)
		paneDead[p.PeerID] = struct{}{}
	}

	now := time.Now().UTC()
	type demoted struct {
		id      proto.PeerID
		name    proto.DisplayName
		reason  string
		payload map[string]any
	}
	var done []demoted
	r.mu.Lock()
	for _, id := range candidates {
		ps, ok := r.peers[id]
		// Re-check under the lock: the evidence probe ran off it, and a peer
		// registered just before this pass may have attached its socket since.
		if !ok || (ps.state != StateOnline && ps.state != StateBusy) || ps.attaching || r.transport.IsConnected(id) {
			continue
		}
		r.emitContradictionCode(ctx, ps.peer, ContradictionOnlineButNoWS, severityError,
			"peer is "+string(ps.peer.Status)+" but has no live WebSocket connection")
		_, isPaneDead := paneDead[id]
		if isPaneDead && ps.peer.AgentPID != nil {
			r.emitContradictionCode(ctx, ps.peer, ContradictionAgentPIDDead, severityError,
				"agent pid has no runtime evidence")
		}
		next, err := Apply(ps.state, EventGhostDemote)
		if err != nil {
			r.emitContradictionLocked(ctx, id, ps.peer.DisplayName, ps.state, EventGhostDemote)
			continue
		}
		ps.state = next
		if s, ok := next.ToStatus(); ok {
			ps.peer.Status = s
		}
		ps.peer.LastSeen = &now
		reason := "no_websocket_no_pane"
		if isPaneDead {
			reason = "no_websocket_no_runtime_evidence"
		}
		done = append(done, demoted{id, ps.peer.DisplayName, reason, withPeerStatus(map[string]any{"reason": reason}, ps.peer)})
	}
	r.mu.Unlock()

	for _, d := range done {
		r.appendEvent(ctx, Event{Type: "peer_offline", Timestamp: now, PeerID: d.id, PeerName: d.name, SessionID: d.id,
			Payload: d.payload})
	}
}

// reapDangling removes Offline peers past the reap TTL, gated on runtime
// evidence (agent_pid liveness + binding evidence via PaneProbe). A peer WITH
// evidence is SPARED and emits offline_peer_still_has_runtime_evidence; a peer
// WITHOUT is reaped: it drives Apply(Offline,Reap)->Retired, records the
// retirement (so an orphan ws-hook cannot resurrect it), severs its transport,
// and forgets its asks.
func (r *Registry) reapDangling(ctx context.Context) {
	rec := r.rec

	r.mu.RLock()
	cutoff := time.Now().UTC().Add(-r.reapTTL)
	var stale []*proto.Peer
	for _, ps := range r.peers {
		if ps.state != StateOffline {
			continue
		}
		if ps.peer.LastSeen == nil || !ps.peer.LastSeen.Before(cutoff) {
			continue
		}
		// Value-copy snapshot: off-lock probe must not read the live peer (race),
		// and the TOCTOU guard below compares this snapshot to the current peer.
		stale = append(stale, clonePeer(ps.peer))
	}
	r.mu.RUnlock()

	r.forgetFreshSpares()
	evidence, unanswered := r.runtimeEvidenceIDs(stale)
	stale = answered(stale, unanswered)

	now := time.Now().UTC()
	type reaped struct {
		id   proto.PeerID
		name proto.DisplayName
	}
	var done []reaped
	var spared []*proto.Peer

	// Re-validate under the second lock (TOCTOU guard): a peer that flipped or
	// got a new runtime in the probe window must survive.
	r.mu.Lock()
	cutoff = time.Now().UTC().Add(-r.reapTTL)
	spared, doomed := r.partitionStaleByEvidenceLocked(stale, cutoff, evidence)
	for _, current := range doomed {
		next, err := Apply(StateOffline, EventReap)
		if err != nil {
			r.emitContradictionLocked(ctx, current.PeerID, current.DisplayName, StateOffline, EventReap)
			continue
		}
		_ = next // peer is being removed; Retired is its terminal state
		name := current.DisplayName
		delete(r.peers, current.PeerID)
		delete(r.mappings, current.PeerID)
		r.clearAllContradictions(current.PeerID)
		r.retired[current.PeerID] = Retirement{At: now}
		done = append(done, reaped{current.PeerID, name})
	}
	r.mu.Unlock()

	for _, peer := range spared {
		if rec.markSpared(peer.PeerID) {
			r.emitOfflineStillHasEvidence(ctx, peer, "offline_ttl_with_runtime_evidence", cutoff, r.reapTTL)
		}
	}
	for _, d := range done {
		rec.clearSpared(d.id)
	}

	for _, d := range done {
		if r.transport != nil {
			_ = r.transport.Close(d.id)
		}
		if rec.asks != nil {
			rec.asks.ForgetPeer(d.id)
		}
		if err := r.store.DeleteMapping(ctx, d.id); err != nil {
			log.Printf("repowire: reap DeleteMapping failed for %s: %v", d.id, err)
		}
		if err := r.store.Retire(ctx, d.id, now, false); err != nil {
			log.Printf("repowire: reap Retire FAILED for %s: %v (orphan may reclaim after restart)", d.id, err)
			r.appendEvent(ctx, Event{Type: "retire_persist_failed", Timestamp: now, PeerID: d.id, SessionID: d.id,
				Payload: map[string]any{"error": err.Error(), "reason": "reap"}})
		}
		r.appendEvent(ctx, Event{Type: "peer_reaped", Timestamp: now, PeerID: d.id, PeerName: d.name, SessionID: d.id,
			Payload: map[string]any{"reason": "offline_ttl"}})
	}
}

func (r *Registry) markMappingsDirtyLocked() {
	r.mappingsDirty = true
	r.mappingsVersion++
}

// persistMappings flushes changed mappings (deferred from mutation time).
func (r *Registry) persistMappings(ctx context.Context) {
	r.mu.RLock()
	if !r.mappingsDirty {
		r.mu.RUnlock()
		return
	}
	version := r.mappingsVersion
	snapshot := make([]*proto.SessionMapping, 0, len(r.mappings))
	for _, m := range r.mappings {
		cp := *m
		snapshot = append(snapshot, &cp)
	}
	r.mu.RUnlock()
	success := true
	for _, m := range snapshot {
		if err := r.store.UpsertMapping(ctx, m); err != nil {
			log.Printf("repowire: mapping flush failed for %s: %v", m.SessionID, err)
			success = false
		}
	}
	if success {
		r.mu.Lock()
		if r.mappingsVersion == version {
			r.mappingsDirty = false
		}
		r.mu.Unlock()
	}
}

// pruneRetired drops retirement records older than the TTL.
func (r *Registry) pruneRetired(ctx context.Context) {
	cutoff := time.Now().UTC().Add(-r.retiredTTL)
	r.mu.Lock()
	var expired []proto.PeerID
	for id, retirement := range r.retired {
		if !retirement.At.After(cutoff) {
			expired = append(expired, id)
		}
	}
	for _, id := range expired {
		delete(r.retired, id)
	}
	r.mu.Unlock()
	for _, id := range expired {
		if err := r.store.Unretire(ctx, id); err != nil {
			log.Printf("repowire: prune Unretire failed for %s: %v", id, err)
		}
	}
}

// --- retirement helpers (must hold lock) ---

func (r *Registry) retireLocked(ctx context.Context, id proto.PeerID, hard bool) {
	hard = hard || r.retired[id].Hard // an operator close is never softened
	at := time.Now().UTC()
	r.retired[id] = Retirement{At: at, Hard: hard}
	if err := r.store.Retire(ctx, id, at, hard); err != nil {
		// Fail loud: the in-memory `retired` set only protects until restart. If
		// this write is lost, an orphan ws-hook can reclaim the id on the next
		// boot via its persisted mapping. Surface it, don't swallow.
		log.Printf("repowire: TERMINAL retire persist FAILED for %s: %v (orphan may reclaim after restart)", id, err)
		r.appendEvent(ctx, Event{Type: "retire_persist_failed", Timestamp: at, PeerID: id, SessionID: id,
			Payload: map[string]any{"error": err.Error()}})
	}
}

func (r *Registry) unretireLocked(ctx context.Context, id proto.PeerID) {
	delete(r.retired, id)
	if err := r.store.Unretire(ctx, id); err != nil {
		log.Printf("repowire: unretire persist failed for %s: %v", id, err)
	}
}

// --- event/contradiction helpers ---

func (r *Registry) appendEvent(ctx context.Context, e Event) {
	e = r.journal(ctx, e)
	// Mirror the durable journal row into the in-memory dashboard window so a
	// GET /events caller (and the SSE catch-up) sees lifecycle events alongside
	// the route-emitted chat_turn/query/response events. The buffer is the live
	// read surface; the store is the durable one.
	r.evlog.appendStructured(e)
	r.observersMu.Lock()
	observers := append([]func(Event){}, r.observers...)
	r.observersMu.Unlock()
	for _, f := range observers {
		f(e)
	}
}

// ObserveEvents calls f with every event the live window receives. f may run
// with the registry lock held, so it must not call back into the registry:
// it hands the event to its own worker.
func (r *Registry) ObserveEvents(f func(Event)) {
	r.observersMu.Lock()
	r.observers = append(r.observers, f)
	r.observersMu.Unlock()
}

// journal writes e to the durable journal only, not the live window: for an
// audit record the dashboard does not show (registration_decision).
func (r *Registry) journal(ctx context.Context, e Event) Event {
	if e.EventID == "" {
		e.EventID = uuid.NewString()
	}
	if err := r.store.AppendEvent(ctx, e); err != nil {
		// Fail loud: durable audit history is lost on error. appendEvent still
		// mirrors to the in-memory window (the live read surface) so the
		// dashboard isn't blinded.
		log.Printf("repowire: append event %q for %s failed: %v", e.Type, e.PeerID, err)
	}
	return e
}

// emitContradiction records a fail-loud peer_contradiction when an illegal
// transition is attempted. Safe to call without the lock held.
func (r *Registry) emitContradiction(ctx context.Context, id proto.PeerID, name proto.DisplayName, from LifecycleState, event LifecycleEvent) {
	r.appendEvent(ctx, Event{
		Type:      "peer_contradiction",
		Timestamp: time.Now().UTC(),
		PeerID:    id,
		PeerName:  name,
		SessionID: id,
		Payload: map[string]any{
			"from_state": string(from),
			"event":      string(event),
			"detail":     "illegal lifecycle transition rejected",
		},
	})
}

// emitContradictionLocked is emitContradiction usable while the lock is held: it
// records the same journal row (AppendEvent does not touch registry state).
func (r *Registry) emitContradictionLocked(ctx context.Context, id proto.PeerID, name proto.DisplayName, from LifecycleState, event LifecycleEvent) {
	r.emitContradiction(ctx, id, name, from, event)
}

// baseFolder returns the trailing path component (the folder name) of a path,
// sanitized for use in a display_name identifier.
func baseFolder(path string) string {
	end := len(path)
	for end > 0 && path[end-1] == '/' {
		end--
	}
	start := end
	for start > 0 && path[start-1] != '/' {
		start--
	}
	if start == end {
		return "peer"
	}
	return sanitizeFolder(path[start:end])
}

// sanitizeFolder makes a folder name safe for a display_name identifier: any
// char outside [a-zA-Z0-9._-] becomes '-', runs of '-' collapse to one, leading/
// trailing '-' are trimmed, empty -> "peer". Mirrors PeerRegistry.
// _sanitize_folder_name so a repo path with spaces or odd chars cannot produce
// an invalid display_name on the wire (clients/routes enforce the identifier rules).
func sanitizeFolder(name string) string {
	var b strings.Builder
	prevDash := false
	for _, c := range name {
		ok := c == '.' || c == '_' || c == '-' ||
			(c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !ok {
			c = '-'
		}
		if c == '-' {
			if prevDash {
				continue
			}
			prevDash = true
		} else {
			prevDash = false
		}
		b.WriteRune(c)
	}
	if out := strings.Trim(b.String(), "-"); out != "" {
		return out
	}
	return "peer"
}

// NormalizeDisplayName turns a human session title into a valid mesh address.
func NormalizeDisplayName(name string) proto.DisplayName {
	name = strings.ToLower(sanitizeFolder(strings.TrimSpace(name)))
	if len(name) > 64 {
		name = strings.Trim(name[:64], "-")
	}
	return proto.DisplayName(name)
}
