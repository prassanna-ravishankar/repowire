package hub

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// events_stream.go owns GET /events/stream — the Server-Sent Events fan-out of
// the dashboard event window. It mirrors the Python daemon.routes.messages
// stream_events handler: event-driven, never a poll. The handler subscribes to
// the registry's event fan-out, flushes the currently-buffered window, then
// blocks on the subscribe channel (waking on every AddEvent) with a periodic
// comment-frame keepalive so both ends notice a dead socket.
//
// Wire shape: each event is the same map the GET /events route emits
// (routes_events.go / peer.Registry.GetEvents), serialised as a single SSE
// `data:` frame. Clients (the dashboard) depend on this exact framing.

// sseHeartbeat is the keepalive interval. Long enough that idle connections are
// not chatty, short enough that proxies/clients notice a dead socket. Matches
// the Python SSE_HEARTBEAT_SECS.
const sseHeartbeat = 15 * time.Second

// sseWriteTimeout bounds each write batch (initial replay, wake-driven batch,
// keepalive): a wedged client must not park the handler goroutine forever.
const sseWriteTimeout = 30 * time.Second

// EventsStreamRoutes registers GET /events/stream behind the shared bearer-token
// gate. Kept separate from EventRoutes so the SSE handler (which holds the
// connection open) is wired with one line and the base events group is
// untouched. Registered after EventRoutes in Hub.Routes.
func (h *Hub) EventsStreamRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /events/stream", h.requireAuth(h.handleEventsStream))
}

// handleEventsStream streams dashboard events over SSE.
//
// ?since=<event id> resumes a stream: the first batch is only what followed
// that event, as GET /events?since. A client reopening a stream that a proxy
// cut (the hosted relay's load balancer ends long responses) then gets the
// events it missed instead of the whole window again. An id no longer held
// falls back to the whole window (EventsSince), so nothing is skipped; the
// client drops what it already has by id.
//
// Subscribe-before-flush so an event added concurrently with the initial flush
// still wakes the loop. The loop selects on: the request context (client gone),
// the subscribe channel (drain EventsSince(cursor), advance cursor), and a 15s
// ticker (write a `: keepalive` comment frame). Requires an http.Flusher; 500 if
// the ResponseWriter cannot flush (fail loud rather than silently buffer forever).
func (h *Hub) handleEventsStream(w http.ResponseWriter, r *http.Request) {
	if _, ok := w.(http.Flusher); !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no") // disable nginx buffering
	w.WriteHeader(http.StatusOK)

	// Subscribe before the initial flush so events added during the flush still
	// raise the wake channel for the next loop iteration.
	wake, unsubscribe := h.reg.SubscribeEvents()
	defer unsubscribe()

	// A stream the dashboard opens as its inbox surface reports which items it
	// flushed, which is the dashboard's push receipt.
	wrote := func([]map[string]any) {}
	if h.dashboard != nil && r.URL.Query().Get("surface") == "dashboard" {
		defer h.dashboard.attach()()
		wrote = h.dashboard.wrote
	}

	// rc lets us bound each write batch below; SetWriteDeadline may return
	// ErrNotSupported for exotic ResponseWriter wrappers — best-effort hardening,
	// so that error is ignored rather than aborting the stream.
	rc := http.NewResponseController(w)

	since := r.URL.Query().Get("since")
	lastEventID := since
	initial := h.reg.EventsSince(since)
	_ = rc.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
	for _, ev := range h.filterActivity(initial, time.Now()) {
		if !writeSSEEvent(w, ev) {
			return
		}
	}
	if n := len(initial); n > 0 {
		lastEventID, _ = initial[n-1]["id"].(string)
	}
	// Only a batch that reached the client counts as the dashboard's receipt.
	if rc.Flush() != nil {
		return
	}
	wrote(initial)
	// A wake raised since subscribing is left pending, never drained: it may
	// be the only signal for an event added after the batch above was read
	// (say during its flush). A stale wake costs one empty EventsSince.

	ticker := time.NewTicker(sseHeartbeat)
	defer ticker.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
			newEvents := h.reg.EventsSince(lastEventID)
			_ = rc.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
			for _, ev := range h.filterActivity(newEvents, time.Now()) {
				if !writeSSEEvent(w, ev) {
					return
				}
			}
			if n := len(newEvents); n > 0 {
				lastEventID, _ = newEvents[n-1]["id"].(string)
			}
			if rc.Flush() != nil {
				return
			}
			wrote(newEvents)
		case <-ticker.C:
			_ = rc.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			if rc.Flush() != nil {
				return
			}
		}
	}
}

// writeSSEEvent serialises an event map as a single SSE data frame. Returns false
// if the JSON encode or the write fails (the connection is then abandoned by the
// caller). A frame that cannot be encoded is skipped rather than aborting the
// stream — a single malformed event must not kill a live dashboard feed.
func writeSSEEvent(w http.ResponseWriter, ev map[string]any) bool {
	payload, err := json.Marshal(ev)
	if err != nil {
		return true // skip the unencodable event, keep the stream alive
	}
	_, werr := fmt.Fprintf(w, "data: %s\n\n", payload)
	return werr == nil
}
