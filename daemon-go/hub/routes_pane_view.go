package hub

// routes_pane_view.go is the read-only view of a peer's tmux pane (#665 step
// 1): a snapshot, and a stream that captures only while a viewer is attached.
// Owner auth only; the relay never serves it to a share link. Viewing proves
// pane ownership exactly as kill and restart do, and captures the proven
// pane, never the peer's recorded one. Typing into a pane (step 2) is not
// part of this.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

const (
	paneStreamInterval  = 500 * time.Millisecond // fastest a stream re-captures
	paneStreamReprove   = 10 * time.Second       // a stream re-proves ownership at least this often
	paneStreamHeartbeat = 15 * time.Second
	paneStreamsMax      = 8 // concurrent pane streams, so viewers cannot multiply tmux load
)

// paneStreams counts open pane streams.
var paneStreams atomic.Int32

func (h *Hub) registerPaneViewRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /peers/{name}/pane", h.requireAuth(h.handlePaneSnapshot))
	mux.HandleFunc("GET /peers/{name}/pane/stream", h.requireAuth(h.handlePaneStream))
}

// paneViewError is a refused view: a code the app keys off and a hint for a
// person.
type paneViewError struct {
	Status int    `json:"-"`
	Code   string `json:"error"`
	Hint   string `json:"hint"`
}

// paneViewHints rewords the ownership proof's hints, which are written for
// kill and restart.
var paneViewHints = map[string]string{
	"missing_pane":           "This peer has no tmux pane to show.",
	"pane_not_live":          "The peer's pane is no longer open in tmux.",
	"pane_metadata_mismatch": "That pane now belongs to a different peer, so it is not shown here.",
	"missing_pane_metadata":  "Repowire cannot prove this pane belongs to the peer, so it is not shown.",
	"pane_metadata_stale":    "The peer's agent no longer runs in its pane.",
	"agent_not_in_pane":      "The peer's agent is not running in its pane any more.",
}

// provePane resolves the peer and proves its pane, as kill and restart do.
func (h *Hub) provePane(name string, circle *string) (*proto.Peer, service.DestructiveProof, *paneViewError) {
	if h.spawn == nil || h.spawn.reg == nil || h.spawn.svc == nil {
		return nil, service.DestructiveProof{}, &paneViewError{http.StatusServiceUnavailable, "unavailable", "Pane views need the daemon's spawn service."}
	}
	resolved, err := h.resolveStrict(name, circle)
	if err != nil {
		var se *service.SpawnError
		if errors.As(err, &se) && se.Status == http.StatusConflict {
			return nil, service.DestructiveProof{}, &paneViewError{http.StatusConflict, "ambiguous_peer", "More than one peer has that name; use its peer_id."}
		}
		return nil, service.DestructiveProof{}, &paneViewError{http.StatusNotFound, "peer_not_found", "No peer by that name or id."}
	}
	p := h.peerWithAdoptedOwnership(resolved)
	if p.Machine != "" && p.Machine != "unknown" && p.Machine != h.spawn.selfMachine {
		return p, service.DestructiveProof{}, &paneViewError{http.StatusConflict, "cross_host", "This peer runs on " + p.Machine + "; its pane can only be viewed there."}
	}
	proof := h.spawn.svc.DestructivePaneProof(h.spawn.proc, p)
	if !proof.OK {
		hint := paneViewHints[proof.ErrCode]
		if hint == "" {
			hint = proof.Hint
		}
		status := http.StatusConflict
		if proof.ErrCode == "missing_pane" {
			status = http.StatusNotFound
		}
		return p, proof, &paneViewError{status, proof.ErrCode, hint}
	}
	return p, proof, nil
}

func capturePaneError(err error) *paneViewError {
	if errors.Is(err, service.ErrPaneTooLarge) {
		return &paneViewError{http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("The pane is larger than a view carries (%dx%d cells, %d KiB).", service.PaneMaxCols, service.PaneMaxRows, service.PaneMaxBytes>>10)}
	}
	return &paneViewError{http.StatusBadGateway, "tmux_failed", "tmux could not capture the pane: " + err.Error()}
}

// tracePaneViewed writes the audit row. principal is what the daemon can
// prove: the local dashboard, or a holder of the daemon token (the owner, a
// relay tunnel or a local agent alike). It does not claim to know who looked.
func (h *Hub) tracePaneViewed(ctx context.Context, r *http.Request, p *proto.Peer, mode, paneID string, failed *paneViewError) {
	if h.deliveryTraces == nil {
		return
	}
	principal := "token"
	if h.authToken == "" {
		principal = "no_auth"
	} else if isLocalDashboardRequest(r) {
		principal = "local_dashboard"
	}
	detail := map[string]any{"mode": mode, "principal": principal}
	if paneID != "" {
		detail["pane_id"] = paneID
	}
	status := "ok"
	if failed != nil {
		status, detail["error"] = "refused", failed.Code
	}
	peerID := ""
	if p != nil {
		peerID = string(p.PeerID)
		detail["peer_name"] = string(p.DisplayName)
	}
	_ = h.deliveryTraces.RecordTrace(context.WithoutCancel(ctx), paneTraceID(), "pane", "pane_viewed", status, "", peerID, "", detail)
}

func (h *Hub) handlePaneSnapshot(w http.ResponseWriter, r *http.Request) {
	p, proof, failed := h.provePane(r.PathValue("name"), queryCircle(r))
	if failed == nil {
		capture, err := service.CapturePane(proof.PaneID)
		if err != nil {
			failed = capturePaneError(err)
		} else {
			h.tracePaneViewed(r.Context(), r, p, "snapshot", proof.PaneID, nil)
			writeJSON(w, http.StatusOK, capture)
			return
		}
	}
	h.tracePaneViewed(r.Context(), r, p, "snapshot", proof.PaneID, failed)
	writeJSON(w, failed.Status, failed)
}

// handlePaneStream sends the pane as server-sent events while the viewer is
// connected: a frame at once, then one whenever the screen changes, captured
// at most every paneStreamInterval. Nothing captures without a viewer.
func (h *Hub) handlePaneStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	if paneStreams.Add(1) > paneStreamsMax {
		paneStreams.Add(-1)
		writeJSON(w, http.StatusTooManyRequests, &paneViewError{http.StatusTooManyRequests, "too_many_viewers", fmt.Sprintf("At most %d pane views can be open at once.", paneStreamsMax)})
		return
	}
	defer paneStreams.Add(-1)

	name, circle := r.PathValue("name"), queryCircle(r)
	p, proof, failed := h.provePane(name, circle)
	h.tracePaneViewed(r.Context(), r, p, "stream", proof.PaneID, failed)
	if failed != nil {
		writeJSON(w, failed.Status, failed)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	send := func(v any) bool {
		payload, _ := json.Marshal(v)
		if _, err := fmt.Fprintf(w, "data: %s\n\n", payload); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	var last [32]byte
	var panePID string
	proven := time.Now()
	ctx := r.Context()
	capture := time.NewTicker(paneStreamInterval)
	defer capture.Stop()
	heartbeat := time.NewTicker(paneStreamHeartbeat)
	defer heartbeat.Stop()
	for first := true; ; first = false {
		if !first {
			select {
			case <-ctx.Done():
				return
			case <-heartbeat.C:
				if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
					return
				}
				flusher.Flush()
				continue
			case <-capture.C:
			}
		}
		snap, err := service.CapturePane(proof.PaneID)
		if err != nil {
			send(capturePaneError(err))
			return
		}
		// Ownership is re-proved on a schedule, and at once if the pane's
		// root process changed: the pane may now run something else.
		if (panePID != "" && snap.PanePID() != panePID) || time.Since(proven) >= paneStreamReprove {
			_, next, failed := h.provePane(name, circle)
			if failed != nil {
				send(failed)
				return
			}
			if next.PaneID != proof.PaneID {
				proof = next
				continue // capture the newly proven pane on the next tick
			}
			proven = time.Now()
		}
		panePID = snap.PanePID()
		sum := sha256.Sum256([]byte(fmt.Sprintf("%d %d\n%s", snap.Cols, snap.Rows, snap.Text)))
		if sum == last {
			continue
		}
		last = sum
		if !send(snap) {
			return
		}
	}
}

// paneTraceID names one pane_viewed trace.
func paneTraceID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "pane-" + hex.EncodeToString(b)
}
