package hub

// routes_spawn.go owns the spawn-kill-restart HTTP route group, ported from
// repowire/daemon/routes/spawn.py:
//
//	GET  /spawn/config                    spawn config for UI discovery
//	POST /spawn                           create an agent session in tmux
//	POST /kill-peer                       kill a registered peer by mesh identity
//	POST /peers/{name}/restart            stop + relaunch with resume (peer_restart.go)
//	GET  /peers/{name}/restart            latest restart result
//	DELETE /peers/{name}/restart          cancel an in-flight restart
//	POST /peers/{name}/fork-backend       spawn a sibling on a new backend
//	POST /peers/{name}/rehook             ws-hook recovery (dry-run/report subset)
//
// Identity discipline: every destructive proof keys on peer_id, never
// display_name/path. The _destructive_pane_proof truth table is ported verbatim
// (spawned-set → durable ownership → live pane metadata peer_id match; path alone
// is NEVER proof). Fail loud over silent degrade: no proof → unregister but
// report tmux_killed=null; a tmux kill failure leaves the peer registered and
// 500s so an operator can inspect a possibly-live runtime.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	clienthooks "github.com/repowire/repowire/daemon-go/hooks"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// spawnRegistry is the narrow registry seam the spawn routes need. The concrete
// registry satisfies it; keeping the seam makes route tests hermetic.
type spawnRegistry interface {
	LazyRepair(ctx context.Context)
	// ResolvePeerStrict returns 0/1/N candidates: empty → 404, one → resolved,
	// many → 409 ambiguous (the route lists candidates). NEW on *peer.Registry.
	ResolvePeerStrict(identifier string, circle *string) []*proto.Peer
	AllocateAndRegister(ctx context.Context, p peer.AllocateParams) (proto.PeerID, proto.DisplayName, error)
	GetPeer(id proto.PeerID) (*proto.Peer, bool)
	GetPeerByPane(pane proto.Pane) (*proto.Peer, bool)
	GetAllPeers() []*proto.Peer
	UnregisterPeer(ctx context.Context, identifier string, circle *string) (bool, error)
	ClosePeer(ctx context.Context, id proto.PeerID, reason string) (int, error)
	MarkOffline(ctx context.Context, id proto.PeerID, terminal bool) (int, error)
}

// spawnDeps bundles the spawn route dependencies, wired onto the Hub via
// WithSpawn. nil → the spawn endpoints are not registered.
type spawnDeps struct {
	svc         *service.SpawnService
	reg         spawnRegistry
	asks        *service.AskTracker
	selfMachine string
	boundary    proto.CircleBoundary
	ctx         context.Context
	proc        service.ProcessControl
	restarts    *restartTracker
	// notify overrides restart-report delivery and transportPane the live
	// socket's pane (tests); nil uses the ask deps and the hub transport.
	notify        func(context.Context, service.NotifyParams) error
	transportPane func(proto.PeerID) (string, bool)
}

// WithSpawn attaches the spawn-kill-restart route group. svc owns tmux + ownership;
// reg is the resolve/allocate/unregister seam; asks supplies the quiesce barrier
// for restart; selfMachine is the daemon hostname for the same-host gate.
// Returns the hub for chaining; call before Routes.
func (h *Hub) WithSpawn(svc *service.SpawnService, reg spawnRegistry, asks *service.AskTracker, selfMachine string, boundary proto.CircleBoundary) *Hub {
	if boundary == "" {
		boundary = proto.CircleBoundarySession
	}
	if svc != nil {
		svc.WithCircleBoundary(boundary)
	}
	h.spawn = &spawnDeps{svc: svc, reg: reg, asks: asks, selfMachine: selfMachine, boundary: boundary, ctx: context.Background(),
		proc: service.NewProcessControl(), restarts: &restartTracker{}}
	return h
}

// WithSpawnContext ties asynchronous spawn follow-up to the daemon lifetime.
func (h *Hub) WithSpawnContext(ctx context.Context) *Hub {
	if h.spawn != nil && ctx != nil {
		h.spawn.ctx = ctx
	}
	return h
}

// registerSpawnRoutes wires the spawn handlers behind the shared bearer gate.
// Method-prefixed patterns keep these POSTs distinct from the peer read/lifecycle
// groups on the same /peers/{name} paths.
func (h *Hub) registerSpawnRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /spawn/config", h.requireAuth(h.handleSpawnConfig))
	mux.HandleFunc("POST /spawn", h.requireAuth(h.handleSpawn))
	mux.HandleFunc("POST /kill-peer", h.requireAuth(h.handleKillPeer))
	mux.HandleFunc("POST /peers/{name}/restart", h.requireAuth(h.handleRestartPeer))
	mux.HandleFunc("GET /peers/{name}/restart", h.requireAuth(h.handleRestartStatus))
	mux.HandleFunc("DELETE /peers/{name}/restart", h.requireAuth(h.handleRestartCancel))
	mux.HandleFunc("POST /peers/{name}/fork-backend", h.requireAuth(h.handleForkBackend))
	mux.HandleFunc("POST /peers/{name}/rehook", h.requireAuth(h.handleRehookPeer))
	mux.HandleFunc("POST /peers/rehook", h.requireAuth(h.handleRehookStale))
}

// spawnReady reports whether the spawn deps are wired; 503 otherwise.
func (h *Hub) spawnReady(w http.ResponseWriter) bool {
	if h.spawn == nil || h.spawn.svc == nil || h.spawn.reg == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "spawn not configured")
		return false
	}
	return true
}

// ---------------------------------------------------------------------------
// GET /spawn/config
// ---------------------------------------------------------------------------

// SpawnConfigResponse mirrors spawn.py SpawnConfigResponse.
type SpawnConfigResponse struct {
	Enabled         bool                       `json:"enabled"`
	CircleBoundary  proto.CircleBoundary       `json:"circle_boundary"`
	Commands        map[proto.AgentType]string `json:"commands"`
	Profiles        map[string]any             `json:"profiles"`
	AllowedCommands []string                   `json:"allowed_commands"`
	AllowedPaths    []string                   `json:"allowed_paths"`
	// DefaultCircle is where this machine's spawns should land, for a
	// spawn sheet to prefill (rfcs/machines.md): the orchestrator's circle
	// here, else the circle most of this machine's live agents are in; ""
	// when there is none, and the surface asks.
	DefaultCircle string `json:"default_circle"`
	// SessionAdoption are the backends whose spawn takes session_id, to
	// adopt an existing conversation (#1197). A daemon that predates it
	// omits the field, and would ignore session_id: a client checks here
	// first, so its opening message never goes to a new conversation.
	SessionAdoption []proto.AgentType `json:"session_adoption"`
	// Container is daemon.container, where a spawn goes by default;
	// Containers are those a spawn's container may name (#1557). A daemon
	// that predates the choice omits both, and would ignore container.
	Container  string   `json:"container"`
	Containers []string `json:"containers"`
}

func (h *Hub) handleSpawnConfig(w http.ResponseWriter, r *http.Request) {
	if !h.spawnReady(w) {
		return
	}
	svc := h.spawn.svc
	commands := map[proto.AgentType]string{}
	for backend, command := range svc.Commands() {
		if supportedSpawnBackend(backend) {
			commands[backend] = command
		}
	}
	allowed := make([]string, 0, len(commands))
	for _, c := range commands {
		allowed = append(allowed, c)
	}
	writeJSON(w, http.StatusOK, SpawnConfigResponse{
		Enabled:         svc.Enabled(),
		CircleBoundary:  h.spawn.boundary,
		Container:       h.spawn.svc.Container().Kind(),
		Containers:      service.Containers,
		Commands:        commands,
		Profiles:        spawnProfiles(svc.Profiles()),
		AllowedCommands: allowed,
		AllowedPaths:    svc.AllowedPaths(),
		DefaultCircle:   h.defaultSpawnCircle(),
		SessionAdoption: h.sessionAdoption(),
	})
}

// sessionAdoption are the backends this daemon adopts a conversation for.
func (h *Hub) sessionAdoption() []proto.AgentType {
	if h.acp == nil {
		return []proto.AgentType{}
	}
	return []proto.AgentType{proto.AgentAntigravity}
}

// defaultSpawnCircle is the circle a new agent here most likely belongs
// in: the live orchestrator's, else the one most live agents share (ties
// to the name sorted first, so the answer is stable).
func (h *Hub) defaultSpawnCircle() string {
	if h.reg == nil {
		return ""
	}
	counts := map[string]int{}
	for _, p := range h.reg.GetAllPeers() {
		if p.Status != proto.StatusOnline && p.Status != proto.StatusBusy || p.Circle == "" {
			continue
		}
		if p.Role == proto.RoleOrchestrator {
			return p.Circle
		}
		if p.Role == proto.RoleAgent {
			counts[p.Circle]++
		}
	}
	best := ""
	for circle, n := range counts {
		if n > counts[best] || (n == counts[best] && circle < best) {
			best = circle
		}
	}
	return best
}

func spawnProfiles(profiles map[proto.AgentType]map[string][]string) map[string]any {
	out := map[string]any{}
	for backend, items := range profiles {
		if !supportedSpawnBackend(backend) {
			continue
		}
		out[string(backend)] = items
	}
	return out
}

func supportedSpawnBackend(backend proto.AgentType) bool {
	return backend.Valid() && backend != proto.AgentMCPHTTP && backend != proto.AgentHuman
}

// ---------------------------------------------------------------------------
// POST /spawn
// ---------------------------------------------------------------------------

// SpawnRequest mirrors spawn.py SpawnRequest. Exactly one of backend/command must
// be set (validated below → 422). profile requires backend.
type SpawnRequest struct {
	Path       string           `json:"path"`
	Backend    *proto.AgentType `json:"backend"`
	Profile    *string          `json:"profile"`
	Command    *string          `json:"command"`
	Circle     string           `json:"circle"`
	Message    *string          `json:"message"`
	Role       proto.PeerRole   `json:"role"`
	SourcePane string           `json:"source_pane,omitempty"`
	// Container places this spawn in "tmux" or "rex" instead of
	// daemon.container, which it never changes (#1557). Empty: rex when the
	// spawner sits in a proven rex block, else daemon.container.
	Container string `json:"container,omitempty"`
	// fork marks a backend fork: its SourcePane is the source peer's, not
	// the caller's, so it is no evidence of where the caller sits.
	fork bool
	// briefFrom is who the opening message is delivered from, as briefSender
	// checked it. FromPeer stays as sent: placement reads it.
	briefFrom string
	// FromPeer is the spawner's identity, used as the sender of the opening
	// message once the new peer registers. Empty → the daemon's MCP identity.
	FromPeer string `json:"from_peer,omitempty"`
	// SessionID adopts a conversation the runtime already has, started
	// outside the mesh, instead of opening a new one: ACP backends only
	// (antigravity), in the conversation's own directory (#1197).
	// A pointer, so a session_id given empty is told from one not given: an
	// empty one is refused, never read as a fresh spawn.
	SessionID *string `json:"session_id,omitempty"`
}

// UnmarshalJSON reads a session_id given as null as given empty, so the
// spawn refuses it (invalid_session_id) rather than starting a fresh
// conversation that would take the opening message (#1460).
func (r *SpawnRequest) UnmarshalJSON(b []byte) error {
	type plain SpawnRequest
	if err := json.Unmarshal(b, (*plain)(r)); err != nil {
		return err
	}
	r.SessionID = givenSessionID(b, r.SessionID)
	return nil
}

// givenSessionID is id, or an empty id when body gives session_id as null:
// a null is a value the caller sent, not a key left out.
func givenSessionID(body []byte, id *string) *string {
	var raw struct {
		SessionID json.RawMessage `json:"session_id"`
	}
	if id != nil || json.Unmarshal(body, &raw) != nil || string(raw.SessionID) != "null" {
		return id
	}
	empty := ""
	return &empty
}

// SpawnResponse mirrors spawn.py SpawnResponse.
type SpawnResponse struct {
	OK                bool     `json:"ok"`
	DisplayName       string   `json:"display_name"`
	TmuxSession       string   `json:"tmux_session"`
	PeerID            *string  `json:"peer_id"`
	RegistrationState string   `json:"registration_state"`
	Warnings          []string `json:"warnings"`
	// SeedState reports what happened to the opening message: "" when none was
	// given, "awaiting_registration" while the daemon waits for the new peer to
	// register before notifying it, "delivered", "queued" when it waits in
	// an ACP peer's inbox (behind any older mail there), or "undeliverable"
	// when it cannot be sent.
	SeedState string `json:"seed_state,omitempty"`
}

// Every supported runtime self-registers through its native integration.
func selfRegistersOnSpawn(b proto.AgentType) bool {
	return b.Valid()
}

func (h *Hub) handleSpawn(w http.ResponseWriter, r *http.Request) {
	var req SpawnRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	resp, err := h.spawnPeer(r.Context(), req)
	if err != nil {
		h.writeSpawnError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// spawnPeer is the typed spawn entry point shared by HTTP and MCP callers.
// It preserves the route's validation, configured-command policy, and
// ownership recording without requiring JSON plumbing.
func (h *Hub) spawnPeer(ctx context.Context, req SpawnRequest) (SpawnResponse, error) {
	if err := service.CheckMessage(req.Message); err != nil {
		return SpawnResponse{}, err
	}
	if h.spawn == nil || h.spawn.svc == nil || h.spawn.reg == nil {
		return SpawnResponse{}, &service.SpawnError{Status: http.StatusServiceUnavailable, Detail: "spawn not configured"}
	}
	boundary := h.spawn.boundary
	if boundary == "" {
		boundary = proto.CircleBoundarySession
	}
	if boundary == proto.CircleBoundaryWindow {
		if req.SourcePane == "" && req.Circle == "" {
			return SpawnResponse{}, &service.SpawnError{Status: http.StatusUnprocessableEntity, Detail: "circle or source_pane is required when daemon.circle_boundary is window"}
		}
	} else if req.Circle == "" {
		return SpawnResponse{}, &service.SpawnError{Status: http.StatusUnprocessableEntity, Detail: "circle is required; run inside a tmux session or pass --circle"}
	}
	if req.Role == "" {
		req.Role = proto.RoleAgent
	}
	if req.Message != nil && strings.TrimSpace(*req.Message) != "" {
		from, err := h.briefSender(req.FromPeer)
		if err != nil {
			return SpawnResponse{}, err
		}
		req.briefFrom = from
	}

	// Single runtime selector (mirrors SpawnRequest._single_runtime_selector).
	if req.Backend != nil && req.Command != nil {
		return SpawnResponse{}, &service.SpawnError{Status: http.StatusUnprocessableEntity, Detail: "Pass backend or command, not both"}
	}
	if req.Backend == nil && req.Command == nil {
		return SpawnResponse{}, &service.SpawnError{Status: http.StatusUnprocessableEntity, Detail: "Pass backend or command"}
	}
	if req.Profile != nil && *req.Profile != "" && req.Backend == nil {
		return SpawnResponse{}, &service.SpawnError{Status: http.StatusUnprocessableEntity, Detail: "Pass backend with profile"}
	}

	var backend proto.AgentType
	if req.Backend != nil {
		backend = *req.Backend
	} else {
		// Legacy command selector: resolve to a backend whose configured command
		// matches. ponytail: the legacy command->backend alias path is the rare
		// compatibility case; we match against configured commands directly.
		resolved, ok := h.resolveLegacyCommand(*req.Command)
		if !ok {
			return SpawnResponse{}, &service.SpawnError{Status: http.StatusForbidden, Detail: map[string]any{
				"error":   "command_unavailable",
				"hint":    "Command/profile not configured. Use daemon.spawn.commands keyed by backend.",
				"command": *req.Command,
			}}
		}
		backend = resolved
	}
	if !supportedSpawnBackend(backend) {
		return SpawnResponse{}, &service.SpawnError{Status: http.StatusUnprocessableEntity, Detail: map[string]any{
			"error": "unsupported_backend", "backend": string(backend),
			"hint": "Supported runtimes are claude-code, codex, opencode, pi, and antigravity.",
		}}
	}

	if req.SessionID != nil && (*req.SessionID == "" || len(*req.SessionID) > 256 || strings.ContainsAny(*req.SessionID, "\x00\n\r")) {
		return SpawnResponse{}, &service.SpawnError{Status: http.StatusUnprocessableEntity, Detail: map[string]any{
			"error": "invalid_session_id", "hint": "session_id names the conversation to adopt; leave it out to start a new one.",
		}}
	}
	if req.SessionID != nil && !acpBackend(backend) {
		return SpawnResponse{}, &service.SpawnError{Status: http.StatusUnprocessableEntity, Detail: map[string]any{
			"error": "session_id_unsupported", "backend": string(backend),
			"hint": "session_id adopts an existing conversation, which only the antigravity backend supports; for the others, resume a session with `repowire session resume`.",
		}}
	}

	container, cerr := h.spawnContainer(ctx, req, backend, boundary)
	if cerr != nil {
		return SpawnResponse{}, cerr
	}

	svc := h.spawn.svc
	// Resolve command BEFORE spawn so a 422/403 surfaces without a pane.
	command, err := svc.ResolveCommand(backend, req.Profile)
	if err != nil {
		return SpawnResponse{}, err
	}
	if acpBackend(backend) {
		return h.spawnACP(ctx, req, backend, command)
	}
	var result service.SpawnResult
	// Only App Server Codex is claimed by the bridge's ambiguous scan;
	// hooks-only Codex claims its hint by its own pane.
	if backend == proto.AgentCodex && !svc.CodexOnHooks(nil) {
		release, gerr := h.codexSpawns.enter(ctx, service.NormPath(req.Path), h.codexSpawnSettled)
		if gerr != nil {
			return SpawnResponse{}, gerr
		}
		defer func() { release(result.PaneID) }() // "" when the launch failed or panicked
	}
	result, err = svc.Spawn(service.SpawnConfig{
		Path: req.Path, Circle: req.Circle, TargetPane: req.SourcePane, Container: container,
		Backend: backend, Command: command, Message: req.Message, Role: req.Role, Profile: derefString(req.Profile),
	})
	if err != nil {
		result = service.SpawnResult{}
		return SpawnResponse{}, err
	}

	resp := SpawnResponse{
		OK:                true,
		DisplayName:       result.DisplayName,
		TmuxSession:       result.TmuxSession,
		RegistrationState: "pending_hook",
		Warnings:          []string{},
	}

	// Non-self-registering backends are daemon-pre-registered for CLI polling.
	if result.PaneID != "" && !selfRegistersOnSpawn(backend) {
		resolvedPath := service.NormPath(req.Path)
		warning := string(backend) + " hooks do not currently fire reliably; Repowire pre-registered this peer for CLI polling."
		metadata := map[string]any{
			"repowire_cli_fallback": true,
			"spawn_registration":    "daemon_pre_registered",
			"spawn_warning":         warning,
		}
		paneID := result.PaneID
		tmux := result.TmuxSession
		peerID, displayName, aerr := h.spawn.reg.AllocateAndRegister(ctx, peer.AllocateParams{
			Circle:      result.Circle,
			Backend:     backend,
			Path:        &resolvedPath,
			PaneID:      &paneID,
			TmuxSocket:  strPtr(service.TmuxServerSocket()), // spawned in the daemon's server
			TmuxSession: &tmux,
			Machine:     h.spawn.selfMachine,
			Role:        req.Role,
			Metadata:    metadata,
		})
		if aerr != nil {
			return SpawnResponse{}, &service.SpawnError{Status: http.StatusConflict, Detail: aerr.Error()}
		}
		// turn_state pending_first_turn when a seed message is in flight.
		// AllocateParams carries no turn_state, so set it post-register through the
		// registry FSM-orthogonal field (mirrors the Python turn_state arg).
		if req.Message != nil {
			if reg, ok := h.spawn.reg.(turnStateRegistry); ok {
				pending := proto.TurnPendingFirstTurn
				_ = reg.ReportStatus(ctx, peerID, nil, &pending) // records peer_status with it
			}
		}
		// Re-record ownership now that we know the assigned peer_id (so the durable
		// proof carries the strong disambiguator).
		pid := string(peerID)
		svc.Ownership().Record(service.OwnershipRecord{
			PaneID:      paneID,
			Path:        resolvedPath,
			Backend:     string(backend),
			Circle:      req.Circle,
			Role:        string(req.Role),
			DisplayName: string(displayName),
			TmuxSession: tmux,
			Machine:     h.spawn.selfMachine,
			PeerID:      &pid,
		})
		idStr := string(peerID)
		resp.PeerID = &idStr
		resp.DisplayName = string(displayName)
		resp.RegistrationState = "cli_fallback"
		resp.Warnings = append(resp.Warnings,
			string(backend)+" plugin hooks are pending upstream; peer was pre-registered for CLI polling, "+
				"so ask/notify delivery queues until the peer drains it with `repowire peers asks` / `repowire peers deliveries`.")
	}

	var warning string
	if resp.SeedState, warning = h.holdOpeningMessage(result.PaneID, result.DisplayName, backend, req.Path, req.briefFrom, req.Message, true); warning != "" {
		resp.Warnings = append(resp.Warnings, warning)
	}
	return resp, nil
}

// holdOpeningMessage holds message for the runtime launched on pane until it
// registers there (holdSpawnSeed), and says how that went: seed state
// "awaiting_registration", or "undeliverable" with a warning; "" when there
// is no message. brief marks a spawn's opening message as its task.
func (h *Hub) holdOpeningMessage(pane, name string, backend proto.AgentType, path, from string, message *string, brief bool) (state, warning string) {
	switch {
	case message == nil || strings.TrimSpace(*message) == "":
		return "", ""
	case h.ask == nil || h.ask.delivery == nil || h.ask.reg == nil:
		return "undeliverable", "opening message not delivered: delivery service unavailable"
	case pane == "":
		return "undeliverable", "opening message not delivered: spawn returned no pane to await"
	}
	h.holdSpawnSeed(h.spawn.ctx, pane, name, backend, path, firstNonempty(from, mcpDefaultIdentity), *message, brief)
	return "awaiting_registration", ""
}

// turnStateRegistry is the optional seam for seeding pending_first_turn after a
// CLI-fallback pre-registration; *peer.Registry satisfies it (UpdateTurnState).
type turnStateRegistry interface {
	ReportStatus(ctx context.Context, id proto.PeerID, status *proto.PeerStatus, ts *proto.TurnState) error
}

// resolveLegacyCommand maps a legacy command string to a backend whose configured
// command equals it (or whose value the string matches). Returns false when none.
func (h *Hub) resolveLegacyCommand(command string) (proto.AgentType, bool) {
	for backend, configured := range h.spawn.svc.Commands() {
		if command == configured || command == string(backend) {
			return backend, true
		}
	}
	return "", false
}

// writeSpawnError surfaces a *service.SpawnError as its carried HTTP status + detail; any
// other error is a 500.
func (h *Hub) writeSpawnError(w http.ResponseWriter, err error) {
	if writeTextTooLong(w, err) {
		return
	}
	if se, ok := service.AsSpawnError(err); ok {
		writeJSONError(w, se.Status, se.Detail)
		return
	}
	writeJSONError(w, http.StatusInternalServerError, err.Error())
}

// ---------------------------------------------------------------------------
// POST /kill-peer
// ---------------------------------------------------------------------------

// KillPeerRequest mirrors spawn.py KillPeerRequest.
type KillPeerRequest struct {
	PeerIdentifier string  `json:"peer_identifier"`
	Circle         *string `json:"circle"`
	FromPeer       *string `json:"from_peer"`
}

// KillResponse mirrors spawn.py KillResponse. tmux_killed: true (killed), false
// (kill attempted but failed), null (kill skipped — ownership unproven).
type KillResponse struct {
	OK         bool  `json:"ok"`
	TmuxKilled *bool `json:"tmux_killed"`
	// Container names the plug that stopped a peer it owns outright
	// (rfcs/agent-container.md); empty for pane-backed peers.
	Container string `json:"container,omitempty"`
}

func (h *Hub) handleKillPeer(w http.ResponseWriter, r *http.Request) {
	var req KillPeerRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	resp, err := h.killPeer(r.Context(), req)
	if err != nil {
		h.writeSpawnError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// killPeer is the typed destructive-control entry point shared by HTTP and MCP.
// It retains strict identity resolution and the existing pane-proof truth table.
func (h *Hub) killPeer(ctx context.Context, req KillPeerRequest) (KillResponse, error) {
	if h.spawn == nil || h.spawn.svc == nil || h.spawn.reg == nil {
		return KillResponse{}, &service.SpawnError{Status: http.StatusServiceUnavailable, Detail: "spawn not configured"}
	}
	h.spawn.reg.LazyRepair(ctx)

	resolved, err := h.resolveStrict(req.PeerIdentifier, req.Circle)
	if err != nil {
		return KillResponse{}, err
	}

	release, busy := h.holdForClose(resolved.PeerID)
	if busy != nil {
		return KillResponse{}, &service.SpawnError{Status: http.StatusConflict, Detail: busy}
	}
	defer release()

	// A plug that owns the peer outright stops it by peer; the operator close
	// then applies as for every other backend.
	if kind, err := h.stopOwnedPeer(ctx, resolved); err != nil {
		// Fail loud and keep the peer, as a failed pane stop does.
		return KillResponse{}, &service.SpawnError{Status: http.StatusInternalServerError, Detail: map[string]any{
			"error":     "kill_failed",
			"hint":      "The " + kind + " container could not stop the peer; it remains registered so the operator can inspect it.",
			"container": kind,
			"detail":    err.Error(),
		}}
	} else if kind != "" {
		if err := h.closeKilledPeer(ctx, resolved); err != nil {
			return KillResponse{}, err
		}
		return KillResponse{OK: true, Container: kind}, nil
	}

	peerCopy, svc := h.adoptOwnership(resolved)
	stop := svc.StopProven(h.spawn.proc, peerCopy, "")
	if stop.Proof.Retryable {
		// The place could not be read, so nothing is known about it: keep the
		// peer and say so, rather than close an identity whose agent may run.
		return KillResponse{}, &service.SpawnError{Status: http.StatusServiceUnavailable, Detail: map[string]any{
			"error":               stop.Proof.ErrCode,
			"hint":                stop.Proof.Hint,
			"pane_id":             stop.Proof.PaneID,
			"retry_after_seconds": 5,
		}}
	}
	if !stop.Proof.OK || stop.Proof.PaneID == "" {
		// No proof: close the identity but DO NOT touch any pane. tmux_killed=null.
		if err := h.closeKilledPeer(ctx, peerCopy); err != nil {
			return KillResponse{}, err
		}
		return KillResponse{OK: true, TmuxKilled: nil}, nil
	}
	if !stop.Stopped {
		// Fail loud: verified pane could not be killed; leave the peer registered.
		return KillResponse{}, &service.SpawnError{Status: http.StatusInternalServerError, Detail: map[string]any{
			"error":   "kill_failed",
			"hint":    "tmux kill-pane failed for the peer's verified pane; the peer remains registered so the operator can inspect it.",
			"pane_id": stop.Proof.PaneID,
		}}
	}
	if err := h.closeKilledPeer(ctx, peerCopy); err != nil {
		return KillResponse{}, err
	}
	t := true
	return KillResponse{OK: true, TmuxKilled: &t}, nil
}

// stopOwnedPeer stops p through the container plug that owns it outright,
// before an operator close (kill_peer, DELETE /peers/{name}), so closing the
// identity never leaves its execution running. It returns the plug's kind,
// "" when no plug owns p. On error the caller keeps the peer registered.
func (h *Hub) stopOwnedPeer(ctx context.Context, p *proto.Peer) (string, error) {
	if h.spawn == nil || h.spawn.svc == nil {
		return "", nil
	}
	plug := h.spawn.svc.PeerContainerFor(p)
	if plug == nil {
		return "", nil
	}
	return plug.Kind(), plug.StopPeer(ctx, p)
}

// closeKilledPeer is the operator close kill shares with DELETE /peers/{name}:
// hard-retire the identity, then remove it. Without the retirement a runtime
// that outlives its pane (a Codex App Server thread) reconnects within a second
// and registers again under a new peer_id (#530). The id is already resolved, so
// UnregisterPeer's ambiguity error can't fire.
func (h *Hub) closeKilledPeer(ctx context.Context, p *proto.Peer) error {
	if failed := h.retireClosed(ctx, p); failed != nil {
		return failed
	}
	_, _ = h.spawn.reg.ClosePeer(ctx, p.PeerID, "operator_close")
	_, _ = h.spawn.reg.UnregisterPeer(ctx, string(p.PeerID), nil)
	return nil
}

// holdForClose takes id's lifecycle reservation in the ACP plug for an
// operator close (kill, DELETE), so the close never races a start, restart
// or exit of the peer. While one of those holds it, the close is refused as
// busy, with when to retry: a start is bounded, so busy never lasts (#1197).
func (h *Hub) holdForClose(id proto.PeerID) (release func(), busy map[string]any) {
	if h.acp == nil {
		return func() {}, nil
	}
	release, err := h.acp.Hold(id)
	if err != nil {
		return nil, map[string]any{"error": "busy", "peer_id": string(id), "hint": err.Error(), "retry_after_seconds": 2}
	}
	return release, nil
}

// retireClosed ends what an operator-closed peer leaves behind in the ACP
// plug, whether or not its agy was still running: its conversation's binding
// is archived, so the conversation is adopted as a new peer. Kill and
// DELETE /peers/{name} both call it, holding id (holdForClose), before they
// close the identity: a failed archive fails the close, which leaves the
// peer registered, offline (its agy is stopped), for a retry. Only an agy
// peer, running or not, has a conversation here: other closes never wait on
// it.
func (h *Hub) retireClosed(ctx context.Context, p *proto.Peer) *service.SpawnError {
	if h.acp == nil || !acpBackend(p.Backend) {
		return nil
	}
	id := p.PeerID
	if err := h.acp.Retire(ctx, id); err != nil {
		_, _ = h.reg.MarkOfflineWithReason(ctx, id, false, "close_failed")
		return &service.SpawnError{Status: http.StatusInternalServerError, Detail: map[string]any{
			"error": "kill_failed", "peer_id": string(id), "detail": err.Error(),
			"hint": "The peer's conversation could not be archived; it remains registered. Retry the close.",
		}}
	}
	return nil
}

// ---------------------------------------------------------------------------
// /peers/{name}/restart (sequence in peer_restart.go)
// ---------------------------------------------------------------------------

func (h *Hub) handleRestartPeer(w http.ResponseWriter, r *http.Request) {
	var req RestartPeerRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	result, err := h.restartPeer(r.Context(), r.PathValue("name"), req)
	if err != nil {
		h.writeSpawnError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Hub) handleRestartStatus(w http.ResponseWriter, r *http.Request) {
	result, err := h.lastRestart(r.PathValue("name"), queryCircle(r))
	if err != nil {
		h.writeSpawnError(w, err)
		return
	}
	if result == nil {
		writeJSONError(w, http.StatusNotFound, "no restart recorded for "+r.PathValue("name"))
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Hub) handleRestartCancel(w http.ResponseWriter, r *http.Request) {
	result, cancelled, err := h.cancelRestart(r.Context(), r.PathValue("name"), queryCircle(r))
	if err != nil {
		h.writeSpawnError(w, err)
		return
	}
	if result.RestartID == "" {
		writeJSONError(w, http.StatusNotFound, "no restart recorded for "+r.PathValue("name"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cancelled": cancelled, "restart": result})
}

func queryCircle(r *http.Request) *string {
	if c := r.URL.Query().Get("circle"); c != "" {
		return &c
	}
	return nil
}

// ---------------------------------------------------------------------------
// POST /peers/{name}/fork-backend
// ---------------------------------------------------------------------------

// ForkBackendRequest starts a sibling runtime in the source peer's project and
// circle. Backend-native conversation history remains attached to the source.
type ForkBackendRequest struct {
	NewBackend proto.AgentType `json:"new_backend"`
}

type ForkBackendResponse struct {
	OK                bool            `json:"ok"`
	SourcePeerID      string          `json:"source_peer_id"`
	SourceDisplayName string          `json:"source_display_name"`
	SourceBackend     proto.AgentType `json:"source_backend"`
	NewBackend        proto.AgentType `json:"new_backend"`
	DisplayName       string          `json:"display_name"`
	TmuxSession       string          `json:"tmux_session"`
	PeerID            *string         `json:"peer_id"`
	RegistrationState string          `json:"registration_state"`
	Warnings          []string        `json:"warnings"`
}

func (h *Hub) handleForkBackend(w http.ResponseWriter, r *http.Request) {
	if !h.spawnReady(w) {
		return
	}
	name := r.PathValue("name")
	var req ForkBackendRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !supportedSpawnBackend(req.NewBackend) {
		writeJSONError(w, http.StatusUnprocessableEntity, map[string]any{
			"error": "unsupported_backend", "backend": string(req.NewBackend),
			"hint": "Supported runtimes are claude-code, codex, opencode, pi, and antigravity.",
		})
		return
	}
	var circle *string
	if c := r.URL.Query().Get("circle"); c != "" {
		circle = &c
	}
	ctx := r.Context()
	h.spawn.reg.LazyRepair(ctx)

	resolved, err := h.resolveStrict(name, circle)
	if err != nil {
		h.writeSpawnError(w, err)
		return
	}
	peerCopy := resolved

	if !h.sameHostOK(w, peerCopy, "Backend fork is same-host only in v1; remote workspace spawning requires a remote spawn transport.") {
		return
	}
	if peerCopy.Backend == req.NewBackend {
		writeJSONError(w, http.StatusConflict, map[string]any{
			"error":   "same_backend",
			"hint":    "Choose a backend different from the source peer's " + string(peerCopy.Backend) + " runtime.",
			"backend": string(peerCopy.Backend),
		})
		return
	}
	if peerCopy.Path == "" {
		writeJSONError(w, http.StatusConflict, map[string]any{
			"error": "missing_path",
			"hint":  "Peer has no recorded working directory; cannot fork its workspace.",
		})
		return
	}

	spawnCircle := peerCopy.Circle
	if spawnCircle == "" {
		writeJSONError(w, http.StatusConflict, "peer has no circle; cannot fork backend")
		return
	}
	sourcePane := ""
	if peerCopy.PaneID != nil {
		sourcePane = *peerCopy.PaneID
	}
	spawnResp, spawnErr := h.spawnPeer(ctx, SpawnRequest{
		fork:       true,
		Path:       peerCopy.Path,
		Backend:    &req.NewBackend,
		Circle:     spawnCircle,
		Role:       proto.RoleAgent,
		SourcePane: sourcePane,
	})
	if spawnErr != nil {
		h.writeSpawnError(w, spawnErr)
		return
	}
	warnings := append([]string{}, spawnResp.Warnings...)
	warnings = append(warnings, "The source peer is still running; backend-native conversation history was not copied.")
	writeJSON(w, http.StatusOK, ForkBackendResponse{
		OK:                true,
		SourcePeerID:      string(peerCopy.PeerID),
		SourceDisplayName: string(peerCopy.DisplayName),
		SourceBackend:     peerCopy.Backend,
		NewBackend:        req.NewBackend,
		DisplayName:       spawnResp.DisplayName,
		TmuxSession:       spawnResp.TmuxSession,
		PeerID:            spawnResp.PeerID,
		RegistrationState: spawnResp.RegistrationState,
		Warnings:          warnings,
	})
}

// ---------------------------------------------------------------------------
// POST /peers/{name}/rehook — dry-run/report subset.
// ---------------------------------------------------------------------------

// RehookPeerRequest mirrors spawn.py RehookPeerRequest.
type RehookPeerRequest struct {
	Circle   *string `json:"circle"`
	FromPeer *string `json:"from_peer"`
	Apply    bool    `json:"apply"`
}

// RehookPeerResponse mirrors spawn.py RehookPeerResponse.
type RehookPeerResponse struct {
	OK              bool    `json:"ok"`
	Acted           bool    `json:"acted"`
	PeerID          string  `json:"peer_id"`
	DisplayName     string  `json:"display_name"`
	PaneID          *string `json:"pane_id"`
	WSWasConnected  bool    `json:"ws_was_connected"`
	PingOK          *bool   `json:"ping_ok"`
	PaneVerified    bool    `json:"pane_verified"`
	WSHookRespawned bool    `json:"ws_hook_respawned"`
	Reason          string  `json:"reason"`
	// HookBuild is the build the connected ws-hook runs, when it is stale
	// ("" for a hook older than build reporting); DaemonBuild the daemon's.
	HookBuild   string `json:"hook_build,omitempty"`
	DaemonBuild string `json:"daemon_build,omitempty"`
}

func (h *Hub) handleRehookPeer(w http.ResponseWriter, r *http.Request) {
	if !h.spawnReady(w) {
		return
	}
	name := r.PathValue("name")
	var req RehookPeerRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	h.spawn.reg.LazyRepair(ctx)

	resolved, err := h.resolveStrict(name, req.Circle)
	if err != nil {
		h.writeSpawnError(w, err)
		return
	}
	resp, err := h.rehookPeer(ctx, h.peerWithAdoptedOwnership(resolved), req.Apply)
	if err != nil {
		writeRouteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// staleHook reports the build a peer's connected ws-hook runs, and whether
// it differs from the daemon's own: a hook started from an older binary
// keeps its code until it is replaced (#703). A hook older than build
// reporting declares none, and is stale too. Other sockets (bridges,
// plugins, surfaces) are not ws-hooks and are never stale here.
func (h *Hub) staleHook(id proto.PeerID) (build string, stale bool) {
	if h.build == "" {
		return "", false
	}
	if v, ok := h.transport.ConnectionHookVersion(id); !ok || v == 0 {
		return "", false
	}
	build, _ = h.transport.ConnectionHookBuild(id)
	return build, build != h.build
}

// rehookPeer repairs one peer's inbound hook: a disconnected or silent one,
// or a healthy one running an older binary (stale_binary). It acts only
// with apply, and only after proving the pane is this peer's.
func (h *Hub) rehookPeer(ctx context.Context, peerCopy *proto.Peer, apply bool) (RehookPeerResponse, error) {
	resp := RehookPeerResponse{OK: true, PeerID: string(peerCopy.PeerID), DisplayName: string(peerCopy.DisplayName), PaneID: peerCopy.PaneID, DaemonBuild: h.build}
	resp.WSWasConnected = h.transport.IsConnected(peerCopy.PeerID)
	stale := false
	if resp.WSWasConnected {
		if _, err := h.transport.Ping(ctx, peerCopy.PeerID, 2*time.Second); err == nil {
			ok := true
			resp.PingOK = &ok
			resp.HookBuild, stale = h.staleHook(peerCopy.PeerID)
			if !stale {
				resp.PaneVerified, resp.Reason = true, "already_healthy"
				return resp, nil
			}
		}
	}

	if p := peerCopy; p.Machine != "" && p.Machine != "unknown" && p.Machine != h.spawn.selfMachine {
		return resp, routeErr(http.StatusConflict, map[string]any{
			"error": "cross_host", "hint": "Peer rehook is same-host only.",
			"peer_machine": p.Machine, "self_machine": h.spawn.selfMachine,
		})
	}
	if peerCopy.PaneID == nil || *peerCopy.PaneID == "" {
		return resp, routeErr(http.StatusConflict, map[string]any{
			"error": "missing_pane",
			"hint":  "Peer has no recorded pane; nothing to rehook.",
		})
	}

	// Ownership gate: prove the pane is real AND belongs to THIS peer. Accept
	// durable spawn-ownership proof OR live tmux evidence whose current_path
	// matches the peer's path.
	//
	// Every proof here is on the daemon's own tmux server (#1399). A pane on
	// another server is refused by name. A peer that never named its server
	// (an older hook) is what rehook repairs: as at registration, its pane is
	// taken to be on the daemon's server and must prove itself there; the new
	// hook then names the server.
	pane, local := proto.PeerPane(peerCopy), service.LocalPane(*peerCopy.PaneID)
	if local.Socket == "" {
		if err := service.LocalServerUnread(); err != nil {
			// Not "no server": tmux did not say which server is the daemon's.
			return resp, routeErr(http.StatusServiceUnavailable, map[string]any{
				"error":   "tmux_unavailable",
				"hint":    "tmux did not say which server is the daemon's (" + err.Error() + "); nothing was changed. Retry once tmux answers.",
				"pane_id": pane.ID,
			})
		}
		return resp, routeErr(http.StatusConflict, map[string]any{
			"error": "pane_not_live", "hint": "The daemon has no tmux server running, so the peer's pane is not on it.",
			"pane_id": pane.ID,
		})
	}
	if pane.Socket == "" {
		pane = local
		cp := *peerCopy
		cp.TmuxSocket = &pane.Socket
		peerCopy = &cp
	}
	if !pane.Same(local) {
		return resp, routeErr(http.StatusConflict, map[string]any{
			"error":   "foreign_tmux_server",
			"hint":    "The peer's pane is on tmux server " + pane.Socket + ", not the daemon's; rehook it from its own tmux session (restart the agent there). See #1400.",
			"pane_id": pane.ID,
		})
	}
	paneVerified := h.spawn.svc.Ownership().IsSpawned(pane) ||
		h.spawn.svc.Ownership().ValidateForPeer(peerCopy).OK
	if !paneVerified {
		ev, err := h.spawn.svc.Container().Probe(pane)
		if err != nil {
			return resp, routeErr(http.StatusServiceUnavailable, map[string]any{
				"error":   "tmux_unavailable",
				"hint":    "tmux did not answer for the pane (" + err.Error() + "); nothing was changed. Retry once tmux answers.",
				"pane_id": pane.ID,
			})
		}
		if ev != nil && peerCopy.Path != "" && service.NormPath(ev.CurrentPath) == service.NormPath(peerCopy.Path) {
			paneVerified = true
		}
	}
	if !paneVerified {
		return resp, routeErr(http.StatusConflict, map[string]any{
			"error":   "pane_unverified",
			"hint":    "Could not prove the pane belongs to this peer (no spawn ownership, pane path mismatch).",
			"pane_id": *peerCopy.PaneID,
		})
	}
	resp.PaneVerified = true

	if !apply {
		resp.Reason = "dry_run"
		if stale {
			resp.Reason = "stale_binary"
		}
		return resp, nil
	}

	agentPID := 0
	if peerCopy.AgentPID != nil {
		agentPID = *peerCopy.AgentPID
	}
	repair := rehookPane
	if stale {
		repair = replacePane // a healthy hook: only one recorded as this peer's
	}
	// The new hook presents a fresh epoch: its connect hands it the peer's
	// socket and retires the hook it replaces (#1399).
	epoch := h.epochs.mint(peerCopy.PeerID, pane, time.Now())
	respawned, err := repair(pane, string(peerCopy.PeerID), string(peerCopy.DisplayName), string(peerCopy.Backend), peerCopy.Path, agentPID, epoch)
	if err != nil {
		return resp, routeErr(http.StatusConflict, map[string]any{"error": "rehook_failed", "hint": err.Error()})
	}
	resp.Acted, resp.WSHookRespawned, resp.Reason = respawned, respawned, "ws_hook_respawned"
	if stale {
		resp.Reason = "stale_binary_replaced"
	}
	return resp, nil
}

// rehookPane and replacePane are the pane-side applies, for a dead hook and
// for a healthy one on an older binary; a test replaces them.
var (
	rehookPane  = clienthooks.ReconcileWSHook
	replacePane = clienthooks.ReplaceWSHook
)

// RehookStaleResponse lists the peers whose ws-hook runs another build.
type RehookStaleResponse struct {
	DaemonBuild string               `json:"daemon_build"`
	Applied     bool                 `json:"applied"`
	Peers       []RehookStaleOutcome `json:"peers"`
}

// RehookStaleOutcome is one stale hook and what rehook did with it.
type RehookStaleOutcome struct {
	RehookPeerResponse
	Error any `json:"error,omitempty"`
}

// handleRehookStale is rehook for every peer whose connected ws-hook runs an
// older binary (#703): a dry run by default, replacing them with apply. One
// that cannot be replaced (an unproven pane, another host) is reported and
// the rest go on.
func (h *Hub) handleRehookStale(w http.ResponseWriter, r *http.Request) {
	if !h.spawnReady(w) {
		return
	}
	var req RehookPeerRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	out := RehookStaleResponse{DaemonBuild: h.build, Applied: req.Apply, Peers: []RehookStaleOutcome{}}
	for _, id := range h.transport.GetAllSessions() {
		if _, stale := h.staleHook(id); !stale {
			continue
		}
		p, ok := h.spawn.reg.GetPeer(id)
		if !ok {
			continue
		}
		resp, err := h.rehookPeer(ctx, h.peerWithAdoptedOwnership(p), req.Apply)
		outcome := RehookStaleOutcome{RehookPeerResponse: resp}
		if err != nil {
			var re *routeError
			if errors.As(err, &re) {
				outcome.Error = re.detail
			} else {
				outcome.Error = err.Error()
			}
			outcome.OK = false
		}
		out.Peers = append(out.Peers, outcome)
	}
	sort.Slice(out.Peers, func(i, j int) bool { return out.Peers[i].DisplayName < out.Peers[j].DisplayName })
	writeJSON(w, http.StatusOK, out)
}

// ---------------------------------------------------------------------------
// Shared resolution + destructive-proof helpers.
// ---------------------------------------------------------------------------

// resolveStrict resolves an identifier without coupling the operation to HTTP.
func (h *Hub) resolveStrict(identifier string, circle *string) (*proto.Peer, error) {
	candidates := h.spawn.reg.ResolvePeerStrict(identifier, circle)
	if len(candidates) == 0 {
		return nil, &service.SpawnError{Status: http.StatusNotFound, Detail: "Peer not found: " + identifier}
	}
	if len(candidates) == 1 {
		return candidates[0], nil
	}
	items := make([]map[string]any, 0, len(candidates))
	for _, p := range candidates {
		items = append(items, map[string]any{
			"peer_id": string(p.PeerID), "display_name": string(p.DisplayName),
			"circle": p.Circle, "tmux_session": p.TmuxSession,
		})
	}
	return nil, &service.SpawnError{Status: http.StatusConflict, Detail: map[string]any{
		"error": "Ambiguous peer identifier: " + identifier, "candidates": items,
	}}
}

// sameHostOK enforces the same-host gate: a peer on another machine 409s
// cross_host. machine "unknown"/"" passes (no host claim to contradict).
func (h *Hub) sameHostOK(w http.ResponseWriter, p *proto.Peer, hint string) bool {
	if p.Machine != "" && p.Machine != "unknown" && p.Machine != h.spawn.selfMachine {
		writeJSONError(w, http.StatusConflict, map[string]any{
			"error":        "cross_host",
			"hint":         hint,
			"peer_machine": p.Machine,
			"self_machine": h.spawn.selfMachine,
		})
		return false
	}
	return true
}

// peerWithAdoptedOwnership ports _peer_with_adopted_ownership: when durable
// ownership uniquely resolves to a different pane than the peer's recorded one,
// return a copy carrying the record's pane/tmux/machine (so a rehydrated peer that
// lost its pane fields across restart still has a kill handle).
func (h *Hub) peerWithAdoptedOwnership(p *proto.Peer) *proto.Peer {
	adopted, _ := h.adoptOwnership(p)
	return adopted
}

// adoptOwnership is peerWithAdoptedOwnership, with the spawn service the
// destructive control goes on through: one that does not ask again a place
// whose server did not answer the adoption (service.SpawnService.Remembering),
// so a silent tmux costs the control one bounded wait (#1510).
func (h *Hub) adoptOwnership(p *proto.Peer) (*proto.Peer, *service.SpawnService) {
	svc := h.spawn.svc.Remembering()
	return adoptedPeer(p, svc.Ownership().ValidateForPeer(p)), svc
}

// adoptedPeer is p, or a copy carrying v's record's pane when v uniquely
// adopts a different one.
func adoptedPeer(p *proto.Peer, v service.OwnershipValidation) *proto.Peer {
	if !v.OK || v.Record == nil {
		return p
	}
	if p.PaneID != nil && *p.PaneID == v.Record.PaneID {
		return p
	}
	cp := *p
	// Ownership adopts records of the daemon's own tmux server only, so the
	// adopted pane is on that server (#1399).
	pane := service.LocalPane(v.Record.PaneID)
	tmux := v.Record.TmuxSession
	cp.PaneID, cp.TmuxSocket = &pane.ID, &pane.Socket
	cp.TmuxSession = &tmux
	cp.Machine = v.Record.Machine
	return &cp
}

// paneControlErrorDetail mirrors _pane_control_error_detail.
func (h *Hub) paneControlErrorDetail(p *proto.Peer, proof service.DestructiveProof) map[string]any {
	errCode := proof.ErrCode
	if errCode == "" {
		errCode = "pane_unverified"
	}
	hint := proof.Hint
	if hint == "" {
		hint = "Destructive peer controls require a Repowire spawn proof or pane metadata whose peer_id matches the target peer."
	}
	return map[string]any{
		"error":   errCode,
		"hint":    hint,
		"pane_id": derefString(p.PaneID),
	}
}

// writeQuiesceError maps a BeginQuiesce error to the right 409 shape. An open-ask
// failure surfaces in_flight_asks; a concurrent-quiesce failure uses the supplied
// inProgress error/hint. Releases nothing (the caller never acquired the barrier).
func (h *Hub) writeQuiesceError(w http.ResponseWriter, qerr error, ctx context.Context, id proto.PeerID, inProgressErr, inProgressHint string) {
	if qerr == service.ErrQuiesceHasOpen {
		open, _ := h.spawn.asks.PendingForPeer(ctx, id, -1, "both")
		cids := make([]string, 0, len(open))
		for _, a := range open {
			cids = append(cids, a.CorrelationID)
		}
		writeJSONError(w, http.StatusConflict, map[string]any{
			"error":     "in_flight_asks",
			"hint":      "Peer has open asks; the operation would orphan them. Retry after they're acked or evicted.",
			"open_asks": cids,
		})
		return
	}
	writeJSONError(w, http.StatusConflict, map[string]any{
		"error": inProgressErr,
		"hint":  inProgressHint,
	})
}

// spawnContainer is the plug req's new place goes to: req.Container when
// given (refused when unknown, for a backend the daemon runs itself, or
// against a window-boundary source pane in the other plug); else "rex" when
// the spawner sits in a rex block it proved at registration; else "" for
// daemon.container (#1557).
func (h *Hub) spawnContainer(ctx context.Context, req SpawnRequest, backend proto.AgentType, boundary proto.CircleBoundary) (string, error) {
	if req.Container == "" {
		// No choice: the container the circle's live agents run in, when
		// they all agree; else rex beside a spawner in a proven rex block;
		// else daemon.container (""). A backend fork's source pane is the
		// source peer's, not the caller's, so a fork infers nothing, and
		// rex is never inferred for a backend that cannot run there.
		if req.fork || acpBackend(backend) {
			return "", nil
		}
		// The command the spawn will launch: rex refuses some by their
		// command (Claude in channel mode), not only by backend.
		command := ""
		if h.spawn != nil && h.spawn.svc != nil {
			command, _ = h.spawn.svc.ResolveCommand(backend, req.Profile)
		}
		runs := func(kind string) bool { return kind != "rex" || service.RexRefusal(backend, command) == nil }
		if h.spawn != nil && h.spawn.reg != nil {
			h.spawn.reg.LazyRepair(ctx) // the circle's statuses, not a stale snapshot
		}
		if kind := h.circleContainer(req.Circle); kind != "" && runs(kind) {
			return kind, nil
		}
		if h.spawnerInRex(req.SourcePane, req.FromPeer) && runs("rex") {
			return "rex", nil
		}
		return "", nil
	}
	refuse := func(code, hint string) error {
		return &service.SpawnError{Status: http.StatusUnprocessableEntity, Detail: map[string]any{"error": code, "container": req.Container, "hint": hint}}
	}
	if !slices.Contains(service.Containers, req.Container) {
		return "", refuse("invalid_container", "container is tmux or rex")
	}
	if acpBackend(backend) {
		return "", refuse("container_unsupported", string(backend)+" runs as a daemon child, in no container")
	}
	if boundary == proto.CircleBoundaryWindow {
		// The spawn goes into the window its source pane or circle names,
		// in that window's own container.
		target := req.SourcePane
		if target == "" {
			target = proto.RexWindowOfCircle(req.Circle) // "" for a tmux window circle
		}
		if kind := service.PlugKind(target); kind != req.Container {
			return "", refuse("container_mismatch", "under daemon.circle_boundary: window the spawn goes into its source pane's or circle's window, which is in "+kind)
		}
	}
	return req.Container, nil
}

// spawnerInRex reports whether block is a rex block on the daemon's rex
// server that a live registered peer holds (its pane was proved from rex's
// own evidence when it registered), that peer is the spawner when one is
// named (by peer id), and rex reads the block live now. The spawner's environment alone
// ($REX_BLOCK, sent as source_pane) is never enough.
// circleContainer is the container every live pane-backed agent of circle
// on this host runs in, or "" when it has none or they run in both: a
// circle can span containers (same name, same circle), and only a circle
// that agrees decides.
func (h *Hub) circleContainer(circle string) string {
	if circle == "" || h.spawn == nil || h.spawn.reg == nil {
		return ""
	}
	kind := ""
	for _, p := range h.spawn.reg.GetAllPeers() {
		if p.Circle != circle || p.Status == proto.StatusOffline || p.PaneID == nil || *p.PaneID == "" ||
			(p.Machine != "" && p.Machine != h.spawn.selfMachine) {
			continue
		}
		switch k := service.PlugKind(*p.PaneID); {
		case kind == "":
			kind = k
		case kind != k:
			return ""
		}
	}
	return kind
}

func (h *Hub) spawnerInRex(block, fromPeer string) bool {
	if !proto.IsRexBlock(block) || h.spawn == nil || h.spawn.reg == nil || h.spawn.svc == nil {
		return false
	}
	pane := service.LocalPane(block)
	if pane.Socket == "" {
		return false
	}
	p, ok := h.spawn.reg.GetPeerByPane(pane)
	if !ok || p.Status == proto.StatusOffline {
		return false
	}
	if fromPeer != "" && fromPeer != string(p.PeerID) {
		return false // a display name can be shared: only the holder's id counts
	}
	ev, err := h.spawn.svc.Container().Probe(pane)
	return err == nil && ev != nil
}

// briefSenders are the names a brief may come from without being a peer: the
// human (and the surfaces that speak for them), the daemon, and an
// unidentified MCP or CLI caller (the CLI outside tmux or rex).
var briefSenders = map[string]bool{"human": true, "dashboard": true, "telegram": true, "slack": true, "system": true, mcpDefaultIdentity: true, "repowire-cli": true}

// humanSenders are the brief senders that speak for the human: the registry
// reserves them, so they resolve to the human peer, never a squatter.
var humanSenders = map[string]bool{"human": true, "dashboard": true, "telegram": true, "slack": true}

// briefSender is the sender a spawn's opening message is delivered from: a
// reserved name, or the one peer from names, as its peer_id. The brief is the
// worker's task, so it never carries free text that would read as another
// peer's name.
func (h *Hub) briefSender(from string) (string, error) {
	from = strings.TrimPrefix(strings.TrimSpace(from), "@")
	if from == "" {
		return mcpDefaultIdentity, nil
	}
	peers := h.spawn.reg.ResolvePeerStrict(from, nil)
	if name := strings.ToLower(from); briefSenders[name] {
		// The registry reserves the human's names (they resolve to the human
		// peer); a peer may hold the others, and Notify would then deliver
		// from it unchecked.
		if len(peers) > 0 && !humanSenders[name] {
			return "", &service.SpawnError{Status: http.StatusUnprocessableEntity, Detail: map[string]any{
				"error": "ambiguous_sender", "from_peer": from,
				"hint": "A peer holds that reserved name; give the sender's peer_id.",
			}}
		}
		return name, nil
	}
	switch len(peers) {
	case 1:
		return string(peers[0].PeerID), nil
	case 0:
		return "", &service.SpawnError{Status: http.StatusUnprocessableEntity, Detail: map[string]any{
			"error": "unknown_sender", "from_peer": from,
			"hint": "from_peer names who the opening message is from: an existing peer, or human or system.",
		}}
	default:
		return "", &service.SpawnError{Status: http.StatusUnprocessableEntity, Detail: map[string]any{
			"error": "ambiguous_sender", "from_peer": from,
			"hint": "Several peers have that name; give the sender's peer_id.",
		}}
	}
}
