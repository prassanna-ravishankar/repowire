package service

import (
	"errors"
	"sync"

	"github.com/repowire/repowire/daemon-go/hooks"
	"github.com/repowire/repowire/daemon-go/proto"
)

// DestructiveProof is the kill-authorization result (port of _DestructivePaneProof).
type DestructiveProof struct {
	OK          bool
	PaneID      string
	TmuxSession string
	Mode        string
	ErrCode     string
	Hint        string
	// Retryable marks a refusal that decided nothing: the place could not be
	// read (rex did not answer), so whether it is the peer's is unknown. A
	// caller keeps the peer and reports the refusal for a retry; it never
	// closes the identity as it does for a place proven not to be the peer's.
	Retryable bool
	// Evidence is the place evidence a rex block's proof was judged on, read
	// once: anything later in the same control uses it rather than probing
	// again. Nil for tmux.
	Evidence *PlaceEvidence
	// Socket is the server of the place proven, when it was read on one
	// (""): the daemon's own server.
	Socket string
}

// Place is the proven place on its own server: the veto, the stop and the
// cleanup after it all reach that server, never another's same-numbered
// pane (#1400).
func (d DestructiveProof) Place() proto.Pane {
	if d.Socket != "" {
		return proto.Pane{Socket: d.Socket, ID: d.PaneID}
	}
	return LocalPane(d.PaneID)
}

// DestructivePaneProof ports _destructive_pane_proof: the only accepted proofs
// are (1) the pane is in the in-process spawned set, (2) durable spawn ownership
// validates, or (3) live pane metadata (the ws-hook meta.json) names THIS
// peer_id and its agent still runs in the pane. Path match alone is NEVER proof.
// A live pane whose metadata names a different peer is a mismatch (distinct from
// no metadata); both refuse. Whatever the mode, a known agent pid for the peer
// must be running in the pane (#529).
func (s *SpawnService) DestructivePaneProof(proc ProcessControl, p *proto.Peer) DestructiveProof {
	proof := s.paneProof(proc, p)
	if !proof.OK || len(PeerAgentPIDs(proof.Place(), p)) == 0 {
		return proof
	}
	// A known agent outside a visible pane vetoes every Mode: the pane's proof
	// was earned by a runtime that is no longer there. An unseen pane is left to
	// the caller, which cannot kill it either.
	ev := proof.Evidence
	if ev == nil {
		var err error
		if ev, err = s.Container().Probe(proof.Place()); err != nil {
			return UnansweredProof(p, proof.PaneID, err) // the veto cannot be read
		}
	}
	if ev != nil && !PaneRunsPeer(proc, ev, p) {
		return DestructiveProof{PaneID: proof.PaneID, TmuxSession: proof.TmuxSession, ErrCode: "agent_not_in_pane",
			Hint: "The peer's agent is not running in its proven pane; refusing to kill whatever runs there now."}
	}
	return proof
}

// paneProof judges p's place. A rex block is read once, conclusively, and
// judged on that one reading: its proof is keyed on the rex server instance
// it was spawned under, and a block rex does not answer for is a retryable
// refusal, never a place proven not to be the peer's.
func (s *SpawnService) paneProof(proc ProcessControl, p *proto.Peer) DestructiveProof {
	pane := proto.PeerPane(p)
	if !proto.IsRexBlock(pane.ID) {
		return s.tmuxProof(proc, p, pane)
	}
	ev, err := rexEvidence(pane.ID)
	if err != nil {
		return UnansweredProof(p, pane.ID, err)
	}
	return s.provenBy(proc, p, pane, ev)
}

// provenBy is placeProof with pane read once, as ev: no part of the proof
// asks its server again.
func (s *SpawnService) provenBy(proc ProcessControl, p *proto.Peer, pane proto.Pane, ev *PlaceEvidence) DestructiveProof {
	probe := func(place proto.Pane) (*PlaceEvidence, error) {
		if place.ID == pane.ID {
			return ev, nil
		}
		return s.Container().Probe(place)
	}
	proof := s.placeProof(proc, p, s.Ownership().Probing(probe), probe)
	if proof.PaneID == pane.ID {
		proof.Evidence, proof.Socket = ev, pane.Socket
	}
	return proof
}

// Remembering is s for one destructive control: a place whose server did
// not answer is not asked again within it, so a silent tmux costs the control
// one bounded wait, not one per read (#1510). Only non-answers are kept: a
// non-answer can only refuse, while an answer can go stale while the control
// waits on something else (a restart's resume lookup), and acting on a stale
// one could stop a pane tmux has since reused. Every answer is read afresh.
func (s *SpawnService) Remembering() *SpawnService {
	memo := &silentPlaces{probe: s.container.Probe, silent: map[proto.Pane]error{}}
	view := *s
	view.container = probingContainer{Container: s.container, probe: memo.read}
	if s.own != nil {
		view.own = s.own.Probing(memo.read)
	}
	return &view
}

// silentPlaces remembers the places whose server did not answer.
type silentPlaces struct {
	probe  func(proto.Pane) (*PlaceEvidence, error)
	mu     sync.Mutex
	silent map[proto.Pane]error
}

func (m *silentPlaces) read(place proto.Pane) (*PlaceEvidence, error) {
	m.mu.Lock()
	err, known := m.silent[place]
	m.mu.Unlock()
	if known {
		return nil, err
	}
	ev, err := m.probe(place)
	if err != nil {
		m.mu.Lock()
		m.silent[place] = err
		m.mu.Unlock()
	}
	return ev, err
}

// probingContainer is a Container that reads places through probe.
type probingContainer struct {
	Container
	probe func(proto.Pane) (*PlaceEvidence, error)
}

func (c probingContainer) Probe(place proto.Pane) (*PlaceEvidence, error) { return c.probe(place) }

// UnansweredProof is the retryable refusal for p's place id when its server
// did not answer: nothing is decided about the place, nothing is stopped,
// and the hint names the way out that touches no place (#1496).
func UnansweredProof(p *proto.Peer, id string, err error) DestructiveProof {
	escape := " If you know the agent is gone, `repowire peers unregister " + string(p.PeerID) + "` closes the peer without touching any pane."
	if proto.IsRexBlock(id) {
		return DestructiveProof{PaneID: id, TmuxSession: derefStr(p.TmuxSession), ErrCode: "rex_unavailable", Retryable: true,
			Hint: "rex did not answer for this block (" + err.Error() + "), so Repowire cannot tell whether it still holds the agent it spawned or a block a restarted rex server restored. Nothing was stopped and the peer stays registered; retry once rex answers." + escape}
	}
	return DestructiveProof{PaneID: id, TmuxSession: derefStr(p.TmuxSession), ErrCode: "tmux_unavailable", Retryable: true,
		Hint: "tmux did not answer for this pane (" + err.Error() + "), so Repowire cannot tell whether the agent still runs there. Nothing was stopped and the peer stays registered; retry once tmux answers." + escape}
}

// tmuxProof is paneProof for a tmux pane: the pane is read once,
// conclusively, by the server that names itself the pane's own, and judged
// by that reading. A pane tmux did not answer for is a retryable refusal:
// kill keeps the peer, as for rex (#1496). A pane on another server the peer
// recorded is read there (#1400). A peer with no pane or no recorded server
// is refused or judged as before.
func (s *SpawnService) tmuxProof(proc ProcessControl, p *proto.Peer, pane proto.Pane) DestructiveProof {
	local := LocalPane(pane.ID)
	if pane.ID == "" || pane.Socket == "" {
		return s.placeProof(proc, p, s.Ownership(), s.Container().Probe)
	}
	ev, err := s.Container().Probe(pane)
	// The server the daemon's tmux reaches says it is another: refused
	// outright, never judged by a proof that would act on that server.
	if other := (*OtherTmuxServerError)(nil); errors.As(err, &other) {
		refusal := foreignPane(pane, proto.Pane{Socket: other.Socket, ID: pane.ID})
		return DestructiveProof{PaneID: pane.ID, TmuxSession: derefStr(p.TmuxSession), ErrCode: refusal.Error, Hint: refusal.Hint}
	}
	if err == nil && ev != nil && local.Socket == "" {
		// The pane's own server answered, live, but the daemon's own server
		// is not identified yet (its discovery is re-asked within seconds):
		// nothing it would kill can be pinned to this pane yet.
		err = errors.New("the daemon's own tmux server is not identified yet")
	}
	if err != nil {
		return UnansweredProof(p, pane.ID, err)
	}
	return s.provenBy(proc, p, pane, ev)
}

// placeProof is paneProof's judgement, with the ownership store and probe it
// reads the place through.
func (s *SpawnService) placeProof(proc ProcessControl, p *proto.Peer, own PaneOwnership, probe func(proto.Pane) (*PlaceEvidence, error)) DestructiveProof {
	// A pane on a server not known is refused first (#1399). One on another
	// known server is proven only by its live metadata, read on that server:
	// the daemon spawns, and so records ownership, only on its own (#1400).
	pane := proto.PeerPane(p)
	if local := LocalPane(pane.ID); pane.ID != "" && pane.Socket != "" && local.Socket == "" && !proto.IsRexBlock(pane.ID) {
		// The daemon's own server is unknown: when tmux did not answer, the
		// pane is not known to be another server's.
		if err := LocalServerUnread(); err != nil {
			return UnansweredProof(p, pane.ID, err)
		}
	}
	other := false
	if local := LocalPane(pane.ID); pane.ID != "" && !pane.Same(local) {
		if pane.Socket == "" || proto.IsRexBlock(pane.ID) {
			refusal := foreignPane(pane, local)
			return DestructiveProof{PaneID: pane.ID, TmuxSession: derefStr(p.TmuxSession), ErrCode: refusal.Error, Hint: refusal.Hint}
		}
		other = true
	}
	if !other && pane.ID != "" && own.IsSpawned(pane) {
		return DestructiveProof{OK: true, PaneID: *p.PaneID, Mode: "repowire_spawned_pane",
			TmuxSession: derefStr(p.TmuxSession)}
	}

	// No ownership is recorded on another server: its live metadata decides.
	ownership := OwnershipValidation{Error: "missing_ownership"}
	if !other {
		ownership = own.ValidateForPeer(p)
	}
	if ownership.OK && ownership.Record != nil {
		return DestructiveProof{OK: true, PaneID: ownership.Record.PaneID,
			TmuxSession: ownership.Record.TmuxSession, Mode: "durable_spawn_ownership"}
	}
	if ownership.Unanswered != nil {
		id := derefStr(p.PaneID)
		if ownership.Record != nil {
			id = ownership.Record.PaneID
		}
		return UnansweredProof(p, id, ownership.Unanswered)
	}
	// A rex record from an earlier server instance, kept pending for the
	// resumed agent's SessionStart (#1546), proves nothing: the block's live
	// metadata below decides, as it would with no record.
	pending := ownership.Error == "pane_not_live" && ownership.Record != nil &&
		proto.IsRexBlock(ownership.Record.PaneID) && ownership.Record.ServerEpoch != 0
	if ownership.Error != "" && ownership.Error != "missing_ownership" && !pending {
		pane := derefStr(p.PaneID)
		if ownership.Record != nil {
			pane = ownership.Record.PaneID
		}
		ts := derefStr(p.TmuxSession)
		if ownership.Evidence != nil {
			ts = ownership.Evidence.Label
		} else if ownership.Record != nil {
			ts = ownership.Record.TmuxSession
		}
		return DestructiveProof{PaneID: pane, TmuxSession: ts, ErrCode: ownership.Error, Hint: ownership.Hint}
	}

	if p.PaneID == nil || *p.PaneID == "" {
		return DestructiveProof{ErrCode: "missing_pane",
			Hint: "Peer has no pane id, so Repowire has no pane to kill."}
	}

	ev, err := probe(pane)
	if err != nil {
		return UnansweredProof(p, pane.ID, err)
	}
	if ev == nil {
		return DestructiveProof{PaneID: *p.PaneID, ErrCode: "pane_not_live",
			Hint: "The peer's recorded pane is not visible in tmux."}
	}

	// (3) Live pane metadata names THIS peer_id. The ws-hook writes the pane's
	// owning peer_id into ws-hook-<pane>.meta.json; a match proves this peer really
	// occupies the live pane (not merely shares its path). Parity with
	// spawn.py destructive proof mode 3. Path match alone is still NOT proof.
	if meta := hooks.ReadPaneRuntimeMetadata(pane); meta != nil {
		if mpid, _ := meta["peer_id"].(string); mpid != "" {
			if mpid == string(p.PeerID) {
				if !PaneRunsPeer(proc, ev, p) {
					return DestructiveProof{PaneID: *p.PaneID, TmuxSession: ev.Label, ErrCode: "pane_metadata_stale",
						Hint: "Pane metadata names this peer, but its agent no longer runs in the pane."}
				}
				return DestructiveProof{OK: true, PaneID: *p.PaneID, TmuxSession: ev.Label,
					Mode: "verified_pane_metadata"}
			}
			// Meta names a DIFFERENT peer — the live pane is another peer's, not this
			// one. Distinguish from "no metadata" for diagnostics (parity with Python
			// pane_metadata_mismatch). Same blocking behavior either way.
			return DestructiveProof{PaneID: *p.PaneID, TmuxSession: ev.Label,
				ErrCode: "pane_metadata_mismatch",
				Hint:    "Live pane's peer_id metadata names a different peer. Refusing destructive control."}
		}
	}

	// A hook from before #1399 records the owner by the pane's bare number,
	// which is not proof (any tmux server has that number). A leftover file
	// naming this peer is a likely cause, not a diagnosis of the running
	// hook: say so, and how it heals (#1467).
	if owner := hooks.LegacyPaneOwner(pane.ID); owner != "" && owner == string(p.PeerID) {
		return DestructiveProof{PaneID: *p.PaneID, TmuxSession: ev.Label,
			ErrCode: "hook_meta_too_old",
			Hint: "This pane has no current hook metadata, only an old-format file naming this peer: its hook may predate per-server pane files (#1399), and the old file is not proof. " +
				"Relaunch the agent on the current binary (in Claude Code, /clear also rewrites it); if `repowire setup` still records an older binary for the hooks, rerun setup first."}
	}
	return DestructiveProof{PaneID: *p.PaneID, TmuxSession: ev.Label,
		ErrCode: "missing_pane_metadata",
		Hint:    "Live pane has no peer_id metadata. Path match alone is not enough for destructive controls."}
}

func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// StopPlace stops proven place id. A rex block is stopped only while the
// server instance its proof was judged under (proven, the proof's Evidence)
// still holds it, read again conclusively just before the close: a rex
// restart since the proof restored another process under the id. Without
// that reading it is not stopped. A tmux place stops as before.
func (s *SpawnService) StopPlace(place proto.Pane, proven *PlaceEvidence) bool {
	if proto.IsRexBlock(place.ID) {
		return rexClose(place.ID, proven)
	}
	return s.Container().Stop(place)
}

// StopOutcome is what StopProven did: the proof it acted on, and whether the
// proven place was stopped and forgotten.
type StopOutcome struct {
	Proof   DestructiveProof
	Stopped bool
}

// StopProven is the one way a spawned agent's place is stopped
// (rfcs/agent-container.md): destructive proof first, then Container.Stop,
// then the ownership record and the pane's runtime state are forgotten so a
// reused pane cannot be proved again. Without proof it touches nothing; a
// proven place that does not stop comes back with Stopped false. A non-empty
// want pins the place: a proof for any other pane is refused (pane_mismatch)
// and nothing is stopped.
func (s *SpawnService) StopProven(proc ProcessControl, p *proto.Peer, want string) StopOutcome {
	proof := s.DestructivePaneProof(proc, p)
	if proof.OK && want != "" && proof.PaneID != want {
		return StopOutcome{Proof: DestructiveProof{PaneID: proof.PaneID, TmuxSession: proof.TmuxSession, ErrCode: "pane_mismatch",
			Hint: "The proven pane is not the one this stop was for; refusing."}}
	}
	if !proof.OK || proof.PaneID == "" || !s.StopPlace(proof.Place(), proof.Evidence) {
		return StopOutcome{Proof: proof}
	}
	s.Ownership().Forget(proof.Place())
	hooks.ClearPaneRuntimeState(proof.Place())
	return StopOutcome{Proof: proof, Stopped: true}
}
