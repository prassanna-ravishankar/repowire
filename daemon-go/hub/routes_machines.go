package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

// machinesRelay is the relay client's view of the owner's machines
// (rfcs/machines.md).
type machinesRelay interface {
	MachineDescriptors(ctx context.Context) (rows []map[string]any, homeID, seenAt string, err error)
}

// machinesDeps is GET /machines: this machine's own descriptor, and the
// relay that knows the others (nil when the relay is off).
type machinesDeps struct {
	self  func() map[string]any
	relay machinesRelay
}

// WithMachines wires GET /machines. self describes this machine; relay is
// nil when the relay is off, and this machine is then its own home.
func (h *Hub) WithMachines(self func() map[string]any, relay machinesRelay) *Hub {
	h.machines = &machinesDeps{self: self, relay: relay}
	return h
}

func (h *Hub) registerMachineRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /machines", h.requireAuth(h.handleMachines))
	mux.HandleFunc("PUT /machines/home", h.requireAuth(h.handleSetHome))
}

// handleSetHome moves the owner's home machine on purpose: the relay keeps
// it, so this forwards PUT /api/v1/machines/home with the relay key. Home
// never moves by itself (rfcs/machines.md).
func (h *Hub) handleSetHome(w http.ResponseWriter, r *http.Request) {
	base, key, ok := h.relayHTTPAndKey()
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "the relay is off: this machine is home")
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.ID) == "" {
		writeJSONError(w, http.StatusUnprocessableEntity, "id is required")
		return
	}
	body, _ := json.Marshal(map[string]string{"id": strings.TrimSpace(req.ID)})
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	upstream, err := http.NewRequestWithContext(ctx, http.MethodPut, base+"/api/v1/machines/home", bytes.NewReader(body))
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	upstream.Header.Set("X-API-Key", key)
	upstream.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(upstream)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "relay unreachable: "+err.Error())
		return
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(raw)
}

// handleMachines lists the owner's online machines: the relay's registry,
// with this machine's row marked self. With the relay off (or not answering)
// it is this machine alone, which is then home.
func (h *Hub) handleMachines(w http.ResponseWriter, r *http.Request) {
	answer, ok := h.machinesAnswer(r.Context())
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "machines not configured")
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

// machinesAnswer is GET /machines' answer, and the MCP list_machines tool's
// before its rows are projected; ok is false when machines are not wired.
func (h *Hub) machinesAnswer(ctx context.Context) (map[string]any, bool) {
	if h.machines == nil || h.machines.self == nil {
		return nil, false
	}
	self := h.machines.self()
	id, _ := self["id"].(string)
	if h.machines.relay != nil {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		rows, home, seen, err := h.machines.relay.MachineDescriptors(ctx)
		if err == nil {
			found := false
			for _, row := range rows {
				if row["id"] == id {
					row["self"], found = true, true
				}
			}
			if !found {
				row := cloneMap(self)
				row["self"], row["home"] = true, home == id
				rows = append(rows, row)
			}
			answer := map[string]any{"machines": rows, "home_id": home, "self": id}
			if seen != "" {
				answer["home_seen_at"] = seen
			}
			return answer, true
		}
		// The relay is configured but not answering: this machine alone,
		// and nothing is claimed about home.
		row := cloneMap(self)
		row["self"] = true
		return map[string]any{"machines": []map[string]any{row}, "home_id": "", "self": id, "relay_error": err.Error()}, true
	}
	row := cloneMap(self)
	row["self"], row["home"] = true, true
	return map[string]any{"machines": []map[string]any{row}, "home_id": id, "self": id}, true
}

func cloneMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// machineMaps reads machinesAnswer's rows, which are maps from the relay or
// this machine's own descriptor.
func machineMaps(value any) []map[string]any {
	rows, _ := value.([]map[string]any)
	return rows
}
