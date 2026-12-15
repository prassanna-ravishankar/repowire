package hub

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// handoverStallAfter is how long a minted epoch may wait for its hook to
// connect before the peer's row, peers doctor and the dashboard say so.
const handoverStallAfter = 30 * time.Second

// hookEpochs records which hook holds each pane-backed peer's socket (#1399).
//
// An epoch is a random token bound to one peer and one pane (server and
// pane id). Registration mints a pending one and hands it to the hook it
// starts; the hook presents it on connect, and that connect is the handover:
// the epoch becomes the peer's current one, the peer's other connection
// ends, and any other peer's hold on that same pane ends. From then on, a
// connect for the peer must present its current epoch, and another peer
// claiming the pane must present a pending epoch of its own for it. So a
// stale hook, one from before a restart in the same pane or before a rehook,
// is refused rather than fighting the new one for the socket.
//
// A pending epoch refuses nothing: until its hook connects, the old hook
// keeps working. A peer with no current epoch accepts any connect. Panes
// are compared by server and id together (proto.Pane.Same), so a pane on a
// server not known, or another server's pane with the same id, is never
// refused or closed on account of another peer's epoch. Epochs live in
// memory: a daemon restart forgets them, and the next epoch-aware connect
// sets them again. A peer's hold lapses once it is offline or its agent has
// exited, and its whole entry once it is gone from the registry: checked when
// a connect needs it, never on a timer. A pending epoch outlives offline,
// since registration itself leaves a pane-backed peer offline until its new
// hook connects.
type hookEpochs struct {
	mu    sync.Mutex
	peers map[proto.PeerID]*hookEpoch
}

type hookEpoch struct {
	current      string
	currentPane  proto.Pane
	pending      string
	pendingPane  proto.Pane
	pendingSince time.Time
}

// epochConnect is a pane-backed connect as the epoch rules see it.
type epochConnect struct {
	peer proto.PeerID // the claimed peer, "" for a first connect
	pane proto.Pane
	// epoch is what the connect presents; nil for a client that predates
	// epochs, "" for one that has none yet.
	epoch *string
}

// epochVerdict is the rules' answer to one connect.
type epochVerdict struct {
	refuse bool
	// handover marks a connect that presented its pending epoch: the hub
	// then ends every other connection on the pane (and the peer's own).
	handover bool
	// current is the epoch the connect holds once accepted, for the
	// connected frame; "" for a client that predates epochs.
	current string
}

func newEpoch() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// mint records a fresh pending epoch for peer's hook on pane and returns it;
// "" for a pane whose server is not known. It replaces an earlier pending
// one, and changes nothing else: the hook holding the socket keeps it until
// the new one connects.
func (e *hookEpochs) mint(peer proto.PeerID, pane proto.Pane, now time.Time) string {
	if peer == "" || pane.ID == "" || pane.Socket == "" {
		return ""
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	st := e.entry(peer)
	st.pending, st.pendingPane, st.pendingSince = newEpoch(), pane, now
	return st.pending
}

func (e *hookEpochs) entry(peer proto.PeerID) *hookEpoch {
	if e.peers == nil {
		e.peers = map[proto.PeerID]*hookEpoch{}
	}
	st := e.peers[peer]
	if st == nil {
		st = &hookEpoch{}
		e.peers[peer] = st
	}
	return st
}

// epochLapse is what remains of a peer's entry.
type epochLapse int

const (
	lapseNone epochLapse = iota
	lapseHold            // its agent exited or its pane died: its hold ends
	lapseAll             // gone from the registry, or retired
)

// epochEvidence says what remains of id's entry, whose hold is on hold. deep
// asks for the evidence that costs a process or tmux query (agent exited,
// pane dead); without it only the registry is read (gone, retired). A peer
// merely offline keeps its hold: a socket blip marks it offline, and its own
// hook must get the socket back, not whichever hook reconnects first.
type epochEvidence func(id proto.PeerID, hold proto.Pane, deep bool) epochLapse

// judge applies the rules to c and records the outcome. Every entry is
// checked against the registry; the entries this connect consults (its own
// peer's, and any hold on its pane) also against their agent and pane.
func (e *hookEpochs) judge(c epochConnect, lapsed epochEvidence) epochVerdict {
	e.mu.Lock()
	defer e.mu.Unlock()
	for id, st := range e.peers {
		deep := st.current != "" && (id == c.peer || st.currentPane.Same(c.pane))
		switch lapsed(id, st.currentPane, deep) {
		case lapseAll:
			delete(e.peers, id)
		case lapseHold:
			st.current, st.currentPane = "", proto.Pane{}
		}
	}
	presented := ""
	if c.epoch != nil {
		presented = *c.epoch
	}
	st := e.peers[c.peer]

	// The handover: this peer's pending epoch, presented for its own pane.
	if c.peer != "" && st != nil && st.pending != "" && presented == st.pending && st.pendingPane.Same(c.pane) {
		st.current, st.currentPane = st.pending, st.pendingPane
		st.pending, st.pendingPane, st.pendingSince = "", proto.Pane{}, time.Time{}
		for id, other := range e.peers {
			if id != c.peer && other.currentPane.Same(c.pane) {
				other.current, other.currentPane = "", proto.Pane{} // its hold on the pane ends
			}
		}
		return epochVerdict{handover: true, current: st.current}
	}
	// Another peer holds this pane: only a handover takes it.
	for id, other := range e.peers {
		if id != c.peer && other.current != "" && other.currentPane.Same(c.pane) {
			return epochVerdict{refuse: true}
		}
	}
	// This peer's current hook reconnecting, on its own pane.
	if st != nil && st.current != "" {
		if presented == st.current && st.currentPane.Same(c.pane) {
			return epochVerdict{current: st.current}
		}
		return epochVerdict{refuse: true}
	}
	// No current epoch: any connect is accepted. An epoch-aware client gets
	// one, its own if it presented one (a daemon restart forgot it).
	if c.epoch == nil || c.peer == "" || c.pane.Socket == "" {
		return epochVerdict{}
	}
	st = e.entry(c.peer)
	st.current, st.currentPane = firstNonEmptyString(presented, newEpoch()), c.pane
	return epochVerdict{current: st.current}
}

// holds reports whether epoch is peer's current one, or peer has none: what
// a hook's own report about the peer (its agent exited) must show to count.
func (e *hookEpochs) holds(peer proto.PeerID, epoch string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	st := e.peers[peer]
	return st == nil || st.current == "" || st.current == epoch
}

// forget drops peer's entry: it retired, or its pane and hook are gone.
func (e *hookEpochs) forget(peer proto.PeerID) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.peers, peer)
}

// stalledSince is when peer's pending epoch was minted, if its hook has not
// connected for longer than handoverStallAfter.
func (e *hookEpochs) stalledSince(peer proto.PeerID, now time.Time) (time.Time, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	st := e.peers[peer]
	if st == nil || st.pending == "" || now.Sub(st.pendingSince) <= handoverStallAfter {
		return time.Time{}, false
	}
	return st.pendingSince, true
}

// epochLapse is the registry's and the host's evidence for id's entry (see
// epochEvidence): a peer gone or retired loses it; one whose agent exited, or,
// with no agent pid known, whose pane is dead, loses its hold.
func (h *Hub) epochLapse(id proto.PeerID, hold proto.Pane, deep bool) epochLapse {
	p, ok := h.reg.GetPeer(id)
	if !ok || h.reg.Retirement(id) != "none" {
		return lapseAll
	}
	if !deep {
		return lapseNone
	}
	if p.AgentPID != nil && *p.AgentPID > 0 {
		if h.spawn != nil && h.spawn.proc != nil && !h.spawn.proc.Alive(*p.AgentPID) {
			return lapseHold
		}
		return lapseNone
	}
	if h.paneGone(hold) {
		return lapseHold
	}
	return lapseNone
}

// paneGone reports whether pane, on the daemon's own tmux server, no longer
// exists. A pane on another or an unknown server is never judged gone.
//
// It runs under hookEpochs.mu (judge), so the pane-backed connects behind it
// wait for this tmux call, at most TmuxCommand's timeout each. It runs only
// for a consulted hold whose peer has no agent pid (hooks too old to report
// one), which keeps that rare; probing outside the lock is the step up.
func (h *Hub) paneGone(pane proto.Pane) bool {
	if h.paneGoneProbe != nil {
		return h.paneGoneProbe(pane)
	}
	if pane.ID == "" || !pane.Same(service.LocalPane(pane.ID)) {
		return false
	}
	// One field, so no separator a locale could rewrite (#1402).
	cmd, cancel := service.TmuxCommand("display-message", "-t", pane.ID, "-p", "#{pane_id}")
	defer cancel()
	out, err := cmd.Output()
	gone, sure := paneGoneFrom(pane.ID, out, err)
	if !sure {
		log.Printf("hook epochs: could not tell whether pane %s is alive (%v); its hold stands", pane.ID, err)
	}
	return gone
}

// paneGoneFrom reads tmux's answer for paneID. Only what tmux positively
// reports is gone: no such pane, or no server on the socket. Any other
// failure (a timeout, a busy server, an exec error) is not evidence, and
// sure is false.
func paneGoneFrom(paneID string, out []byte, err error) (gone, sure bool) {
	if err == nil {
		return strings.TrimSpace(string(out)) != paneID, true
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		stderr := string(exit.Stderr)
		for _, said := range []string{"can't find pane", "no server running", "error connecting to"} {
			if strings.Contains(stderr, said) {
				return true, true
			}
		}
	}
	return false, false
}

// refuseStaleHook answers a connect the epoch rules refuse: a hook that no
// longer holds its peer's socket, or one claiming a pane another peer's hook
// holds. It stops on the final error; the peer itself is left as it is, its
// current hook being someone else.
func (h *Hub) refuseStaleHook(ctx context.Context, conn *websocket.Conn, pane proto.Pane, agentPID *int, claimed proto.PeerID, build string) {
	pid := 0
	if agentPID != nil {
		pid = *agentPID
	}
	h.notePaneProof(ctx, pane.ID, pid, string(claimed), build, codeUnprovenTakeover+" (hook epoch)")
	_ = wsjson.Write(ctx, conn, proto.ErrorFrame{Type: proto.FrameError, Code: codeUnprovenTakeover, Final: true,
		Error: "A newer hook holds this pane or peer; this one was replaced (#1399)."})
	_ = conn.Close(4003, codeUnprovenTakeover)
}

// endOtherHooksOnPane ends every connection on pane but peer's own (whose
// older one Connect has just superseded): after a handover, a hook another
// peer runs on the same server's pane is stale. A connection is placed by
// the pane it connected from and its peer's server, so a takeover that moved
// the pane off that peer's record still finds it. A connection on a pane
// whose server is not known, or on another server's pane with the same id,
// is never ended here.
func (h *Hub) endOtherHooksOnPane(peer proto.PeerID, pane proto.Pane) {
	for _, id := range h.transport.GetAllSessions() {
		if id == peer {
			continue
		}
		connPane, ok := h.transport.ConnectionPaneID(id)
		p, known := h.reg.GetPeer(id)
		if !ok || !known || p.TmuxSocket == nil {
			continue
		}
		if proto.PaneOf(*p.TmuxSocket, connPane).Same(pane) {
			_ = h.transport.Close(id)
		}
	}
}
