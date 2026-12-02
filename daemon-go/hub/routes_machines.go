package hub

import (
	"context"
	"net/http"
	"time"
)

// machinesRelay is the relay client's view of the owner's machines
// (rfcs/machines.md).
type machinesRelay interface {
	MachineDescriptors(ctx context.Context) ([]map[string]any, string, error)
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
}

// handleMachines lists the owner's online machines: the relay's registry,
// with this machine's row marked self. With the relay off (or not answering)
// it is this machine alone, which is then home.
func (h *Hub) handleMachines(w http.ResponseWriter, r *http.Request) {
	if h.machines == nil || h.machines.self == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "machines not configured")
		return
	}
	self := h.machines.self()
	id, _ := self["id"].(string)
	if h.machines.relay != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		rows, home, err := h.machines.relay.MachineDescriptors(ctx)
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
			writeJSON(w, http.StatusOK, map[string]any{"machines": rows, "home_id": home, "self": id})
			return
		}
		// The relay is configured but not answering: this machine alone,
		// and nothing is claimed about home.
		row := cloneMap(self)
		row["self"] = true
		writeJSON(w, http.StatusOK, map[string]any{"machines": []map[string]any{row}, "home_id": "", "self": id, "relay_error": err.Error()})
		return
	}
	row := cloneMap(self)
	row["self"], row["home"] = true, true
	writeJSON(w, http.StatusOK, map[string]any{"machines": []map[string]any{row}, "home_id": id, "self": id})
}

func cloneMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
