package hub

import (
	"context"
	"net/http"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// grantKeyFor is the grant a tool-permission question would use: its asker
// by peer id, its session and its tool. ok is false when the question names
// no session or tool, or its asker can't be proven, so it can't be granted
// (a human's "for this session" then allows once).
func (h *Hub) grantKeyFor(ctx context.Context, metadata map[string]any) (service.GrantKey, bool) {
	session, _ := metadata["session_id"].(string)
	tool, _ := metadata["tool_name"].(string)
	if session == "" || tool == "" {
		return service.GrantKey{}, false
	}
	peer, ok := h.askerPeer(ctx, metadata, session)
	if !ok {
		return service.GrantKey{}, false
	}
	return service.GrantKey{Peer: peer, Session: session, Tool: tool}, true
}

// askerPeer is the registered peer a hook's question comes from, by what the
// hook proves rather than its from_peer (a cwd basename, not the registered
// name): the pane it runs in, else the peer executing its runtime session.
// Never a name: a grant filed under one could be listed and revoked under
// another peer of that name.
func (h *Hub) askerPeer(ctx context.Context, metadata map[string]any, session string) (string, bool) {
	if pane, _ := metadata["pane_id"].(string); pane != "" {
		socket, _ := metadata["tmux_socket"].(string)
		if p, ok := h.reg.GetPeerByPane(proto.PaneOf(socket, pane)); ok {
			return string(p.PeerID), true
		}
	}
	if h.store == nil {
		return "", false
	}
	binding, err := h.store.GetByRuntimeSession(ctx, session, nil, nil)
	if err != nil || binding == nil || binding.CurrentExecutorPeerID == nil {
		return "", false
	}
	if p, ok := h.reg.GetPeer(proto.PeerID(*binding.CurrentExecutorPeerID)); ok {
		return string(p.PeerID), true
	}
	return "", false
}

// grantPeer resolves a peer by id, then by name, to its peer id; an unknown
// name stays as given.
func (h *Hub) grantPeer(name string) string {
	if p := h.senderPeer(&name); p != nil {
		return string(p.PeerID)
	}
	return name
}

// grantRefusal names who answered allow_session when it was not the human:
// any named answerer that doesn't resolve to the human (an agent through MCP
// or mail, the asker itself, the CLI's own identity, any other name). An
// answer with no answerer is the human's surfaces (the app, the dashboard, a
// bot). "" when the human may grant. One identity rule: the registry's, which
// also reads the human's aliases (#740).
func (h *Hub) grantRefusal(from *string) string {
	if from == nil || *from == "" {
		return ""
	}
	human, _ := h.humanPeer()
	if p, err := h.reg.ResolveAddress(*from, nil); err == nil && p != nil && human != "" && p.PeerID == human {
		return ""
	}
	return *from
}

// screenAllowSession turns an allow_session answer into a plain allow unless
// the human gave it, and records why; a human's leaves its intent for the
// blocked question to turn into a grant.
func (h *Hub) screenAllowSession(ctx context.Context, req *AnswerRequest, scope string) {
	if scope != "tool_permission" || req.OptionID == nil || *req.OptionID != service.AllowSessionOption {
		return
	}
	if by := h.grantRefusal(req.FromPeer); by != "" {
		allow := service.AllowOption
		req.OptionID = &allow
		h.ask.reg.AddEvent(ctx, "approval_grant_refused", map[string]any{
			"correlation_id": req.CorrelationID, "by": by, "reason": "only the human grants a session",
		})
		return
	}
	h.grants.Intend(req.CorrelationID, inboxSurfaceFrom(ctx))
}

func (h *Hub) registerApprovalGrantRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /peers/{name}/approval-grants", h.requireAuth(h.handleListApprovalGrants))
	mux.HandleFunc("DELETE /peers/{name}/approval-grants/{grant_id}", h.requireAuth(h.handleRevokeApprovalGrant))
}

func (h *Hub) handleListApprovalGrants(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"grants": h.grants.List(h.grantPeer(r.PathValue("name")))})
}

func (h *Hub) handleRevokeApprovalGrant(w http.ResponseWriter, r *http.Request) {
	peer := h.grantPeer(r.PathValue("name"))
	if !h.grants.Revoke(peer, r.PathValue("grant_id")) {
		writeJSONError(w, http.StatusNotFound, "no such grant")
		return
	}
	h.ask.reg.AddEvent(r.Context(), "approval_grant_revoked", map[string]any{"peer_id": peer, "grant_id": r.PathValue("grant_id")})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
