package service

// pane_ownership.go is the destructive-action proof layer for spawn/kill/restart,
// ported from repowire/spawn_ownership.py (durable JSON proof + in-memory
// spawned-pane set) plus repowire/spawn_hints.py write_hint (the codex
// circle-discovery bridge). The peer/session mapping is identity state, not
// ownership proof: a kill needs separate, revocable proof that Repowire created
// the pane. Records are written only after spawn creates a pane and removed when
// the pane dies or is killed.
//
// Identity discipline: every proof keys on peer_id, never display_name/path. The
// path is deliberately NOT sufficient for a destructive action — many peers share
// one repo path. Fail loud over silent degrade: an ambiguous or stale proof
// refuses the kill rather than guessing which pane to terminate.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/repowire/repowire/daemon-go/hooks"
	"github.com/repowire/repowire/daemon-go/proto"
)

// ownershipPath returns ~/.repowire/spawn_ownership.json, matching the Python
// config_paths.get_config_dir() layout. Honors $REPOWIRE_CONFIG_DIR for tests.
func ownershipPath() string {
	if dir := os.Getenv("REPOWIRE_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, "spawn_ownership.json")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "spawn_ownership.json"
	}
	return filepath.Join(home, ".repowire", "spawn_ownership.json")
}

// OwnershipRecord is a revocable pane-ownership record written by daemon spawn.
// Keyed by pane id, but validation also checks the identity tuple and live tmux
// evidence so a stale/reused pane id is not enough to authorize a kill. JSON
// field names match SpawnOwnershipRecord (snake_case) so the file round-trips
// with the Python daemon.
type OwnershipRecord struct {
	PaneID      string  `json:"pane_id"`
	Path        string  `json:"path"`
	Backend     string  `json:"backend"`
	Circle      string  `json:"circle"`
	Role        string  `json:"role"`
	DisplayName string  `json:"display_name"`
	TmuxSession string  `json:"tmux_session"`
	Machine     string  `json:"machine"`
	PeerID      *string `json:"peer_id"`
	// TmuxSocket is the tmux server the pane was spawned on: the daemon's own
	// (#1399). A record without one predates it and was written for the
	// daemon's own server too; a record naming another server is not this
	// daemon's to prove, probe or kill.
	TmuxSocket string `json:"tmux_socket,omitempty"`
	// Profile is the spawn profile the pane was launched with, so restart can
	// rebuild the same launch line.
	Profile string `json:"profile,omitempty"`
	// ServerEpoch is the server instance the place was spawned under, for a
	// plug whose server restores places under the same id (rex: the server's
	// start). The record proves the place only while that instance holds it.
	// Zero for tmux, whose records are judged by CreatedAt.
	ServerEpoch float64 `json:"server_epoch,omitempty"`
	// RuntimeSession is the runtime session the place's agent last
	// registered with (its hook's session id). It is what lets a rex record
	// outlive its server instance: an agent rex resumes in the block
	// registers with the same session (#1550). Empty for a record no agent
	// has registered against, or one older than the field: such a record
	// never continues.
	RuntimeSession string  `json:"runtime_session,omitempty"`
	CreatedAt      float64 `json:"created_at"`
}

// PeerAgentPIDs returns the agent pids known for p on paneID: its registered
// agent_pid, and the one the pane's ws-hook metadata records for p's peer_id
// (rejected or not: a recycled pid is still evidence the pane's proof is stale).
//
// pane is the daemon's pane the agent was proven in (on its own server).
func PeerAgentPIDs(pane proto.Pane, p *proto.Peer) []int {
	var pids []int
	if p.AgentPID != nil && *p.AgentPID > 0 {
		pids = append(pids, *p.AgentPID)
	}
	meta := hooks.ReadPaneRuntimeMetadata(pane)
	if id, _ := meta["peer_id"].(string); id != "" && id == string(p.PeerID) {
		if pid, _ := meta["agent_pid"].(float64); pid > 0 {
			pids = append(pids, int(pid))
		}
	}
	return pids
}

// sameProcess reports whether pid still names the process metadata recorded:
// its start time matches the recorded one (#536). An unreadable start time is
// not a match. Metadata without one predates the record and is taken as is.
func sameProcess(pid int, meta map[string]any) bool {
	if metaPID, _ := meta["agent_pid"].(float64); int(metaPID) != pid {
		return true // not the metadata's pid; it recorded nothing for this one
	}
	recorded, _ := meta["agent_started"].(string)
	if recorded == "" {
		return true
	}
	started, ok := hooks.ProcessStartTime(pid)
	return ok && started == recorded
}

// PaneRunsPeer reports whether the live pane runs p's agent now: one of
// PeerAgentPIDs is alive inside the pane's process tree. Pane ids, ownership
// records and pane metadata all outlive the agent that earned them; a running
// process in the pane does not. The peer's registered agent, when alive, is
// decisive: a recycled metadata pid cannot outvote it.
func PaneRunsPeer(proc ProcessControl, ev *PlaceEvidence, p *proto.Peer) bool {
	root := ev.RootPID
	if root <= 0 {
		return false
	}
	if p.AgentPID != nil && *p.AgentPID > 0 && proc.Alive(*p.AgentPID) {
		return proc.InTree(*p.AgentPID, root)
	}
	pane := LocalPane(ev.PlaceID) // ev is the daemon's own server's evidence
	meta := hooks.ReadPaneRuntimeMetadata(pane)
	for _, pid := range PeerAgentPIDs(pane, p) {
		if proc.Alive(pid) && proc.InTree(pid, root) && sameProcess(pid, meta) {
			return true
		}
	}
	return false
}

// recordPredatesServer reports whether an ownership record was written under
// another server than the live one, i.e. it belongs to a pane id recycled by a
// new server and is stale by construction. A tmux record is stale when it was
// written before the live server started. A rex block's record names the
// server instance it was written under, and anything else is stale: another
// instance, none recorded, or no live evidence to compare.
func recordPredatesServer(rec OwnershipRecord, ev *PlaceEvidence) bool {
	if rec.ServerEpoch != 0 || proto.IsRexBlock(rec.PaneID) {
		return ev == nil || ev.Epoch != rec.ServerEpoch
	}
	return ev != nil && ev.Epoch > 0 && rec.CreatedAt > 0 && rec.CreatedAt < ev.Epoch
}

// OwnershipValidation is the result of validating a durable ownership record.
// Error ∈ {missing_ownership, ambiguous_ownership, ownership_machine_mismatch,
// ownership_peer_mismatch, ownership_identity_mismatch, pane_not_live,
// pane_identity_mismatch, ownership_unbound}.
type OwnershipValidation struct {
	// Carry is a rex record's move to the live server instance, staged
	// by ValidateBootstrapClaiming for the caller to commit (#1550).
	Carry    *RexCarry
	OK       bool
	Record   *OwnershipRecord
	Evidence *PlaceEvidence
	Error    string
	Hint     string
	// Unanswered is why the place's server did not answer: nothing was
	// decided about the place, and a caller retries (#1496).
	Unanswered error
}

// unanswered is the validation of rec's place (or a bare place, when rec is
// nil) whose server did not answer.
func unanswered(rec *OwnershipRecord, err error) OwnershipValidation {
	return OwnershipValidation{Record: rec, Error: "tmux_unavailable", Unanswered: err,
		Hint: "tmux did not answer (" + err.Error() + "); nothing was decided about the pane. Retry once tmux answers."}
}

// PaneOwnership is the durable spawn-proof store plus the in-memory spawned-pane
// set. Backed by ~/.repowire/spawn_ownership.json (atomic temp+rename) and an
// in-process set of pane ids spawned this daemon life. Mirrors the module-level
// functions + _SPAWNED_PANE_IDS in Python.
//
// Every pane is a proto.Pane, never a bare id (#1399): the store records,
// probes and kills panes on the daemon's own tmux server only, so a pane on
// any other server is never found, matched or proved here, whatever its id.
type PaneOwnership interface {
	Record(rec OwnershipRecord)
	Forget(pane proto.Pane)
	UpdatePlacement(pane proto.Pane, tmuxSession, circle string)
	MarkSpawned(pane proto.Pane, epoch float64)
	IsSpawned(pane proto.Pane) bool
	// Probing is a view of the store that reads places through probe: a
	// proof that has read a place passes a probe answering with that
	// reading, so it reads the place once.
	Probing(probe func(proto.Pane) (*PlaceEvidence, error)) PaneOwnership
	ValidateBootstrap(pane proto.Pane) OwnershipValidation
	// ValidateBootstrapClaiming is ValidateBootstrap for a registration that
	// says which runtime it is, so a rex record from an earlier server
	// instance can be judged for it (#1550).
	ValidateBootstrapClaiming(pane proto.Pane, claim RuntimeClaim) OwnershipValidation
	// CommitCarry moves a rex record to its new server instance once the
	// registration it was judged for has been accepted.
	CommitCarry(c RexCarry) bool
	// BindRuntimeSession records session on pane's record, once a
	// registration proved by it has been accepted; with onlyEmpty, only on
	// a record that holds none yet.
	BindRuntimeSession(pane proto.Pane, session string, onlyEmpty bool)
	ValidateForPeer(p *proto.Peer) OwnershipValidation
	BackfillPeerID(p *proto.Peer, v OwnershipValidation)
	SetRoleForPeer(p *proto.Peer, role proto.PeerRole) int
	PruneDead() int
}

// fileOwnership is the production PaneOwnership: a JSON-file-backed record store
// guarded by a mutex, plus the in-memory spawned set. The tmux seam is injected
// so tests can fake pane probing without a real tmux server.
type fileOwnership struct {
	*ownershipStore
	selfMachine string
	probe       func(place proto.Pane) (*PlaceEvidence, error)
	proc        ProcessControl
	// local is a pane id on the daemon's own tmux server (LocalPane; tests
	// replace it).
	local func(id string) proto.Pane
}

// probeOwn reads place id on the daemon's own server. While tmux says no
// server runs there, the daemon's server has no panes: id is gone, not
// unanswered, so a record from before #1399 (no server named) does not hold
// a kill retryable until a server starts (#1513). A discovery that got no
// answer still probes, and so reads unanswered.
//
// "No server" is the socket and its discovery's outcome read together
// (LocalServerState): a discovery between two reads, which found a server
// or got no answer, can never pair a stale outcome with a fresh socket
// (#1513 review).
func (o *fileOwnership) probeOwn(id string) (*PlaceEvidence, error) {
	pane := o.local(id)
	if pane.Socket == "" && !proto.IsRexBlock(id) {
		socket, unread := LocalServerState()
		if socket == "" && unread == nil {
			return nil, nil
		}
		if socket != "" {
			pane.Socket = socket
		}
	}
	return o.probe(pane)
}

// ownershipStore is the state every view of a fileOwnership shares.
type ownershipStore struct {
	mu   sync.Mutex
	path string
	// spawned maps a pane id to the server instance it was spawned under
	// (MarkSpawned's epoch; 0 for tmux).
	spawned map[string]float64
}

// ownServer reports whether pane is on the daemon's own tmux server, the only
// one whose panes this store probes (bare tmux) and proves (#1399). A pane
// whose server is unknown is not.
func (o *fileOwnership) ownServer(pane proto.Pane) bool { return pane.Same(o.local(pane.ID)) }

// recordOwn reports whether rec was written for the daemon's own server.
func (o *fileOwnership) recordOwn(rec OwnershipRecord) bool {
	return rec.TmuxSocket == "" || o.ownServer(proto.Pane{Socket: rec.TmuxSocket, ID: rec.PaneID})
}

// foreignPane is the refusal for a peer pane this daemon cannot prove: on
// another tmux server, or on one it does not know (#1399).
func foreignPane(pane proto.Pane, local proto.Pane) OwnershipValidation {
	if pane.Socket == "" {
		return OwnershipValidation{Error: "rehook_first",
			Hint: "The peer's tmux server is not known (it registered from an older hook or plugin); run `repowire peers rehook` for it, or restart the agent, then retry."}
	}
	return OwnershipValidation{Error: "foreign_tmux_server",
		Hint: fmt.Sprintf("The peer's pane is on tmux server %s; the daemon controls panes only on its own server (%s). Stop or restart the agent from its own tmux session; see #1400.", pane.Socket, firstNonEmpty(local.Socket, "none running"))}
}

// NewFileOwnership constructs the file-backed ownership store. selfMachine is the
// daemon's hostname (records written on another host are rejected). probe is the
// place-evidence seam (the Container's Probe in main; a fake in tests). A
// nil probe defaults to ProbePlace.
func NewFileOwnership(selfMachine string, probe func(place proto.Pane) (*PlaceEvidence, error)) *fileOwnership {
	if probe == nil {
		probe = ProbePlace
	}
	return &fileOwnership{
		ownershipStore: &ownershipStore{path: ownershipPath(), spawned: make(map[string]float64)},
		selfMachine:    selfMachine,
		probe:          probe,
		proc:           NewProcessControl(),
		local:          LocalPane,
	}
}

// WithProcessControl sets the process table the store reads an agent's
// liveness and tree from (a fake in tests).
func (o *fileOwnership) WithProcessControl(proc ProcessControl) *fileOwnership {
	o.proc = proc
	return o
}

// Probing implements PaneOwnership.
func (o *fileOwnership) Probing(probe func(proto.Pane) (*PlaceEvidence, error)) PaneOwnership {
	view := *o
	view.probe = probe
	return &view
}

// MarkSpawned adds a pane id to the in-process spawned set (the strongest, but
// daemon-lifetime-only, destructive proof), under the server instance it was
// spawned in (SpawnResult.Epoch: 0 for tmux). Idempotent.
func (o *fileOwnership) MarkSpawned(pane proto.Pane, epoch float64) {
	if !o.ownServer(pane) {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.spawned[pane.ID] = epoch
}

// IsSpawned reports whether pane, on the daemon's own server, is in the
// in-process spawned set. A pane on another server never is, whatever its id.
// A rex block is only while the server instance it was spawned under holds
// it, which takes a conclusive probe: a restarted rex server restores the
// block under its id with another process in it, and a probe rex did not
// answer cannot tell the two apart.
func (o *fileOwnership) IsSpawned(pane proto.Pane) bool {
	if !o.ownServer(pane) {
		return false
	}
	o.mu.Lock()
	epoch, ok := o.spawned[pane.ID]
	o.mu.Unlock()
	if !ok || !proto.IsRexBlock(pane.ID) {
		return ok
	}
	ev, err := o.probe(pane)
	return err == nil && epoch != 0 && ev != nil && ev.Epoch == epoch
}

// Record persists proof that Repowire spawned rec.PaneID. Path is normalized and
// CreatedAt defaulted (matching SpawnOwnershipRecord.__post_init__). No-op on an
// empty pane id.
func (o *fileOwnership) Record(rec OwnershipRecord) {
	if rec.PaneID == "" {
		return
	}
	rec.Path = NormPath(rec.Path)
	if rec.CreatedAt == 0 {
		rec.CreatedAt = float64(time.Now().UnixNano()) / 1e9
	}
	if rec.Machine == "" {
		rec.Machine = o.selfMachine
	}
	if rec.TmuxSocket == "" {
		rec.TmuxSocket = o.local(rec.PaneID).Socket // spawned on the daemon's own server
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	records := o.loadLocked()
	records[rec.PaneID] = rec
	o.saveLocked(records)
}

// Forget removes any durable proof for paneID AND discards it from the spawned
// set (mirrors forget_spawn_ownership + the _SPAWNED_PANE_IDS.discard in
// forget_spawned_pane). Idempotent.
func (o *fileOwnership) Forget(pane proto.Pane) {
	if !o.ownServer(pane) {
		return
	}
	paneID := pane.ID
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.spawned, paneID)
	records := o.loadLocked()
	if _, ok := records[paneID]; ok {
		delete(records, paneID)
		o.saveLocked(records)
	}
}

// UpdatePlacement keeps durable proof aligned with tmux renames.
func (o *fileOwnership) UpdatePlacement(pane proto.Pane, tmuxSession, circle string) {
	if !o.ownServer(pane) || tmuxSession == "" {
		return
	}
	paneID := pane.ID
	o.mu.Lock()
	defer o.mu.Unlock()
	records := o.loadLocked()
	record, ok := records[paneID]
	if !ok || !o.recordOwn(record) || (record.TmuxSession == tmuxSession && (circle == "" || record.Circle == circle)) {
		return
	}
	record.TmuxSession = tmuxSession
	if circle != "" {
		record.Circle = circle
	}
	records[paneID] = record
	o.saveLocked(records)
}

// ValidateBootstrap returns live tmux evidence for initial registration. A
// durable ownership record, when present, additionally proves the spawn role.
//
// The pane is probed on the daemon's own tmux server, so a pane that names
// another server is refused rather than judged by the evidence of the
// daemon's same-numbered pane (#1399). One whose server is unknown (a client
// that predates tmux_socket) is taken to be on the daemon's own, as before:
// registration is not destructive, and those clients have no other server.
func (o *fileOwnership) ValidateBootstrap(pane proto.Pane) OwnershipValidation {
	return o.ValidateBootstrapClaiming(pane, RuntimeClaim{})
}

// RuntimeClaim is what a registering runtime says of itself: its session id
// and agent pid. It proves nothing alone; the store judges it against the
// record and the place's live evidence.
type RuntimeClaim struct {
	Session  string
	AgentPID int
}

// RexCarry is a rex record's move from server instance From to To (0: the
// record is forgotten), staged by a bootstrap validation and committed once
// the registry has accepted the registration it was judged for.
type RexCarry struct {
	PaneID   string
	From, To float64
}

// ValidateBootstrapClaiming is ValidateBootstrap, except that a rex record
// from an earlier server instance is judged for claim rather than forgotten
// outright. rex restores a block under its id after a server restart and
// resumes a Claude Code there; that agent registers with the session the
// record holds. The judgement uses the record and the live block only:
//   - no session in the claim: the record stays, pending, and grants this
//     registration nothing (a ws connect, an MCP lazy registration);
//   - the record's session, the claimed agent alive in the block's process
//     tree, and the block's locator and path the record's: the record is
//     returned under the new instance with OwnershipValidation.Carry, for the
//     caller to commit once the registration is accepted;
//   - anything else, including a record with no session: forgetting it is
//     staged the same way.
func (o *fileOwnership) ValidateBootstrapClaiming(pane proto.Pane, claim RuntimeClaim) OwnershipValidation {
	if pane.ID == "" {
		return OwnershipValidation{Error: "missing_ownership", Hint: "Pane-backed registration requires a pane id."}
	}
	if pane.Socket != "" && !o.ownServer(pane) {
		refusal := foreignPane(pane, o.local(pane.ID))
		refusal.Hint = fmt.Sprintf("The agent's pane is on tmux server %s, and this daemon registers panes only on its own server (%s): run the agent in the daemon's tmux server, or see #1400.",
			pane.Socket, firstNonEmpty(o.local(pane.ID).Socket, "none running"))
		return refusal
	}
	paneID := pane.ID
	ev, err := o.probeOwn(paneID)
	if err != nil {
		return unanswered(nil, err)
	}
	if ev == nil {
		return OwnershipValidation{Error: "pane_not_live", Hint: "The pane is not visible in tmux."}
	}
	o.mu.Lock()
	rec, ok := o.loadLocked()[paneID]
	o.mu.Unlock()
	if !ok || !o.recordOwn(rec) {
		return OwnershipValidation{OK: true, Evidence: ev}
	}
	if rec.Machine != "" && rec.Machine != o.selfMachine {
		return OwnershipValidation{Record: &rec, Evidence: ev, Error: "ownership_machine_mismatch", Hint: "Ownership proof was written on a different host."}
	}
	// tmux pane ids are only unique for the lifetime of one tmux server. A pane
	// such as %26 can therefore inherit an ownership record written for an old,
	// now-unrelated pane after tmux restarts. That record must not block a
	// normal hook bootstrap: without it, this exact live pane would already be
	// allowed to register from tmux evidence alone. A record older than the
	// live server is stale by construction; so is one naming a different tmux
	// session. A window rename within the same session on the same server
	// remains a fail-loud mismatch until UpdatePlacement has reconciled the proof.
	if proto.IsRexBlock(paneID) && rec.ServerEpoch != 0 && ev.Epoch > rec.ServerEpoch {
		if claim.Session == "" {
			// Nothing to judge by: pending for a registration that can,
			// granting this one nothing. Every other proof refuses the
			// record while it is from the old instance (#1546).
			return OwnershipValidation{OK: true, Evidence: ev}
		}
		if rec.RuntimeSession != "" && rec.RuntimeSession == claim.Session && claim.AgentPID > 0 &&
			ev.Label == rec.TmuxSession && NormPath(ev.CurrentPath) == NormPath(rec.Path) &&
			o.proc != nil && PaneRunsPeer(o.proc, ev, &proto.Peer{AgentPID: &claim.AgentPID}) {
			moved := rec
			moved.ServerEpoch = ev.Epoch
			return OwnershipValidation{OK: true, Record: &moved, Evidence: ev, Carry: &RexCarry{PaneID: paneID, From: rec.ServerEpoch, To: ev.Epoch}}
		}
		// Another runtime in the block: the record goes, but only once
		// this registration is accepted, so a refused one deletes nothing
		// (#1570 review). Staged like a move, to no instance.
		return OwnershipValidation{OK: true, Evidence: ev, Carry: &RexCarry{PaneID: paneID, From: rec.ServerEpoch}}
	}
	if recordPredatesServer(rec, ev) || (tmuxSessionName(rec.TmuxSession) != "" && ev.SessionName != "" && !inSession(rec.TmuxSession, ev.SessionName)) {
		o.Forget(o.local(paneID))
		return OwnershipValidation{OK: true, Evidence: ev}
	}
	if ev.Label != rec.TmuxSession || NormPath(ev.CurrentPath) != NormPath(rec.Path) {
		return OwnershipValidation{Record: &rec, Evidence: ev, Error: "pane_identity_mismatch", Hint: "Live tmux pane evidence does not match the ownership proof."}
	}
	return OwnershipValidation{OK: true, Record: &rec, Evidence: ev}
}

// inSession reports whether locator ("session:window") is in session. A
// prefix, not a split at the first ":": a rex session label may hold ":"
// (#1493 review); a tmux session name never does, so for tmux it is the
// same as comparing the part before the first ":".
func inSession(locator, session string) bool {
	return locator == session || strings.HasPrefix(locator, session+":")
}

func tmuxSessionName(target string) string {
	session, _, _ := strings.Cut(target, ":")
	return session
}

// ValidateForPeer ports _effective_ownership_validation: a direct valid pane
// proof wins; a failed direct validation falls back to the unique
// identity-correlated proof (find_spawn_ownership_for_peer). This is the seam the
// routes call.
//
// A peer whose pane is on another tmux server, or on one not known, proves
// nothing here (#1399): the records and the probe are the daemon's server's.
func (o *fileOwnership) ValidateForPeer(p *proto.Peer) OwnershipValidation {
	var direct *OwnershipValidation
	if pane := proto.PeerPane(p); pane.ID != "" && !o.ownServer(pane) {
		return foreignPane(pane, o.local(pane.ID))
	}
	if p.PaneID != nil && *p.PaneID != "" {
		v := o.validateDirect(p)
		if v.OK || v.Unanswered != nil {
			// A pane whose server did not answer is not asked about again
			// through the fallback: that would only stall as long again.
			return v
		}
		direct = &v
	}
	adopted := o.findForPeer(p)
	if adopted.OK {
		o.BackfillPeerID(p, adopted)
	}
	// A candidate whose server did not answer may be the peer's live pane:
	// that outweighs a failed direct read, or a stale pane read gone would
	// let the peer be closed with its agent still running.
	if adopted.OK || direct == nil || adopted.Error == "ambiguous_ownership" || adopted.Unanswered != nil {
		return adopted
	}
	return *direct
}

// validateDirect ports validate_spawn_ownership: the peer's pane_id must have a
// durable record on this machine for this peer, matching backend/path/circle
// (and role, for a record not bound to the peer's id) AND backed by live tmux
// evidence.
func (o *fileOwnership) validateDirect(p *proto.Peer) OwnershipValidation {
	paneID := ""
	if p.PaneID != nil {
		paneID = *p.PaneID
	}
	if paneID == "" {
		return OwnershipValidation{Error: "missing_ownership",
			Hint: "Peer has no pane id, so Repowire cannot prove a pane to kill."}
	}
	o.mu.Lock()
	rec, ok := o.loadLocked()[paneID]
	o.mu.Unlock()
	if !ok || !o.recordOwn(rec) {
		return OwnershipValidation{Error: "missing_ownership",
			Hint: "No durable Repowire spawn ownership proof exists for this pane."}
	}
	if rec.Machine != "" && rec.Machine != o.selfMachine {
		return OwnershipValidation{Record: &rec, Error: "ownership_machine_mismatch",
			Hint: "Ownership proof was written on a different host."}
	}
	// A rex block outlives its server instance: a record from an earlier
	// one is stale whoever it names, and must not veto the block's live
	// proof by its identity (#1546 review). It is read first, as stale.
	if proto.IsRexBlock(paneID) && rec.ServerEpoch != 0 {
		ev, err := o.probeOwn(paneID)
		if err != nil {
			return unanswered(&rec, err)
		}
		if ev == nil || recordPredatesServer(rec, ev) {
			return OwnershipValidation{Record: &rec, Error: "pane_not_live",
				Hint: "The recorded rex block is gone, or is from an earlier rex server instance; refusing to use stale proof."}
		}
	}
	if rec.PeerID != nil && *rec.PeerID != string(p.PeerID) {
		return OwnershipValidation{Record: &rec, Error: "ownership_peer_mismatch",
			Hint: "Ownership proof belongs to a different peer id."}
	}
	if !o.recordMatchesIdentity(rec, p) {
		return OwnershipValidation{Record: &rec, Error: "ownership_identity_mismatch",
			Hint: "Ownership proof no longer matches the peer backend/path/circle (or role, for a record not bound to this peer)."}
	}
	ev, err := o.probeOwn(paneID)
	if err != nil {
		return unanswered(&rec, err)
	}
	if ev == nil || recordPredatesServer(rec, ev) {
		return OwnershipValidation{Record: &rec, Error: "pane_not_live",
			Hint: "The recorded pane is not visible in tmux (or predates the running tmux server); refusing to use stale proof."}
	}
	if ev.Label != rec.TmuxSession || NormPath(ev.CurrentPath) != NormPath(rec.Path) {
		return OwnershipValidation{Record: &rec, Evidence: ev, Error: "pane_identity_mismatch",
			Hint: "Live tmux pane evidence does not match the ownership proof."}
	}
	if rec.PeerID == nil && !PaneRunsPeer(o.proc, ev, p) {
		return OwnershipValidation{Record: &rec, Evidence: ev, Error: "ownership_unbound", Hint: unboundHint}
	}
	return OwnershipValidation{OK: true, Record: &rec, Evidence: ev}
}

const unboundHint = "The ownership proof names no peer and the pane does not run this peer's agent; refusing to kill whatever runs there now."

// findForPeer ports find_spawn_ownership_for_peer: after a daemon restart the
// rehydrated peer may have no/stale pane fields, so correlate by identity tuple
// + live tmux evidence. Refuses to guess when more than one record matches.
func (o *fileOwnership) findForPeer(p *proto.Peer) OwnershipValidation {
	o.mu.Lock()
	records := o.loadLocked()
	o.mu.Unlock()

	var matches, unread []OwnershipValidation
	sawIdentity, sawDead, sawMismatch, sawUnbound := false, false, false, false
	for _, rec := range records {
		if rec.Machine != "" && rec.Machine != o.selfMachine {
			continue
		}
		if rec.PeerID != nil && *rec.PeerID != string(p.PeerID) {
			continue
		}
		if !o.recordMatchesIdentity(rec, p) {
			continue
		}
		if !o.recordOwn(rec) {
			// With the daemon's own server unknown because tmux did not
			// answer, a record is not known to be another server's: it may
			// be the match, so it is unread, never passed over.
			if o.local(rec.PaneID).Socket == "" {
				if err := LocalServerUnread(); err != nil {
					r := rec
					unread = append(unread, unanswered(&r, err))
				}
			}
			continue
		}
		sawIdentity = true
		ev, err := o.probeOwn(rec.PaneID)
		if err != nil {
			// A candidate whose server did not answer may be the match: no
			// other candidate is chosen, and none is called dead.
			r := rec
			unread = append(unread, unanswered(&r, err))
			continue
		}
		if ev == nil || recordPredatesServer(rec, ev) {
			sawDead = true
			continue
		}
		if ev.Label != rec.TmuxSession || NormPath(ev.CurrentPath) != NormPath(rec.Path) {
			sawMismatch = true
			continue
		}
		// The tuple is shared by every peer in the project; a record that names
		// no peer only adopts one whose agent the pane provably runs.
		if rec.PeerID == nil && !PaneRunsPeer(o.proc, ev, p) {
			sawUnbound = true
			continue
		}
		r := rec
		e := ev
		matches = append(matches, OwnershipValidation{OK: true, Record: &r, Evidence: e})
	}

	switch {
	case len(unread) > 0:
		return unread[0]
	case len(matches) == 1:
		return matches[0]
	case len(matches) > 1:
		return OwnershipValidation{Error: "ambiguous_ownership",
			Hint: "Multiple durable Repowire spawn ownership proofs match this peer identity; refusing to guess which pane to kill."}
	case sawDead:
		return OwnershipValidation{Error: "pane_not_live",
			Hint: "The recorded pane is not visible in tmux; refusing to use stale proof."}
	case sawMismatch:
		return OwnershipValidation{Error: "pane_identity_mismatch",
			Hint: "Live tmux pane evidence does not match the ownership proof."}
	case sawUnbound:
		return OwnershipValidation{Error: "ownership_unbound", Hint: unboundHint}
	case sawIdentity:
		return OwnershipValidation{Error: "missing_ownership",
			Hint: "No live durable Repowire spawn ownership proof matches this peer."}
	default:
		return OwnershipValidation{Error: "missing_ownership",
			Hint: "No durable Repowire spawn ownership proof exists for this peer identity."}
	}
}

// BackfillPeerID ports backfill_ownership_peer_id: persist peer_id onto a record
// that lost it across restart, once uniquely correlated. No-op unless the peer
// has an id, the validation is OK, and the record currently lacks a peer_id.
func (o *fileOwnership) BackfillPeerID(p *proto.Peer, v OwnershipValidation) {
	if p.PeerID == "" || !v.OK || v.Record == nil || v.Record.PeerID != nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	records := o.loadLocked()
	rec, ok := records[v.Record.PaneID]
	if !ok || rec.PeerID != nil {
		return
	}
	id := string(p.PeerID)
	rec.PeerID = &id
	records[v.Record.PaneID] = rec
	o.saveLocked(records)
}

// SetRoleForPeer keeps the role on p's ownership records in step with the
// registry after a role change (claim-role, or demotion of a previous holder),
// so a later re-registration from that pane comes back with the new role.
// A record at p's pane that names no peer is first bound to p when it proves
// p in every way but the role being changed (the destructive-proof checks:
// host, backend/path/circle, live pane, the pane runs p's agent). Returns the
// number of records changed.
func (o *fileOwnership) SetRoleForPeer(p *proto.Peer, role proto.PeerRole) int {
	if p == nil || p.PeerID == "" || !role.Valid() {
		return 0
	}
	if p.PaneID != nil && *p.PaneID != "" {
		o.mu.Lock()
		rec, ok := o.loadLocked()[*p.PaneID]
		o.mu.Unlock()
		if ok && rec.PeerID == nil && o.recordOwn(rec) && o.ownServer(proto.PeerPane(p)) {
			asRecorded := *p
			asRecorded.Role = proto.PeerRole(rec.Role)
			if v := o.validateDirect(&asRecorded); v.OK {
				o.BackfillPeerID(p, v)
			}
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	records := o.loadLocked()
	changed := 0
	for pane, rec := range records {
		if rec.PeerID == nil || *rec.PeerID != string(p.PeerID) || rec.Role == string(role) {
			continue
		}
		rec.Role = string(role)
		records[pane] = rec
		changed++
	}
	if changed > 0 {
		o.saveLocked(records)
	}
	return changed
}

// PruneDead drops records whose pane is no longer live in tmux (lazy-repair
// hook). Returns the number removed. Mirrors prune_dead_ownership.
func (o *fileOwnership) PruneDead() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	records := o.loadLocked()
	var dead []string
	for paneID, rec := range records {
		// A record whose server did not answer is kept: only its own
		// server's word that the pane is gone prunes it.
		if ev, err := o.probeOwn(rec.PaneID); o.recordOwn(rec) && err == nil && ev == nil {
			dead = append(dead, paneID)
		}
	}
	if len(dead) == 0 {
		return 0
	}
	for _, paneID := range dead {
		delete(records, paneID)
	}
	o.saveLocked(records)
	return len(dead)
}

// recordMatchesIdentity ports _record_matches_peer_identity: backend, circle
// and normalized path must match. Role must match too, unless the record is
// bound to this peer's id: role changes after spawn (claim-role makes an agent
// the orchestrator), and the peer id already says whose pane it is, so a
// record bound to the peer stays its proof across a role change.
func (o *fileOwnership) recordMatchesIdentity(rec OwnershipRecord, p *proto.Peer) bool {
	boundToPeer := rec.PeerID != nil && *rec.PeerID == string(p.PeerID)
	return rec.Backend == string(p.Backend) &&
		rec.Circle == p.Circle &&
		(boundToPeer || rec.Role == string(p.Role)) &&
		NormPath(rec.Path) == NormPath(p.Path)
}

// loadLocked reads the JSON record map (caller holds mu). A missing/corrupt file
// yields an empty map (treated as "no proof", never an error). Records whose
// embedded pane_id disagrees with the map key are dropped.
func (o *fileOwnership) loadLocked() map[string]OwnershipRecord {
	out := make(map[string]OwnershipRecord)
	raw, err := os.ReadFile(o.path)
	if err != nil {
		return out
	}
	var data map[string]OwnershipRecord
	if json.Unmarshal(raw, &data) != nil {
		return out
	}
	for paneID, rec := range data {
		if rec.PaneID == paneID {
			out[paneID] = rec
		}
	}
	return out
}

// saveLocked atomically writes the record map via temp+rename (caller holds mu).
// Keys are sorted for stable diffs, matching the Python sort_keys=True dump. A
// write failure is swallowed: ownership proof is best-effort durability, and the
// in-memory spawned set still backstops destructive proof for this daemon life.
func (o *fileOwnership) saveLocked(records map[string]OwnershipRecord) {
	_ = o.writeLocked(records)
}

// writeLocked is saveLocked that says whether the records reached disk.
func (o *fileOwnership) writeLocked(records map[string]OwnershipRecord) error {
	if err := os.MkdirAll(filepath.Dir(o.path), 0o755); err != nil {
		return err
	}
	// Marshal with sorted keys: build an ordered map equivalent by encoding a
	// plain map (encoding/json already sorts string keys) so the on-disk shape
	// matches Python's json.dumps(sort_keys=True).
	blob, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return err
	}
	tmp := o.path + ".tmp"
	if err := os.WriteFile(tmp, blob, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, o.path)
}

// RenameMachine moves the records written under any of from to to, this
// machine's new name (#1403): without it, kill and restart proof refuses them
// as written on another host. It is idempotent: a record already under to,
// or another machine's, is left alone. It returns how many moved.
func (o *fileOwnership) RenameMachine(from []string, to string) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	records := o.loadLocked()
	moved := 0
	for id, rec := range records {
		if rec.Machine != to && slices.Contains(from, rec.Machine) {
			rec.Machine = to
			records[id] = rec
			moved++
		}
	}
	if moved == 0 {
		return 0, nil
	}
	if err := o.writeLocked(records); err != nil {
		return 0, fmt.Errorf("rename machine in %s: %w", o.path, err)
	}
	return moved, nil
}

// NormPath ports _norm_path: realpath of the expanded path, "" for empty. Falls
// back to the cleaned absolute path when the target doesn't resolve (e.g. a peer
// whose pane already died) so identity comparison stays stable.
func NormPath(path string) string {
	if path == "" {
		return ""
	}
	if strings.HasPrefix(path, "~") {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, strings.TrimPrefix(path, "~"))
		}
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	return abs
}

// PaneConfirmedPeer returns the peer_id the pane's ws-hook last confirmed for
// the agent process pid: the pane metadata names that identity and records the
// same pid, and the same start time when it recorded one (sameProcess). A
// long-lived ws-hook can outlive several identities of its session; the
// metadata it rewrites on every confirmed connect is the latest, while the
// claim in its connect frame may be the one it was started with.
func PaneConfirmedPeer(pane proto.Pane, pid int) (proto.PeerID, bool) {
	if pane.ID == "" || pid <= 0 {
		return "", false
	}
	meta := hooks.ReadPaneRuntimeMetadata(pane)
	id, _ := meta["peer_id"].(string)
	metaPID, _ := meta["agent_pid"].(float64)
	if id == "" || int(metaPID) != pid || !sameProcess(pid, meta) {
		return "", false
	}
	// Metadata from hooks that predate agent_started names its process by pid
	// alone. Pane ids restart when the tmux server does and pids are reused, so
	// such a file must at least have been written while this process ran.
	if recorded, _ := meta["agent_started"].(string); recorded == "" && !writtenSinceStart(hooks.WSHookMetaPath(pane), pid) {
		return "", false
	}
	return proto.PeerID(id), true
}

// writtenSinceStart reports whether path was last written at or after pid
// started. An unreadable time is not proof.
func writtenSinceStart(path string, pid int) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	started, ok := hooks.ProcessStartedAt(pid)
	return ok && !info.ModTime().Before(started)
}

// CommitCarry implements PaneOwnership. A carry to no instance forgets the
// record. Otherwise only the epoch changes, and only
// while the stored record is still under c.From: a role change that landed
// meanwhile is kept, and a record moved or replaced since is left. The
// spawned mark is not carried: rex, not Repowire, launched the resumed
// process, and the durable record is the proof.
func (o *fileOwnership) CommitCarry(c RexCarry) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	records := o.loadLocked()
	current, ok := records[c.PaneID]
	if !ok || current.ServerEpoch != c.From {
		return false
	}
	if c.To == 0 {
		delete(records, c.PaneID)
		o.saveLocked(records)
		return true
	}
	current.ServerEpoch = c.To
	records[c.PaneID] = current
	o.saveLocked(records)
	return true
}

// BindRuntimeSession implements PaneOwnership: pane's record keeps the
// session its agent last registered with (a /clear starts a new one).
func (o *fileOwnership) BindRuntimeSession(pane proto.Pane, session string, onlyEmpty bool) {
	// The bootstrap rule: a pane with no socket was proved as the daemon's own.
	if session == "" || (pane.Socket != "" && !o.ownServer(pane)) {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	records := o.loadLocked()
	rec, ok := records[pane.ID]
	if !ok || rec.RuntimeSession == session || (onlyEmpty && rec.RuntimeSession != "") {
		return
	}
	rec.RuntimeSession = session
	records[pane.ID] = rec
	o.saveLocked(records)
}
