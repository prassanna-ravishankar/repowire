package hub

import (
	"net/http"
)

// POST /acp/permissions/{request_id}/decision is deprecated: the ACP broker
// is removed, and the one remaining caller, an OpenCode plugin installed
// before the removal, uses it only to withdraw a tool-permission question
// answered at its own prompt. For one release it is an alias of POST /answer
// with outcome "cancelled", so such a question leaves the human's surfaces
// at once instead of at its timeout. Removed with #999.
func (h *Hub) registerACPPermissionAlias(mux *http.ServeMux) {
	mux.HandleFunc("POST /acp/permissions/{request_id}/decision", h.requireAuth(h.handleACPPermissionAlias))
}

type acpPermissionAliasRequest struct {
	Outcome string  `json:"outcome"`
	Message *string `json:"message,omitempty"`
}

func (h *Hub) handleACPPermissionAlias(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Deprecation", "true")
	if !h.askReady(w) {
		return
	}
	var req acpPermissionAliasRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Outcome != "cancelled" {
		writeJSONError(w, http.StatusUnprocessableEntity, "deprecated route: only outcome cancelled is accepted; use POST /answer")
		return
	}
	if _, err := h.answerDirect(r.Context(), AnswerRequest{CorrelationID: r.PathValue("request_id"), Outcome: "cancelled", Message: req.Message}); err != nil {
		writeRouteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "request_id": r.PathValue("request_id"), "outcome": "cancelled"})
}
