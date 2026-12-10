package hub

import (
	"context"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// paneProofEnforced turns a would-be refusal of a pane-backed connect whose
// agent is not running in its pane into a refusal (#1200). It ships off:
// shadow mode logs and journals each would-be refusal, and counts them for
// `repowire doctor`, until the live mesh has run with none for live agents.
// A var only so tests can run the enforced path.
var paneProofEnforced = false

// Refusal codes a ws-hook stops on, leaving its peer offline with the reason.
const (
	codeAgentNotInPane   = "agent_not_in_pane"
	codeUnprovenTakeover = "unproven_takeover"
	paneProofLogInterval = 10 * time.Minute
)

// paneProof is the hub's agent-in-pane check for pane-backed connects and its
// shadow-mode tally.
type paneProof struct {
	wouldRefuse atomic.Int64
	mu          sync.Mutex
	logged      map[string]time.Time
	// refused is each peer whose hook was refused and left it with no live
	// socket: peers doctor reports it as HOOK_REFUSED.
	refused map[proto.PeerID]paneRefusal
}

// paneRefusal is why and when a peer's hook was refused.
type paneRefusal struct {
	Code string
	At   time.Time
}

// paneConnectRefusal judges a pane-backed connect for pane by agent pid,
// claiming claim. It returns the refusal code, or "" to let it connect.
//
// The proof is the agent-in-pane half of the kill and restart proof
// (service.PaneRunsPeer, #529): the agent pid is alive in the pane root's
// process tree. A hook that reports no agent pid (hook_version below 2) can
// prove nothing: it connects with a warning, but never takes a socket a live
// hook holds.
func (h *Hub) paneConnectRefusal(ctx context.Context, paneID string, agentPID *int, claim *proto.PeerID, build string) string {
	if h.spawn == nil || h.spawn.svc == nil {
		return ""
	}
	claimed := ""
	if claim != nil {
		claimed = string(*claim)
	}
	if agentPID == nil || *agentPID <= 0 {
		if claimed != "" && h.transport.IsConnected(*claim) {
			h.notePaneProof(ctx, paneID, 0, claimed, build, codeUnprovenTakeover, "connect_refused")
			return codeUnprovenTakeover
		}
		h.paneProofLog(paneID, 0, fmt.Sprintf("ws: hook for pane %s reports no agent pid (hook build %q): connected unproven; `repowire peers rehook --stale` replaces it", paneID, build))
		return ""
	}
	ev := h.spawn.svc.Container().Probe(paneID)
	if ev == nil {
		return "" // ValidateBootstrap has just seen the pane; nothing to judge
	}
	p := &proto.Peer{AgentPID: agentPID}
	if claim != nil {
		p.PeerID = *claim
	}
	if service.PaneRunsPeer(h.spawn.proc, ev, p) {
		return ""
	}
	if !paneProofEnforced {
		h.paneProof.wouldRefuse.Add(1)
		h.notePaneProof(ctx, paneID, *agentPID, claimed, build, codeAgentNotInPane, "shadow_would_refuse")
		return ""
	}
	h.notePaneProof(ctx, paneID, *agentPID, claimed, build, codeAgentNotInPane, "connect_refused")
	return codeAgentNotInPane
}

// refusePaneConnect answers a refused pane-backed connect with a final error
// the ws-hook stops on. A claimed peer no live socket holds is marked offline
// with the reason, so a stopped hook leaves a visible trace rather than a
// silently hookless session.
func (h *Hub) refusePaneConnect(ctx context.Context, conn *websocket.Conn, code string, claim *proto.PeerID) {
	text := "This hook's agent is not running in its pane; the daemon refused the connect (#1200)."
	if code == codeUnprovenTakeover {
		text = "This hook reports no agent pid and another hook holds the peer's socket; the daemon kept that one (#1200)."
	}
	// Recorded first, so the state is in place by the time the hook hears.
	if claim != nil && !h.transport.IsConnected(*claim) {
		_, _ = h.reg.MarkOfflineWithReason(ctx, *claim, false, code)
		h.paneProof.mu.Lock()
		if h.paneProof.refused == nil {
			h.paneProof.refused = map[proto.PeerID]paneRefusal{}
		}
		h.paneProof.refused[*claim] = paneRefusal{Code: code, At: time.Now().UTC()}
		h.paneProof.mu.Unlock()
	}
	_ = wsjson.Write(ctx, conn, proto.ErrorFrame{Type: proto.FrameError, Code: code, Error: text, Final: true})
	_ = conn.Close(4003, code)
}

// hookRefusal is the last refusal of id's hook, if any.
func (h *Hub) hookRefusal(id proto.PeerID) (paneRefusal, bool) {
	h.paneProof.mu.Lock()
	defer h.paneProof.mu.Unlock()
	r, ok := h.paneProof.refused[id]
	return r, ok
}

// notePaneProof logs (rate-limited per pane and pid) and journals one
// refusal or would-be refusal as a pane_claim_rejected event.
func (h *Hub) notePaneProof(ctx context.Context, paneID string, agentPID int, claimed, build, reason, outcome string) {
	verb := "refused"
	if outcome == "shadow_would_refuse" {
		verb = "would refuse (shadow mode)"
	}
	h.paneProofLog(paneID, agentPID, fmt.Sprintf("ws: %s connect for %s from pane %s agent_pid %d (hook build %q): %s; live socket kept",
		verb, claimed, paneID, agentPID, build, reason))
	h.reg.AddEvent(ctx, "pane_claim_rejected", map[string]any{"peer_id": claimed, "pane_id": paneID, "agent_pid": agentPID,
		"hook_build": build, "reason": reason, "outcome": outcome})
}

func (h *Hub) paneProofLog(paneID string, agentPID int, line string) {
	key := fmt.Sprintf("%s/%d", paneID, agentPID)
	now := time.Now()
	h.paneProof.mu.Lock()
	if h.paneProof.logged == nil {
		h.paneProof.logged = map[string]time.Time{}
	}
	last, seen := h.paneProof.logged[key]
	if !seen || now.Sub(last) >= paneProofLogInterval {
		h.paneProof.logged[key] = now
		log.Print(line)
	}
	h.paneProof.mu.Unlock()
}

// paneProofHealth is /health's view of the check: its mode and the would-be
// refusals since the daemon started.
func (h *Hub) paneProofHealth() map[string]any {
	mode := "shadow"
	if paneProofEnforced {
		mode = "enforced"
	}
	return map[string]any{"mode": mode, "would_refuse": h.paneProof.wouldRefuse.Load()}
}
