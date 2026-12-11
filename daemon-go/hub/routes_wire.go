package hub

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// Wire view surfaces (rfcs/wire-observability.md): wire_query and wire_show
// for a proven orchestrator over MCP, and GET /wire/threads[/{id}] for the
// operator. All read service.Wire; none of them carries message text. The
// actions (rfcs/wire-actions.md) are POST routes for the operator and the
// reassign, nudge and cancel_ask tools for an orchestrator; both reach
// wireAction (ask_actions.go), which keeps the rules.

// WithWire attaches the wire view.
func (h *Hub) WithWire(w *service.Wire) *Hub {
	h.wire = w
	return h
}

func (h *Hub) registerWireRoutes(mux *http.ServeMux) {
	if h.wire == nil {
		return
	}
	mux.HandleFunc("GET /wire/threads", h.requireAuth(h.handleWireThreads))
	mux.HandleFunc("GET /wire/threads/{thread_id}", h.requireAuth(h.handleWireThread))
	// Actions (rfcs/wire-actions.md) mutate other peers' asks: operator proof
	// only, never requireAuth's tokenless or local-dashboard pass.
	mux.HandleFunc("POST /wire/threads/{thread_id}/reassign", h.requireOperator(h.handleWireAction("reassign")))
	mux.HandleFunc("POST /wire/threads/{thread_id}/nudge", h.requireOperator(h.handleWireAction("nudge")))
	mux.HandleFunc("POST /wire/threads/{thread_id}/cancel", h.requireOperator(h.handleWireAction("cancel")))
	// A peer sets its own visibility over MCP; the operator may set any
	// peer's. An orchestrator cannot set another peer's.
	mux.HandleFunc("POST /peers/{name}/wire-visibility", h.requireOperator(h.handleWireVisibility))
}

func (h *Hub) handleWireVisibility(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode string `json:"mode"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	p, err := h.setWireVisibility(r.Context(), r.PathValue("name"), req.Mode)
	if err != nil {
		writeRouteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"peer": string(p.DisplayName), "peer_id": string(p.PeerID), "wire_visibility": req.Mode})
}

// setWireVisibility records a peer's wire visibility.
func (h *Hub) setWireVisibility(ctx context.Context, identifier, mode string) (*proto.Peer, error) {
	if h.wire == nil || h.ask == nil {
		return nil, routeErr(http.StatusServiceUnavailable, "the wire view is not available on this daemon")
	}
	p, err := h.settingsPeer(identifier)
	if err != nil {
		return nil, err
	}
	if err := h.wire.SetVisibility(ctx, p.PeerID, mode); err != nil {
		return nil, routeErr(http.StatusUnprocessableEntity, err.Error())
	}
	return p, nil
}

// requireOperator admits only a request carrying the daemon token. Unlike
// requireAuth it has no tokenless or same-origin pass, which any local
// process can satisfy; a daemon without a token refuses. On a machine where
// agents run as the same user, the token file is the limit of this proof
// (#581).
func (h *Hub) requireOperator(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.authToken == "" {
			writeError(w, http.StatusForbidden, "Operator actions need daemon.auth_token set")
			return
		}
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(got), []byte(h.authToken)) != 1 {
			writeError(w, http.StatusUnauthorized, "Operator actions need the daemon token")
			return
		}
		next(w, r)
	}
}

// WireActionRequest is the body of the wire action routes.
type WireActionRequest struct {
	To     string `json:"to,omitempty"`     // reassign
	Reason string `json:"reason,omitempty"` // reassign, cancel
	Note   string `json:"note,omitempty"`   // nudge
}

func (h *Hub) handleWireAction(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req WireActionRequest
		if !decodeJSON(w, r, &req) {
			return
		}
		result, err := h.wireAction(r.Context(), operator, action, r.PathValue("thread_id"), req)
		if err != nil {
			writeRouteError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	}
}

func (h *Hub) handleWireThreads(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f, err := wireFilter(q.Get("circle"), q.Get("peer"), q.Get("kind"), q.Get("state"), q.Get("stuck_only") == "true", q.Get("since"), q.Get("limit"), q.Get("cursor"))
	if err != nil {
		writeJSONError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	h.reg.LazyRepair(r.Context())
	page, err := h.wire.Threads(r.Context(), f)
	if err != nil {
		writeJSONError(w, wireStatus(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (h *Hub) handleWireThread(w http.ResponseWriter, r *http.Request) {
	h.reg.LazyRepair(r.Context())
	t, ok, err := h.wire.Thread(r.Context(), r.PathValue("thread_id"))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		writeJSONError(w, http.StatusNotFound, "No thread: "+r.PathValue("thread_id"))
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func wireStatus(err error) int {
	if errors.Is(err, service.ErrWireCursor) {
		return http.StatusUnprocessableEntity
	}
	return http.StatusInternalServerError
}

// wireFilter builds a filter from string inputs, shared by HTTP and MCP.
// since is a Go duration or a number of days ("7d").
func wireFilter(circle, peer, kind, state string, stuckOnly bool, since, limit, cursor string) (service.WireFilter, error) {
	f := service.WireFilter{Circle: circle, Peer: peer, Kind: kind, State: state, StuckOnly: stuckOnly, Cursor: cursor}
	if kind != "" && kind != "ask" && kind != "notify" {
		return f, fmt.Errorf("kind must be ask or notify")
	}
	if since != "" {
		d, err := parseWireSince(since)
		if err != nil {
			return f, err
		}
		f.Since = d
	}
	if limit != "" {
		n, err := strconv.Atoi(limit)
		if err != nil || n <= 0 {
			return f, fmt.Errorf("limit must be a positive number")
		}
		f.Limit = n
	}
	return f, nil
}

func parseWireSince(since string) (time.Duration, error) {
	if days, ok := strings.CutSuffix(since, "d"); ok {
		if n, err := strconv.ParseFloat(days, 64); err == nil && n > 0 {
			return time.Duration(n * float64(24*time.Hour)), nil
		}
	} else if d, err := time.ParseDuration(since); err == nil && d > 0 {
		return d, nil
	}
	return 0, fmt.Errorf("since must be a duration such as 90m, 24h or 7d")
}

// ---- MCP --------------------------------------------------------------------
