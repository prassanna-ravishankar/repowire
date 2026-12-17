package hub

import (
	"encoding/json"
	"log"
	"maps"
	"net/http"
	"time"

	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// routes_peer_lifecycle.go owns the peer-lifecycle HTTP route group:
//
//	POST   /peer/register            (alias of POST /peers)
//	POST   /peers
//	POST   /peer/unregister          (body {name})
//	POST   /peers/{name}/offline
//	POST   /peers/{name}/touch
//	POST   /peers/{name}/description
//
// Every handler is gated by requireAuth. The wire JSON shapes match the Python
// daemon (daemon/routes/peers.py) exactly — clients depend on them. Identity-
// sensitive state canonicalizes to proto.PeerID inside the registry even though
// clients address peers by display_name: the *ByName registry wrappers resolve
// the string once (fail-loud on ambiguity → 409) and mutate keyed on PeerID.

// registerPeerLifecycleRoutes wires the write endpoints onto the mux behind the
// shared bearer-token gate. Go 1.22+ method-prefixed patterns keep these POSTs
// from colliding with the read group's GET patterns on the same paths.
func (h *Hub) registerPeerLifecycleRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /peer/register", h.requireAuth(h.handleRegisterPeer))
	mux.HandleFunc("POST /peers", h.requireAuth(h.handleRegisterPeer))
	mux.HandleFunc("POST /peers/identity/validate", h.requireAuth(h.handleValidateRuntimeIdentity))
	mux.HandleFunc("POST /peers/identity/renew", h.requireAuth(h.handleRenewRuntimeIdentity))
	mux.HandleFunc("POST /peer/unregister", h.requireAuth(h.handleUnregisterPeerBody))
	mux.HandleFunc("DELETE /peers/{name}", h.requireAuth(h.handleDeletePeer))
	mux.HandleFunc("POST /peers/{name}/offline", h.requireAuth(h.handleMarkOffline))
	mux.HandleFunc("POST /peers/{name}/touch", h.requireAuth(h.handleTouch))
	mux.HandleFunc("POST /peers/{name}/description", h.requireAuth(h.handleSetDescription))
	mux.HandleFunc("POST /peers/{name}/provenance", h.requireAuth(h.handleSetProvenance))
}

// ---------------------------------------------------------------------------
// Request / response wire shapes (must match daemon/routes/peers.py).
// ---------------------------------------------------------------------------

// RegisterPeerRequest mirrors the Python RegisterPeerRequest. Pointer fields are
// the optional ones; Backend/Role default when absent. Name is required and must
// match ^[a-zA-Z0-9._-]+$; Circle (when present) is validated the same way.
type RegisterPeerRequest struct {
	PeerID       *string          `json:"peer_id"`
	Name         string           `json:"name"`
	Path         *string          `json:"path"`
	Machine      *string          `json:"machine"`
	TmuxSession  *string          `json:"tmux_session"`
	PaneID       *string          `json:"pane_id"`
	TmuxSocket   *string          `json:"tmux_socket"` // the server PaneID is in (#1033)
	Backend      proto.AgentType  `json:"backend"`
	Model        *string          `json:"model"`
	Circle       *string          `json:"circle"`
	CircleSource *string          `json:"circle_source"`
	Role         proto.PeerRole   `json:"role"`
	TurnState    *proto.TurnState `json:"turn_state"`
	AgentPID     *int             `json:"agent_pid"`
	ParentPID    *int             `json:"parent_pid"`
	Metadata     map[string]any   `json:"metadata"`
	// Provenance is an explicit fresh classification (bridge). Omitted keeps
	// what the daemon already knows; only an unknown source is then inferred.
	Provenance *proto.Provenance `json:"provenance"`
	// NativeName is the runtime's own session name; when present it becomes
	// the peer's address (see Registry.ApplyNativeName).
	NativeName *string `json:"native_name"`
}

// RegisterResponse extends the Python-compatible response with the daemon's
// canonical circle and role. BirthCertificate is nil when persistence is
// unavailable, skipped, or failed.
type RegisterResponse struct {
	OK               bool           `json:"ok"`
	PeerID           string         `json:"peer_id"`
	DisplayName      string         `json:"display_name"`
	Circle           string         `json:"circle"`
	Role             proto.PeerRole `json:"role"`
	PaneAssigned     bool           `json:"pane_assigned"`
	BirthCertificate map[string]any `json:"birth_certificate"`
	// HookEpoch is the pending epoch for the hook this registration starts on
	// its pane (#1399): presented on connect, it hands the socket over.
	HookEpoch string `json:"hook_epoch,omitempty"`
}

type validateBirthCertificateRequest struct {
	BirthCertificate state.CertEnvelope `json:"birth_certificate"`
	Backend          proto.AgentType    `json:"backend"`
	Path             *string            `json:"path"`
	PaneID           *string            `json:"pane_id"`
	TmuxSocket       *string            `json:"tmux_socket"` // the server PaneID is in (#1033)
	AgentPID         *int               `json:"agent_pid"`
}

type validateBirthCertificateResponse struct {
	OK          bool     `json:"ok"`
	PeerID      string   `json:"peer_id"`
	DisplayName string   `json:"display_name"`
	Peer        PeerInfo `json:"peer"`
}

// UnregisterPeerRequest is the POST /peer/unregister body.
type UnregisterPeerRequest struct {
	Name string `json:"name"`
}

// OfflineRequest mirrors the Python OfflineRequest. Defaults preserve the legacy
// behavior for old hooks that POST `{}` — so the zero value of an absent body is
// applied via newOfflineRequest, not Go's struct zero.
type OfflineRequest struct {
	Reason   string  `json:"reason"`
	Source   string  `json:"source"`
	Detail   *string `json:"detail"`
	Terminal bool    `json:"terminal"`
	// PaneID/AgentPID identify the execution posting; a restart fences posts
	// from the execution it replaced.
	PaneID   string `json:"pane_id,omitempty"`
	AgentPID int    `json:"agent_pid,omitempty"`
	// HookEpoch is the posting hook's epoch: a hook that no longer holds the
	// peer's socket does not speak for it (#1399). Absent from older hooks.
	HookEpoch *string `json:"hook_epoch,omitempty"`
}

// OfflineResponse mirrors the Python OfflineResponse.
type OfflineResponse struct {
	OK               bool `json:"ok"`
	CancelledQueries int  `json:"cancelled_queries"`
}

// SetDescriptionRequest is the POST /peers/{name}/description body.
type SetDescriptionRequest struct {
	Description string `json:"description"`
}

// ---------------------------------------------------------------------------
// Shared impls.
// ---------------------------------------------------------------------------

// registerPeerImpl is the shared body for POST /peer/register and POST /peers.
// Pane-backed bootstrap derives circle and role from live spawn ownership; a
// pane-less CLI/admin registration supplies its own explicit circle. It then
// allocates/reclaims the identity through the registry FSM, applies the
// initial-OFFLINE rule (a pane-backed peer that already reported a runtime
// session id registers OFFLINE — its ws-hook owns the ONLINE transition), then
// persists a session-binding observation + mints a birth certificate (unless
// persistBinding is false, the pane-adoption rollback path). Returns the
// canonical peer_id, display_name, circle, role, pane_assigned, and cert envelope.
func (h *Hub) registerPeerImpl(r *http.Request, req RegisterPeerRequest, persistBinding bool) (RegisterResponse, int, string) {
	ctx := r.Context()

	if !isValidIdentifier(req.Name) {
		return RegisterResponse{}, http.StatusUnprocessableEntity,
			"name must match ^[a-zA-Z0-9._-]+$ and be <= 64 chars"
	}
	paneBacked := req.PaneID != nil && *req.PaneID != ""
	if paneBacked && req.Circle != nil && !isValidIdentifier(*req.Circle) {
		req.Circle = nil // the pane's live evidence decides its circle (#1493)
	}
	if req.Circle != nil && *req.Circle != "" && !isValidIdentifier(*req.Circle) {
		return RegisterResponse{}, http.StatusUnprocessableEntity,
			"Circle must match ^[a-zA-Z0-9._-]+$ and be <= 64 chars"
	}
	if req.CircleSource != nil && !validCircleSource(*req.CircleSource) {
		return RegisterResponse{}, http.StatusUnprocessableEntity, "Invalid circle_source"
	}

	backend := req.Backend
	if backend == "" {
		backend = proto.AgentClaudeCode
	}
	role, circle, circleSource := req.Role, "", derefString(req.CircleSource)
	if req.PaneID != nil && *req.PaneID != "" {
		claim := runtimeClaim{peerID: derefString(req.PeerID), session: derefString(runtimeSessionIDFromMetadata(req.Metadata)), agentPID: req.AgentPID}
		v := h.verifiedPaneIdentity(proto.PaneOf(derefString(req.TmuxSocket), *req.PaneID), backend, derefString(req.Path), derefString(req.Circle), req.Role, claim)
		if v.status != http.StatusOK {
			return RegisterResponse{}, v.status, v.detail
		}
		circle, role = v.circle, v.role
		if v.locator != "" {
			req.TmuxSession = &v.locator
		}
		circleSource = "tmux"
		if h.spawn.boundary == proto.CircleBoundaryWindow {
			circleSource = "tmux_window"
		}
	} else {
		if req.Circle == nil || *req.Circle == "" {
			return RegisterResponse{}, http.StatusUnprocessableEntity,
				"Circle is required; choose a circle for pane-less registration"
		}
		circle = *req.Circle
		if role == "" {
			role = proto.RoleAgent
		}
	}
	if !role.Valid() {
		return RegisterResponse{}, http.StatusUnprocessableEntity, "Invalid role"
	}
	machine := "unknown"
	if req.Machine != nil && *req.Machine != "" {
		machine = *req.Machine
	} else {
		machine = h.machineName()
	}
	runtimeSessionID := runtimeSessionIDFromMetadata(req.Metadata)

	var claimed *proto.PeerID
	if req.PeerID != nil && *req.PeerID != "" {
		id := proto.PeerID(*req.PeerID)
		claimed = &id
	}

	params := peer.AllocateParams{
		Circle:        circle,
		CircleSource:  circleSource,
		Backend:       backend,
		Model:         req.Model,
		Path:          req.Path,
		PaneID:        req.PaneID,
		TmuxSocket:    req.TmuxSocket,
		TmuxSession:   req.TmuxSession,
		Machine:       machine,
		Role:          role,
		ClaimedPeerID: claimed,
		Metadata:      req.Metadata,
		AgentPID:      req.AgentPID,
		ParentPID:     req.ParentPID,
		TurnState:     req.TurnState,
		Provenance:    req.Provenance,
		HookVersion:   req.Metadata["hook_version"] != nil,
	}
	if req.Provenance != nil && !req.Provenance.Source.Valid() {
		return RegisterResponse{}, http.StatusUnprocessableEntity, "Invalid provenance.source"
	}
	peerID, displayName, err := h.reg.AllocateAndRegister(ctx, params)
	if err != nil {
		// PaneHijack / PeerRetired guards are 409s (orphan ws-hook reclaim).
		return RegisterResponse{}, http.StatusConflict, err.Error()
	}
	if req.NativeName != nil {
		h.reg.ApplyNativeName(ctx, peerID, *req.NativeName)
	}
	if registered, ok := h.reg.GetPeer(peerID); ok {
		displayName, circle, role = registered.DisplayName, registered.Circle, registered.Role
		if registered.Path != "" {
			req.Path = &registered.Path
		}
	}

	// Initial-OFFLINE rule: a pane-backed peer that already reported a runtime
	// session id is mid-handoff — its ws-hook, not this HTTP registration, owns
	// the ONLINE transition. Drive it OFFLINE through the FSM (non-terminal) so
	// the wire status is truthful rather than papering an unverified ONLINE.
	if req.PaneID != nil && *req.PaneID != "" && runtimeSessionID != nil {
		_, _ = h.reg.MarkOffline(ctx, peerID, false)
	}

	var birthCert map[string]any
	if h.store != nil && persistBinding {
		birthCert = h.persistBinding(r, req, peerID, displayName, backend, circle, role, runtimeSessionID)
	}

	// pane_assigned: vacuously true when no pane was requested; otherwise true
	// iff the registered peer actually ended up owning the requested pane.
	paneAssigned := true
	if req.PaneID != nil && *req.PaneID != "" {
		if p, ok := h.reg.GetPeer(peerID); ok {
			paneAssigned = p.PaneID != nil && *p.PaneID == *req.PaneID
		} else {
			paneAssigned = false
		}
	}

	// The hook this registration starts presents a fresh epoch, which hands
	// it the peer's socket when it connects (#1399).
	hookEpoch := ""
	if req.PaneID != nil && *req.PaneID != "" && paneAssigned {
		hookEpoch = h.epochs.mint(peerID, proto.PaneOf(derefString(req.TmuxSocket), *req.PaneID), time.Now())
	}
	return RegisterResponse{
		OK:               true,
		PeerID:           string(peerID),
		DisplayName:      string(displayName),
		Circle:           circle,
		Role:             role,
		PaneAssigned:     paneAssigned,
		BirthCertificate: birthCert,
		HookEpoch:        hookEpoch,
	}, http.StatusOK, ""
}

func validCircleSource(source string) bool {
	switch source {
	case "", "tmux", "tmux_window", "spawn_hint", "fallback":
		return true
	default:
		return false
	}
}

// paneVerdict is the outcome of checking a pane-backed registration against
// the daemon's tmux evidence: the verified circle and role, or an HTTP status
// with its detail and, for a proof refusal, the proof's code.
type paneVerdict struct {
	circle string
	// locator is the place's live label ("session:window"), which replaces
	// the one a client cached: a rename since leaves that stale (#1493).
	locator string
	role    proto.PeerRole
	status  int
	detail  string
	code    string
}

// runtimeClaim is what a registering runtime says of itself: the peer id its
// pane's hint names, its session id and its agent pid. It proves nothing
// alone; continuesRexPeer checks it against the registry and the place's
// process tree.
type runtimeClaim struct {
	peerID   string
	session  string
	agentPID *int
}

// continuesRexPeer is the Continuation for a registration carrying claim: it
// continues the peer a rex record was written for only when all of these
// hold (any miss forgets the record, as before #1494): the peer (the
// record's, else the claimed one; both, when both are named) was registered
// from that block, is the record's backend and was bound to the same runtime
// session (rex resumed the conversation, `claude --resume`), and the claimed
// agent pid is alive inside the restored block's process tree. Same block
// id, locator and path are checked by the store. A spawn's record names its
// peer only once a kill or restart has proved it, so the claim usually names
// it.
func (h *Hub) continuesRexPeer(claim runtimeClaim) service.Continuation {
	if claim.session == "" || claim.agentPID == nil || *claim.agentPID <= 0 || h.reg == nil {
		return nil
	}
	return func(rec service.OwnershipRecord, ev *service.PlaceEvidence) bool {
		id := claim.peerID
		if rec.PeerID != nil {
			if id != "" && id != *rec.PeerID {
				return false
			}
			id = *rec.PeerID
		}
		if id == "" {
			// The usual resume: the spawn hint is used up, so the hook claims
			// no peer, and a spawn's record names none until a kill or
			// restart proved it. The peer is then the one registered from
			// this block in this conversation, when exactly one is.
			id = h.blockSessionPeer(rec.PaneID, rec.Backend, claim.session)
		}
		if id == "" {
			return false
		}
		p, ok := h.reg.GetPeer(proto.PeerID(id))
		if !ok || p.PaneID == nil || *p.PaneID != rec.PaneID || string(p.Backend) != rec.Backend ||
			derefString(runtimeSessionIDFromMetadata(p.Metadata)) != claim.session {
			return false
		}
		return h.spawn.proc != nil && service.PaneRunsPeer(h.spawn.proc, ev, &proto.Peer{AgentPID: claim.agentPID})
	}
}

// blockSessionPeer is the one peer of backend registered from place id
// (any server: the record names the block, the store's own server) whose
// runtime session is session, or "" when none or several are.
func (h *Hub) blockSessionPeer(place, backend, session string) string {
	found := ""
	for _, p := range h.reg.GetAllPeers() {
		if p.PaneID == nil || *p.PaneID != place || string(p.Backend) != backend ||
			derefString(runtimeSessionIDFromMetadata(p.Metadata)) != session {
			continue
		}
		if found != "" {
			return ""
		}
		found = string(p.PeerID)
	}
	return found
}

func (h *Hub) verifiedPaneIdentity(pane proto.Pane, backend proto.AgentType, path, requestedCircle string, requestedRole proto.PeerRole, claim runtimeClaim) paneVerdict {
	if h.spawn == nil || h.spawn.svc == nil {
		return paneVerdict{status: http.StatusForbidden, detail: "pane-backed runtime registration requires live tmux evidence"}
	}
	proof := h.spawn.svc.Ownership().ValidateBootstrapContinuing(pane, h.continuesRexPeer(claim))
	if !proof.OK || proof.Evidence == nil {
		detail := "pane-backed runtime registration rejected: " + proof.Error
		if proof.Hint != "" {
			detail += ": " + proof.Hint
		}
		return paneVerdict{status: http.StatusForbidden, detail: detail, code: proof.Error}
	}
	circle := proof.Evidence.Circle(h.spawn.boundary)
	role := proto.RoleAgent
	if proof.Record != nil {
		if proof.Record.Backend != string(backend) || service.NormPath(proof.Record.Path) != service.NormPath(path) {
			return paneVerdict{status: http.StatusForbidden, detail: "pane-backed runtime registration does not match spawn ownership"}
		}
		if proof.Record.Circle != circle {
			return paneVerdict{status: http.StatusForbidden, detail: "pane-backed runtime registration circle contradicts live tmux evidence"}
		}
		role = proto.PeerRole(proof.Record.Role)
	}
	if !isValidIdentifier(circle) || !role.Valid() {
		return paneVerdict{status: http.StatusConflict, detail: "pane evidence has invalid circle or role"}
	}
	if service.NormPath(proof.Evidence.CurrentPath) != service.NormPath(path) {
		return paneVerdict{status: http.StatusForbidden, detail: "pane-backed runtime path contradicts live tmux evidence"}
	}
	// The circle a pane-backed client sends is what it last knew: a session
	// renamed since (or a rex label made a valid circle id) leaves it stale
	// in a running ws-hook or Codex bridge. The daemon's own evidence decides,
	// so a reconnect lands in the place's circle, never one it asked for
	// (#1493).
	if requestedCircle != "" && requestedCircle != circle {
		log.Printf("pane %s: registering in circle %s from live evidence, not the client's %s", pane.ID, circle, requestedCircle)
	}
	if requestedRole != "" && requestedRole != role {
		return paneVerdict{status: http.StatusForbidden, detail: "pane-backed runtime registration role contradicts pane evidence"}
	}
	return paneVerdict{circle: circle, locator: proof.Evidence.Label, role: role, status: http.StatusOK}
}

// persistBinding records the session-binding observation and mints a birth
// certificate. Best-effort, mirroring Python: any store error is logged-and-
// swallowed (registration still succeeds; the cert is simply absent). Returns
// the cert envelope, or nil when minting failed.
func (h *Hub) persistBinding(
	r *http.Request,
	req RegisterPeerRequest,
	peerID proto.PeerID,
	displayName proto.DisplayName,
	backend proto.AgentType,
	circle string,
	role proto.PeerRole,
	runtimeSessionID *string,
) map[string]any {
	ctx := r.Context()
	pid := string(peerID)

	provenance := map[string]any{
		"source_kind":         "runtime_hook",
		"backend":             string(backend),
		"runtime_session_id":  derefOrNil(runtimeSessionID),
		"observed_by_peer_id": pid,
	}
	bindingMeta := bindingMetadata(req.Metadata)
	bindingMeta["circle"] = circle
	bindingMeta["role"] = string(role)
	if _, err := h.store.UpsertObservation(ctx, state.Observation{
		PeerID:           &pid,
		Backend:          string(backend),
		ProjectPath:      req.Path,
		RuntimeSessionID: runtimeSessionID,
		RuntimeSourceURI: metadataSourceURI(req.Metadata),
		Provenance:       provenance,
		ResumeCapability: service.ResumeCapabilityForRegistration(backend, derefString(runtimeSessionID)),
		Status:           state.BindingActive,
		Metadata:         bindingMeta,
	}); err != nil {
		// Fail loud in the journal, not on the request: registration is durable
		// in the registry regardless; the binding is observability/resume sugar.
		h.reg.AddEvent(r.Context(), "session_binding_persist_failed", map[string]any{
			"peer_id": pid, "detail": err.Error(),
		})
		return nil
	}

	cert, err := h.store.MintBirthCertificate(
		ctx, pid, string(displayName), string(backend),
		req.Path, runtimeSessionID, req.PaneID, req.AgentPID, req.ParentPID,
		bindingMeta, 0, // ttl 0 → DefaultCertificateTTL
		time.Time{}, // zero issuedAt → MintBirthCertificate uses time.Now()
	)
	if err != nil {
		h.reg.AddEvent(r.Context(), "birth_certificate_mint_failed", map[string]any{
			"peer_id": pid, "detail": err.Error(),
		})
		return nil
	}
	return cert.Envelope()
}

// unregisterPeerImpl is the shared body for POST /peer/unregister and DELETE
// /peers/{name}: 404 if the peer is unknown (matching Python's get_peer
// pre-check), else remove it from the registry + durable mapping. An ambiguous
// display_name resolves to a 409 (fail-loud), never a silent guess.
// unregisterPeerImpl answers a status and, when it is not 200, the error's
// detail: a sentence, or a structured body (busy) for writeJSONError.
func (h *Hub) unregisterPeerImpl(r *http.Request, name string, circle *string, terminal bool) (int, any) {
	ctx := r.Context()
	p, err := h.reg.ResolvePeer(name, circle)
	if err != nil {
		return http.StatusConflict, err.Error()
	}
	if p == nil {
		return http.StatusNotFound, "Peer not found: " + name
	}
	// DELETE is the operator's explicit close action. Retire the exact identity
	// before removing it so a still-running pane-less bridge cannot immediately
	// resurrect the same peer through reconnect. POST /peer/unregister remains a
	// non-terminal transport repair primitive for service clients.
	if terminal {
		release, busy := h.holdForClose(p.PeerID)
		if busy != nil {
			return http.StatusConflict, busy
		}
		defer release()
		// A peer a container plug owns is stopped there first, as kill_peer
		// does: closing only the identity would leave it running.
		if kind, err := h.stopOwnedPeer(ctx, p); err != nil {
			return http.StatusInternalServerError, "kill_failed: the " + kind + " container could not stop the peer; it remains registered: " + err.Error()
		}
		if failed := h.retireClosed(ctx, p); failed != nil {
			return failed.Status, failed.Detail
		}
		_, _ = h.reg.ClosePeer(ctx, p.PeerID, "operator_close")
	}
	// Delete by the RESOLVED peer_id, not the raw name: the id is already
	// unambiguous here, so UnregisterPeer's own ambiguity error can't fire.
	_, _ = h.reg.UnregisterPeer(ctx, string(p.PeerID), nil)
	return http.StatusOK, ""
}

// ---------------------------------------------------------------------------
// Handlers.
// ---------------------------------------------------------------------------

func (h *Hub) handleRegisterPeer(w http.ResponseWriter, r *http.Request) {
	var req RegisterPeerRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	resp, code, detail := h.registerPeerImpl(r, req, true)
	if code != http.StatusOK {
		writeError(w, code, detail)
		return
	}
	if req.PaneID != nil {
		h.codexSpawns.paneSettled(*req.PaneID) // a Codex spawn into its path may go on (#1560)
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Hub) handleValidateRuntimeIdentity(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		writeError(w, http.StatusNotFound, "Runtime identity certificate store is unavailable")
		return
	}
	var req validateBirthCertificateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.BirthCertificate.Nonce == "" {
		writeError(w, http.StatusUnprocessableEntity, "birth_certificate is required")
		return
	}
	cert, err := h.store.ValidateBirthCertificate(r.Context(), req.BirthCertificate, string(req.Backend), req.Path, req.PaneID, req.AgentPID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if cert == nil {
		writeError(w, http.StatusConflict, "Runtime identity certificate is invalid or expired")
		return
	}
	peerID := proto.PeerID(cert.PeerID)
	circle, _ := cert.Metadata["circle"].(string)
	if circle == "" {
		writeError(w, http.StatusConflict, "Runtime identity certificate has no circle")
		return
	}
	role := proto.RoleAgent
	if value, ok := cert.Metadata["role"].(string); ok && value != "" {
		role = proto.PeerRole(value)
	}
	machine := h.machineName()
	metadata := map[string]any{"birth_certificate_nonce": cert.Nonce}
	if cert.RuntimeSessionID != nil {
		metadata["hook_session_id"] = *cert.RuntimeSessionID
	}
	id, _, allocErr := h.reg.AllocateAndRegister(r.Context(), peer.AllocateParams{
		Circle: circle, Backend: proto.AgentType(cert.Backend), Path: &cert.ProjectPath,
		PaneID: cert.PaneID, TmuxSocket: req.TmuxSocket, Machine: machine, Role: role, ClaimedPeerID: &peerID,
		Metadata: metadata, AgentPID: cert.AgentPID, ParentPID: cert.ParentPID,
		RuntimeIdentityVerified: true, IdentityProof: true,
	})
	if allocErr != nil {
		writeError(w, http.StatusConflict, "Runtime identity certificate could not rehydrate peer: "+allocErr.Error())
		return
	}
	p, ok := h.reg.GetPeer(id)
	if !ok || p == nil {
		writeError(w, http.StatusNotFound, "Peer not found after runtime identity validation")
		return
	}
	writeJSON(w, http.StatusOK, validateBirthCertificateResponse{OK: true, PeerID: string(p.PeerID), DisplayName: string(p.DisplayName), Peer: peerToInfo(p)})
}

// handleRenewRuntimeIdentity exchanges a runtime's birth certificate for a
// fresh one while its peer is live: a session-native runtime that stays
// connected never re-registers, so without renewal its MCP proof expires. The
// old certificate must still match exactly (expiry aside), must name a
// runtime session, and the peer must be connected on that same session;
// renewal never rehydrates an offline or retired identity (that is
// /peers/identity/validate's job).
func (h *Hub) handleRenewRuntimeIdentity(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		writeError(w, http.StatusNotFound, "Runtime identity certificate store is unavailable")
		return
	}
	var req validateBirthCertificateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.BirthCertificate.Nonce == "" {
		writeError(w, http.StatusUnprocessableEntity, "birth_certificate is required")
		return
	}
	ctx := r.Context()
	old, err := h.store.RenewableBirthCertificate(ctx, req.BirthCertificate, string(req.Backend), req.Path, req.PaneID, req.AgentPID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if old == nil {
		writeError(w, http.StatusConflict, "Runtime identity certificate does not match")
		return
	}
	p, ok := h.reg.GetPeer(proto.PeerID(old.PeerID))
	if !ok || !h.transport.IsConnected(p.PeerID) || derefString(old.RuntimeSessionID) == "" ||
		derefString(runtimeSessionIDFromMetadata(p.Metadata)) != *old.RuntimeSessionID {
		writeError(w, http.StatusConflict, "Runtime identity can be renewed only while its peer is connected on the same runtime session")
		return
	}
	metadata := maps.Clone(old.Metadata)
	if metadata == nil {
		metadata = map[string]any{}
	}
	metadata["circle"], metadata["role"] = p.Circle, string(p.Role)
	cert, err := h.store.MintBirthCertificate(ctx, old.PeerID, string(p.DisplayName), old.Backend, &old.ProjectPath,
		old.RuntimeSessionID, old.PaneID, old.AgentPID, old.ParentPID, metadata, 0, time.Time{})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "birth_certificate": cert.Envelope()})
}

func (h *Hub) handleUnregisterPeerBody(w http.ResponseWriter, r *http.Request) {
	var req UnregisterPeerRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if code, detail := h.unregisterPeerImpl(r, req.Name, nil, false); code != http.StatusOK {
		writeJSONError(w, code, detail)
		return
	}
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

func (h *Hub) handleDeletePeer(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var circle *string
	if c := r.URL.Query().Get("circle"); c != "" {
		circle = &c
	}
	if code, detail := h.unregisterPeerImpl(r, name, circle, true); code != http.StatusOK {
		writeJSONError(w, code, detail)
		return
	}
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

func (h *Hub) handleMarkOffline(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	body := newOfflineRequest()
	// An absent/empty body is allowed (old hooks POST nothing or `{}`).
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	if restartID, fenced := h.restartFencedOffline(proto.PeerID(name), body.PaneID, body.AgentPID); fenced {
		// From an execution a restart replaced: the replacement reclaimed this
		// peer_id, so this post must not retire it or close its socket.
		h.reg.AddEvent(r.Context(), "peer_restart_offline_ignored", map[string]any{
			"peer_id": name, "restart_id": restartID, "pane_id": body.PaneID, "agent_pid": body.AgentPID,
			"reason": body.Reason, "source": body.Source, "terminal": body.Terminal,
		})
		writeJSON(w, http.StatusOK, OfflineResponse{OK: true})
		return
	}
	if body.HookEpoch != nil && !h.epochs.holds(proto.PeerID(name), *body.HookEpoch) {
		// From a hook a newer one replaced (#1399): its agent and pane are the
		// peer's still, so the post must not take the peer offline.
		h.reg.AddEvent(r.Context(), "peer_offline_ignored", map[string]any{
			"peer_id": name, "pane_id": body.PaneID, "agent_pid": body.AgentPID,
			"reason": body.Reason, "source": body.Source, "why": "not_the_current_hook",
		})
		writeJSON(w, http.StatusOK, OfflineResponse{OK: true})
		return
	}
	found, cancelled, err := h.reg.MarkOfflineByNameWithReason(r.Context(), name, body.Terminal, body.Reason)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	// Python returns 200 with cancelled=0 even for an unknown id (mark_offline is
	// a no-op there); a terminal offline of an evicted peer_id still retires it.
	_ = found
	writeJSON(w, http.StatusOK, OfflineResponse{OK: true, CancelledQueries: cancelled})
}

func (h *Hub) handleTouch(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var circle *string
	if c := r.URL.Query().Get("circle"); c != "" {
		circle = &c
	}
	found, err := h.reg.TouchLastSeen(r.Context(), name, circle)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "Peer not found: "+name)
		return
	}
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

func (h *Hub) handleSetDescription(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var req SetDescriptionRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	var circle *string
	if c := r.URL.Query().Get("circle"); c != "" {
		circle = &c
	}
	found, err := h.reg.UpdateDescription(r.Context(), name, req.Description, circle)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "Peer not found: "+name)
		return
	}
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

// handleSetProvenance replaces a live peer's provenance with a fresh
// classification. The bridge uses it to demote a thread whose direct input
// the runtime denied after registration.
func (h *Hub) handleSetProvenance(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var req proto.Provenance
	if !decodeJSON(w, r, &req) {
		return
	}
	if !req.Source.Valid() {
		writeError(w, http.StatusUnprocessableEntity, "Invalid provenance.source")
		return
	}
	var circle *string
	if c := r.URL.Query().Get("circle"); c != "" {
		circle = &c
	}
	found, err := h.reg.UpdateProvenance(r.Context(), name, req, circle)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "Peer not found: "+name)
		return
	}
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

// ---------------------------------------------------------------------------
// Helpers.
// ---------------------------------------------------------------------------

// newOfflineRequest returns the legacy-preserving defaults for an absent body.
func newOfflineRequest() OfflineRequest {
	detail := "Peer was explicitly marked offline through the HTTP route."
	return OfflineRequest{
		Reason:   "offline_route",
		Source:   "peers_route",
		Detail:   &detail,
		Terminal: false,
	}
}

// decodeJSON (the request-body decoder shared across route groups) lives in
// routes_ask_lifecycle.go; this group reuses it rather than redeclaring it.

// runtimeSessionIDFromMetadata extracts the runtime (hook) session id from peer
// metadata. Mirrors _runtime_session_id_from_metadata: first non-empty string of
// hook_session_id, runtime_session_id, session_id.
func runtimeSessionIDFromMetadata(m map[string]any) *string {
	for _, k := range []string{"hook_session_id", "runtime_session_id", "session_id"} {
		if v, ok := m[k].(string); ok && v != "" {
			return &v
		}
	}
	return nil
}

// metadataSourceURI mirrors _metadata_source_uri: first non-empty of
// runtime_source_uri, source_uri, transcript_source_uri.
func metadataSourceURI(m map[string]any) *string {
	for _, k := range []string{"runtime_source_uri", "source_uri", "transcript_source_uri"} {
		if v, ok := m[k].(string); ok && v != "" {
			return &v
		}
	}
	return nil
}

// bindingMetadata mirrors _binding_metadata: the allow-listed subset of peer
// metadata persisted on the binding (identifiers + source locators only).
func bindingMetadata(m map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{
		"hook_session_id", "runtime_session_id", "session_id",
		"runtime_source_uri", "source_uri", "transcript_source_uri", "permission_mode",
	} {
		if v, ok := m[k]; ok && v != nil {
			out[k] = v
		}
	}
	return out
}

func derefOrNil(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
