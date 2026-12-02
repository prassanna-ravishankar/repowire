package relayserver

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Machines as a primitive (rfcs/machines.md). A daemon describes itself in a
// machine_hello frame on every connect; the relay keeps that descriptor on
// the live connection, in memory, and drops it on disconnect. The one thing
// it stores is each owner's home machine: the machine whose inbox is the
// human's, where requests that name no machine go.

// machineHello is what a daemon says about itself. The relay adds the id
// (the connection's daemon_id), the owner, home and connected_at.
type machineHello struct {
	Kind         string          `json:"kind"`
	Backends     []string        `json:"backends"`
	Capabilities map[string]bool `json:"capabilities"`
	Version      string          `json:"version"`
	Schema       int             `json:"schema"`
}

// MachineDescriptor is one row of GET /api/v1/machines.
type MachineDescriptor struct {
	ID       string   `json:"id"`
	Owner    string   `json:"owner"`
	Kind     string   `json:"kind"`
	Backends []string `json:"backends"`
	// Capabilities has the shape of GET /conversations' capabilities: each
	// flag the machine has, true.
	Capabilities map[string]bool `json:"capabilities"`
	Version      string          `json:"version,omitempty"`
	Schema       int             `json:"schema,omitempty"`
	Home         bool            `json:"home"`
	ConnectedAt  string          `json:"connected_at"`
}

// machineHeader names the machine a client request is for. EventSource
// cannot send headers, so the machine query parameter does the same; the
// header wins when both are sent.
const machineHeader = "X-Repowire-Machine"

var (
	errMachineTaken = errors.New("machine_id_taken")
	errDraining     = errors.New("relay draining")
)

// sameMachine reports whether a new connection may replace an existing one
// under the same id: the same install reconnecting, or a daemon too old to
// say which install it is.
func sameMachine(existing, incoming string) bool {
	return existing == "" || incoming == "" || existing == incoming
}

// descriptor is conn as a registry row. Callers hold s.mu.
func (s *Server) descriptorLocked(conn *daemonConn, home string) MachineDescriptor {
	d := MachineDescriptor{ID: conn.daemonID, Owner: conn.userID, Kind: "daemon", Backends: []string{}, Capabilities: map[string]bool{},
		Home: conn.daemonID == home, ConnectedAt: conn.connectedAt.Format(time.RFC3339Nano)}
	if h := conn.hello; h != nil {
		if h.Kind != "" {
			d.Kind = h.Kind
		}
		d.Backends = append(d.Backends, h.Backends...)
		for flag, on := range h.Capabilities {
			if on {
				d.Capabilities[flag] = true
			}
		}
		d.Version, d.Schema = h.Version, h.Schema
	}
	return d
}

// machines lists an owner's online machines, by id.
func (s *Server) machines(userID string) ([]MachineDescriptor, string, error) {
	home, err := s.tokens.home(userID)
	s.mu.Lock()
	out := make([]MachineDescriptor, 0, len(s.users[userID]))
	for _, conn := range s.users[userID] {
		out = append(out, s.descriptorLocked(conn, home))
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, home, err
}

// onMachineHello records a daemon's descriptor, pins the owner's home on
// the first machine with an inbox, and tells the daemon whether it is home.
func (s *Server) onMachineHello(ctx context.Context, conn *daemonConn, msg map[string]any) {
	hello := machineHello{Kind: stringValue(msg["kind"]), Version: stringValue(msg["version"]), Schema: intValue(msg["schema"], 0),
		Backends: stringList(msg["backends"]), Capabilities: flags(msg["capabilities"])}
	if hello.Kind != "daemon" {
		hello.Kind = "daemon" // managed machines are described by the relay itself (Phase 2)
	}
	s.mu.Lock()
	conn.hello = &hello
	s.mu.Unlock()
	var home string
	var err error
	if hello.Capabilities["inbox"] {
		home, err = s.tokens.pinHome(conn.userID, conn.daemonID)
	} else {
		home, err = s.tokens.home(conn.userID)
	}
	ack := map[string]any{"type": "machine_hello_ack", "id": conn.daemonID, "home": err == nil && home == conn.daemonID, "home_id": home}
	if err != nil {
		ack["error"] = "home unavailable"
	}
	_ = conn.write(ctx, ack)
}

// target picks the daemon a client request for userID goes to: the machine
// named, else the owner's home, else (no home pinned yet, as with daemons
// too old to say hello) the earliest connected. It never falls back from an
// offline home to another machine: a write there would land in an inbox
// that is not the human's. On failure it returns the status and body.
func (s *Server) target(userID, named string) (*daemonConn, int, any) {
	if named != "" {
		if conn := s.daemon(userID, named); conn != nil {
			return conn, 0, nil
		}
		return nil, http.StatusNotFound, map[string]any{"error": "machine_offline", "machine": named, "detail": "Machine " + named + " is not connected"}
	}
	home, err := s.tokens.home(userID)
	if err != nil {
		return nil, http.StatusServiceUnavailable, map[string]any{"detail": "Relay state unavailable"}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.users[userID]) == 0 {
		return nil, http.StatusBadGateway, map[string]any{"detail": "No daemon connected"}
	}
	if home == "" {
		var first *daemonConn
		for _, conn := range s.users[userID] {
			if first == nil || conn.connectedAt.Before(first.connectedAt) || (conn.connectedAt.Equal(first.connectedAt) && conn.daemonID < first.daemonID) {
				first = conn
			}
		}
		return first, 0, nil
	}
	if conn := s.connections[connKey(userID, home)]; conn != nil {
		return conn, 0, nil
	}
	online := make([]string, 0, len(s.users[userID]))
	for _, conn := range s.users[userID] {
		online = append(online, conn.daemonID)
	}
	sort.Strings(online)
	return nil, http.StatusServiceUnavailable, map[string]any{"error": "home_offline", "home_id": home, "machines": online,
		"detail": "Home machine " + home + " is not connected; name one of the online machines"}
}

// requestTarget is target for a client request: the machine it names by
// header or query parameter. The parameter is the relay's, so it is removed
// before the request is tunneled.
func (s *Server) requestTarget(w http.ResponseWriter, r *http.Request, userID string) *daemonConn {
	named := strings.TrimSpace(r.Header.Get(machineHeader))
	if q := r.URL.Query(); q.Has("machine") {
		if named == "" {
			named = strings.TrimSpace(q.Get("machine"))
		}
		q.Del("machine")
		r.URL.RawQuery = q.Encode()
	}
	r.Header.Del(machineHeader)
	conn, status, body := s.target(userID, named)
	if conn == nil {
		writeJSON(w, status, body)
	}
	return conn
}

// listMachines is GET /api/v1/machines: the owner's online machines, with
// the home machine marked (home_id names it even while it is offline).
func (s *Server) listMachines(w http.ResponseWriter, r *http.Request) {
	key, ok := s.clientKey(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "Invalid API key")
		return
	}
	rows, home, err := s.machines(key.UserID)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Relay state unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"machines": rows, "home_id": home})
}

// setHomeMachine is PUT /api/v1/machines/home: the human moves home on
// purpose. It must be an online machine that has an inbox.
func (s *Server) setHomeMachine(w http.ResponseWriter, r *http.Request) {
	key, ok := s.clientKey(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "Invalid API key")
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if decodeJSON(r, &req) != nil || strings.TrimSpace(req.ID) == "" {
		writeError(w, http.StatusBadRequest, "id is required")
		return
	}
	conn := s.daemon(key.UserID, req.ID)
	if conn == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "machine_offline", "machine": req.ID, "detail": "Machine " + req.ID + " is not connected"})
		return
	}
	s.mu.Lock()
	inbox := conn.hello != nil && conn.hello.Capabilities["inbox"]
	s.mu.Unlock()
	if !inbox {
		writeError(w, http.StatusConflict, "Machine "+req.ID+" has no inbox, so it cannot be home")
		return
	}
	if err := s.tokens.setHome(key.UserID, req.ID); err != nil {
		writeError(w, http.StatusServiceUnavailable, "Relay state unavailable")
		return
	}
	s.announceHome(key.UserID, req.ID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "home_id": req.ID})
}

// announceHome tells each of the owner's machines whether it is home now.
func (s *Server) announceHome(userID, home string) {
	for _, conn := range s.allDaemons(userID) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = conn.write(ctx, map[string]any{"type": "machine_hello_ack", "id": conn.daemonID, "home": conn.daemonID == home, "home_id": home})
		cancel()
	}
}

// flags reads a capability set: an object of flags, as /conversations
// sends it, or a list of names.
func flags(value any) map[string]bool {
	out := map[string]bool{}
	switch typed := value.(type) {
	case map[string]any:
		for flag, on := range typed {
			if b, _ := on.(bool); b && flag != "" {
				out[flag] = true
			}
		}
	case []any:
		for _, flag := range stringList(typed) {
			out[flag] = true
		}
	}
	return out
}

func stringList(value any) []string {
	items, _ := value.([]any)
	out := make([]string, 0, len(items))
	for _, item := range items {
		if text, ok := item.(string); ok && text != "" {
			out = append(out, text)
		}
	}
	sort.Strings(out)
	return out
}

// Home is kept beside share links: in the state database when there is one,
// else in memory, as a relay without a state file always kept everything.

func (s *tokenStore) home(userID string) (string, error) {
	if s.db == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.homes[userID], nil
	}
	var machine string
	err := s.db.QueryRow("SELECT machine FROM relay_homes WHERE user_id = ?", userID).Scan(&machine)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return machine, err
}

// pinHome makes machine the owner's home unless one is already pinned, and
// returns the home. A reconnect or a restart never moves it.
func (s *tokenStore) pinHome(userID, machine string) (string, error) {
	if s.db == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.homes[userID] == "" {
			s.homes[userID] = machine
		}
		return s.homes[userID], nil
	}
	if _, err := s.db.Exec("INSERT OR IGNORE INTO relay_homes (user_id, machine) VALUES (?, ?)", userID, machine); err != nil {
		return "", err
	}
	return s.home(userID)
}

func (s *tokenStore) setHome(userID, machine string) error {
	if s.db == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.homes[userID] = machine
		return nil
	}
	_, err := s.db.Exec("INSERT INTO relay_homes (user_id, machine) VALUES (?, ?) ON CONFLICT(user_id) DO UPDATE SET machine = excluded.machine", userID, machine)
	return err
}
