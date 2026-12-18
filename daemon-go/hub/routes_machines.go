package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"golang.org/x/sync/singleflight"
	"io"
	"maps"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
)

// machinesRelay is the relay client's view of the owner's machines
// (rfcs/machines.md).
type machinesRelay interface {
	MachineDescriptors(ctx context.Context) (rows []map[string]any, homeID, seenAt string, err error)
}

// machinesLink is the relay as GET and PUT /machines use it: the machines it
// describes, and this machine's install, which PUT /machines/home sends when
// it names this machine (#1582).
type machinesLink interface {
	machinesRelay
	Install() string
}

// machinesDeps is GET /machines: this machine's own descriptor, and the
// relay that knows the others (nil when the relay is off).
type machinesDeps struct {
	self  func() map[string]any
	relay machinesLink
	// describe shares one relay round trip among concurrent machine reads
	// (#865's burst): N GET /peers?machines=all at once cost one
	// machine_list, never a cache; each caller gets its own copy.
	describe singleflight.Group
}

// WithMachines wires GET /machines. self describes this machine; relay is
// nil when the relay is off, and this machine is then its own home.
func (h *Hub) WithMachines(self func() map[string]any, relay machinesLink) *Hub {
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
	id := strings.TrimSpace(req.ID)
	up := map[string]string{"id": id}
	// Naming this machine sends its install: a reinstalled machine, refused at
	// the dial because its old install holds home under this id, takes home
	// back this way, over HTTP rather than the refused socket (#1582).
	if install := h.selfInstall(id); install != "" {
		up["install"] = install
	}
	body, _ := json.Marshal(up)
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

// selfInstall is this machine's install id when id names this machine, else "".
func (h *Hub) selfInstall(id string) string {
	m := h.machines
	if m == nil || m.self == nil || m.relay == nil {
		return ""
	}
	if self, _ := m.self()["id"].(string); self != id {
		return ""
	}
	return m.relay.Install()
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

// describedMachines is one relay answer, shared by the callers that asked
// while it was in flight.
type describedMachines struct {
	rows       []map[string]any
	home, seen string
}

// describeMachines is the relay's machine list. Concurrent callers share one
// round trip, bounded by its own timeout so a caller that gives up does not
// fail the others; each gets its own copy of the rows to mark.
func (h *Hub) describeMachines(ctx context.Context) ([]map[string]any, string, string, error) {
	v, err, _ := h.machines.describe.Do("machines", func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		rows, home, seen, err := h.machines.relay.MachineDescriptors(ctx)
		return describedMachines{rows, home, seen}, err
	})
	d, _ := v.(describedMachines)
	rows := make([]map[string]any, len(d.rows))
	for i, row := range d.rows {
		rows[i] = cloneMap(row)
	}
	return rows, d.home, d.seen, err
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
		rows, home, seen, err := h.describeMachines(ctx)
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

// peersEverywhere is GET /peers?machines=all: this machine's rows, then each
// other online machine's GET /peers through the relay, as the web and the
// app read them (X-Repowire-Machine, the owner's key). Every row's machine
// is the relay's id for the machine it came from, the id `repowire machines`
// prints; every row carries address (peer_id@machine, from this machine's
// own rows while the relay is on), and another machine's rows show their
// display_name as name@machine, as #818's conversation rows do. A
// machine that went offline meanwhile (machine_offline) gives no rows and
// no error; one online but unreadable is named in partial.
func (h *Hub) peersEverywhere(ctx context.Context, local []PeerInfo, query url.Values) map[string]any {
	answer, ok := h.machinesAnswer(ctx)
	selfID := ""
	if ok {
		selfID, _ = answer["self"].(string)
	}
	rows := []map[string]any{}
	for _, info := range local {
		row := wireMap(info)
		if selfID != "" {
			row["machine"] = selfID
		}
		rows = append(rows, row)
	}
	out := map[string]any{"peers": rows}
	if !ok {
		return out
	}
	// Which rows are this machine's, so a client marks the rest as another
	// machine's without asking the relay itself (#820).
	if selfID != "" {
		out["self"] = selfID
	}
	if why, _ := answer["relay_error"].(string); why != "" {
		out["relay_error"] = why
		return out
	}
	base, key, relayOn := h.relayHTTPAndKey()
	var others []string
	for _, m := range machineMaps(answer["machines"]) {
		if id, _ := m["id"].(string); id != "" && m["self"] != true {
			others = append(others, id)
		}
	}
	if !relayOn || len(others) == 0 {
		return out
	}
	sort.Strings(others)
	query = maps.Clone(query)
	query.Del("machines")
	read := make([][]map[string]any, len(others))
	failed := make([]bool, len(others))
	var wg sync.WaitGroup
	for i, id := range others {
		wg.Add(1)
		go func() {
			defer wg.Done()
			read[i], failed[i] = machinePeers(ctx, base, key, id, query)
		}()
	}
	wg.Wait()
	var partial []string
	for i, id := range others {
		if failed[i] {
			partial = append(partial, id)
			continue
		}
		for _, row := range read[i] {
			// Another machine's row reads as its daemon publishes it for a
			// viewer elsewhere (remote_label, remote_name: #832); a daemon
			// before them gives no label and the handle is built here.
			peerID, name := stringOf(row["peer_id"]), stringOf(row["display_name"])
			row["machine"] = id
			row["address"] = proto.Address(peerID, id)
			if remote := stringOf(row["remote_name"]); remote != "" {
				row["display_name"], row["name"] = remote, remote
			} else if name != "" {
				row["display_name"], row["name"] = proto.RemoteName(name, id), proto.RemoteName(name, id)
			}
			if label := stringOf(row["remote_label"]); label != "" {
				row["label"] = label
			} else {
				delete(row, "label")
			}
			rows = append(rows, row)
		}
	}
	out["peers"] = rows
	if len(partial) > 0 {
		out["partial"] = partial
	}
	return out
}

// machinePeers reads one machine's GET /peers through the relay. A machine
// that is offline gives none and no failure.
func machinePeers(ctx context.Context, base, key, machine string, query url.Values) ([]map[string]any, bool) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	target := base + "/peers"
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, true
	}
	req.Header.Set("X-API-Key", key)
	req.Header.Set("X-Repowire-Machine", machine)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, true
	}
	defer resp.Body.Close()
	var body struct {
		Error string           `json:"error"`
		Peers []map[string]any `json:"peers"`
	}
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&body)
	if resp.StatusCode == http.StatusNotFound && body.Error == "machine_offline" {
		return nil, false
	}
	if resp.StatusCode != http.StatusOK || decodeErr != nil {
		return nil, true
	}
	return body.Peers, false
}

func wireMap(value any) map[string]any {
	raw, _ := json.Marshal(value)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return out
}

func stringOf(value any) string {
	s, _ := value.(string)
	return s
}
