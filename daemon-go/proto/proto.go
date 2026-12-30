// Package proto defines the authoritative wire contract and identity types for
// the repowire daemon hub. It is a leaf package: it imports nothing from the
// rest of the project. Identity is split into two DISTINCT named types so that
// passing a DisplayName where a PeerID is required is a COMPILE error, which is
// the whole point of the Go port.
package proto

import (
	"encoding/json"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// Identity newtypes. PeerID is immutable, daemon-assigned, unique, format
// "repow-{circle}-{uuid8}". DisplayName is human-facing, mutable, NOT unique.
// They are deliberately distinct named types: routing APIs take PeerID, wire
// frames carry DisplayName, and the compiler refuses to confuse them.
// ---------------------------------------------------------------------------

// PeerID is the canonical, daemon-assigned, immutable peer identifier.
type PeerID string

// DisplayName is the human-facing routing name. May collide across peers.
type DisplayName string

func (p PeerID) String() string      { return string(p) }
func (d DisplayName) String() string { return string(d) }

// CircleBoundary selects which tmux container defines the implicit circle.
type CircleBoundary string

const (
	CircleBoundarySession CircleBoundary = "session"
	CircleBoundaryWindow  CircleBoundary = "window"
)

func (b CircleBoundary) Valid() bool {
	return b == CircleBoundarySession || b == CircleBoundaryWindow
}

// TmuxCircle returns the circle implied by tmux evidence. Window IDs are
// server-unique and stable across window renames and index changes.
func TmuxCircle(boundary CircleBoundary, sessionName, windowID string) string {
	switch boundary {
	case CircleBoundarySession:
		return sessionName
	case CircleBoundaryWindow:
		if uuid, ok := strings.CutPrefix(windowID, RexWindowPrefix); ok {
			if !isUUID(uuid) {
				return ""
			}
			return "window-" + uuid // a rex window (window:<uuid>)
		}
		id := strings.TrimPrefix(windowID, "@")
		if id == "" || strings.Trim(id, "0123456789") != "" {
			return ""
		}
		return "window-" + id
	default:
		return ""
	}
}

// ---------------------------------------------------------------------------
// Typed enums. String values MUST match the Python wire contract exactly.
// ---------------------------------------------------------------------------

// PeerStatus is liveness state. Typed enum; not a bare string.
type PeerStatus string

const (
	StatusOnline  PeerStatus = "online"
	StatusBusy    PeerStatus = "busy"
	StatusOffline PeerStatus = "offline"
)

func (s PeerStatus) Valid() bool {
	switch s {
	case StatusOnline, StatusBusy, StatusOffline:
		return true
	}
	return false
}

// PeerRole is the peer's role in the mesh.
type PeerRole string

const (
	RoleAgent        PeerRole = "agent"
	RoleService      PeerRole = "service"
	RoleOrchestrator PeerRole = "orchestrator"
	RoleHuman        PeerRole = "human"
)

func (r PeerRole) Valid() bool {
	switch r {
	case RoleAgent, RoleService, RoleOrchestrator, RoleHuman:
		return true
	}
	return false
}

// BypassesCircles reports whether this role auto-bypasses circle boundaries.
func (r PeerRole) BypassesCircles() bool {
	return r == RoleService || r == RoleOrchestrator || r == RoleHuman
}

// TurnState is per-turn progress, orthogonal to PeerStatus. The empty string
// is the "unknown / nil" case (pre-feature peers, before any hook fired).
type TurnState string

const (
	TurnUnknown          TurnState = ""
	TurnIdle             TurnState = "idle"
	TurnWorking          TurnState = "working"
	TurnAwaitingInput    TurnState = "awaiting_input"
	TurnPendingFirstTurn TurnState = "pending_first_turn"
)

// AgentType is the coding-agent runtime backing a peer.
type AgentType string

const (
	AgentClaudeCode AgentType = "claude-code"
	AgentOpenCode   AgentType = "opencode"
	AgentCodex      AgentType = "codex"
	AgentPi         AgentType = "pi"
	// AgentAntigravity is agy, run by the daemon over ACP: it has no pane and
	// no hooks (service.ACPPeers).
	AgentAntigravity AgentType = "antigravity"
	AgentMCPHTTP     AgentType = "mcp-http"
	// AgentHuman backs the daemon-owned human peer. Like mcp-http it is never
	// a WebSocket runtime.
	AgentHuman AgentType = "human"
)

func (a AgentType) Valid() bool {
	switch a {
	case AgentClaudeCode, AgentOpenCode, AgentCodex, AgentPi, AgentAntigravity, AgentMCPHTTP, AgentHuman:
		return true
	}
	return false
}

// ---------------------------------------------------------------------------
// Peer: in-memory peer record. Identity fields use the newtypes.
// ---------------------------------------------------------------------------

// Peer is a member of the mesh. PeerID is identity; DisplayName is addressing.
type Peer struct {
	PeerID      PeerID      `json:"peer_id"`
	DisplayName DisplayName `json:"display_name"`
	Path        string      `json:"path"`
	Machine     string      `json:"machine"`

	TmuxSession *string `json:"tmux_session,omitempty"`
	PaneID      *string `json:"pane_id,omitempty"`
	// TmuxSocket is the tmux server PaneID belongs to (its canonical socket
	// path): a pane id names a pane only within one server (#1033).
	TmuxSocket *string `json:"tmux_socket,omitempty"`

	Backend AgentType `json:"backend"`
	Model   *string   `json:"model,omitempty"`
	Circle  string    `json:"circle"`
	Role    PeerRole  `json:"role"`

	Status    PeerStatus `json:"status"`
	TurnState TurnState  `json:"turn_state,omitempty"`
	LastSeen  *time.Time `json:"last_seen,omitempty"`

	Metadata    map[string]any `json:"metadata,omitempty"`
	Description string         `json:"description"`
	AgentPID    *int           `json:"agent_pid,omitempty"`

	// Provenance is flattened onto the wire (source, parent_runtime_id,
	// ephemeral, addressable, addressable_reason).
	Provenance
}

// SessionMapping is the durable identity row persisted to peer_session_mappings.
// SessionID column in SQLite is the peer_id, so it is typed PeerID here.
type SessionMapping struct {
	SessionID   PeerID      `json:"session_id"`
	DisplayName DisplayName `json:"display_name"`
	Circle      string      `json:"circle"`
	Backend     AgentType   `json:"backend"`
	Path        *string     `json:"path,omitempty"`
	Role        PeerRole    `json:"role"`
	UpdatedAt   time.Time   `json:"updated_at"`
	Description string      `json:"description"`
	// DescriptionSetAt is when the peer last changed its description: the age
	// of its self-claim, which routing records as a staleness signal.
	DescriptionSetAt *time.Time `json:"description_set_at,omitempty"`
	Model            *string    `json:"model,omitempty"`
	AgentPID         *int       `json:"agent_pid,omitempty"`
	Provenance       Provenance `json:"provenance"`
}

// ---------------------------------------------------------------------------
// Capability advertisement constants (match protocol/capabilities.py).
// ---------------------------------------------------------------------------

const (
	CurrentHookVersion  = 2 // 2: offline posts carry the execution's pane_id and agent_pid
	CapDeliveryReceipts = "delivery_receipts"
	CapRuntimeInbox     = "runtime_inbox"
	CapThreadSteering   = "thread_steering"
	// CapInboxSurface marks a client that renders the human inbox: it
	// understands inbox_item frames and acks each one.
	CapInboxSurface = "inbox_surface"
	// CapInboxHold marks an inbox surface that can be held in quiet hours
	// (#476): it understands surface_hold and answers with surface_release
	// at the time it names. A surface without it is never held, so nothing
	// waits without a way out.
	CapInboxHold          = "inbox_hold"
	PaneUnsafeStrikeLimit = 3
)

func HasCapability(metadata map[string]any, capability string) bool {
	switch values := metadata["capabilities"].(type) {
	case []string:
		for _, value := range values {
			if value == capability {
				return true
			}
		}
	case []any:
		for _, value := range values {
			if value == capability {
				return true
			}
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Wire frames. JSON shape is IDENTICAL to the Python daemon. Frames are
// distinguished by their "type" field. ConnectFrame.PeerID is *PeerID so the
// claimed-id-on-reconnect case stays type-safe; DisplayName fields on outbound
// frames carry DisplayName (addressing), never PeerID.
// ---------------------------------------------------------------------------

// FrameType is the discriminator value of the "type" wire field.
type FrameType string

const (
	// Client -> Daemon
	FrameConnect     FrameType = "connect"
	FrameStatus      FrameType = "status"
	FramePong        FrameType = "pong"
	FrameDeliveryAck FrameType = "delivery_ack"
	FrameError       FrameType = "error"
	// Daemon -> Client
	FrameConnected FrameType = "connected"
	FrameAsk       FrameType = "ask"
	FrameNotify    FrameType = "notify"
	FrameBroadcast FrameType = "broadcast"
	FramePing      FrameType = "ping"
	// FrameInboxItem pushes one human-inbox item to a surface that declared
	// CapInboxSurface. The surface answers with a delivery_ack whose
	// status is "pushed" or "failed".
	FrameInboxItem FrameType = "inbox_item"
	// FrameInboxResolved tells a CapInboxSurface surface that an item it
	// rendered was closed by its sender (#732): {item_id, resolution, by,
	// reason, refs}. refs are the surface's own message refs for the item, so
	// it can mark them; no receipt is expected.
	FrameInboxResolved FrameType = "inbox_resolved"
	// FrameSurfaceHold tells a CapInboxHold surface that items wait for it:
	// {held, release_at (RFC 3339 UTC)}. The surface sends FrameSurfaceRelease
	// at release_at, or at once when that is already past.
	FrameSurfaceHold    FrameType = "surface_hold"
	FrameSurfaceRelease FrameType = "surface_release"
)

// IsMobileBridge reports whether a registration is one of the daemon's own
// phone bridges, whose public names (telegram, slack) are part of the protocol.
func IsMobileBridge(name DisplayName, path *string, role PeerRole) bool {
	if role != RoleService || path == nil {
		return false
	}
	value := string(name)
	return (value == "telegram" || value == "slack") && *path == "/"+value
}

// IsInboxSurface reports whether p is a client that renders the human inbox:
// a phone bridge, or any peer that declared CapInboxSurface.
func IsInboxSurface(p *Peer) bool {
	if p == nil {
		return false
	}
	path := p.Path
	if IsMobileBridge(p.DisplayName, &path, p.Role) {
		return true
	}
	return HasCapability(p.Metadata, CapInboxSurface)
}

// Envelope is the minimal pre-parse used to read the "type" field, then
// re-unmarshal into the concrete frame. Use json.RawMessage to defer.
type Envelope struct {
	Type FrameType `json:"type"`
}

// ConnectFrame is the first client->daemon message. Field names match Python.
type ConnectFrame struct {
	Type         FrameType   `json:"type"` // "connect"
	DisplayName  DisplayName `json:"display_name"`
	Circle       string      `json:"circle"`
	Backend      AgentType   `json:"backend"`
	Path         *string     `json:"path,omitempty"`
	TmuxSession  *string     `json:"tmux_session,omitempty"`
	PaneID       *string     `json:"pane_id,omitempty"`
	TmuxSocket   *string     `json:"tmux_socket,omitempty"`
	CircleSource *string     `json:"circle_source,omitempty"`
	Role         PeerRole    `json:"role"`
	AuthToken    *string     `json:"auth_token,omitempty"`
	HookVersion  *int        `json:"hook_version,omitempty"`
	// HookBuild is the build (release version) of the binary the ws-hook
	// runs; absent from hooks older than #703.
	HookBuild    *string        `json:"hook_build,omitempty"`
	Capabilities []string       `json:"capabilities,omitempty"`
	Model        *string        `json:"model,omitempty"`
	ModelDetails map[string]any `json:"model_details,omitempty"`
	AgentPID     *int           `json:"agent_pid,omitempty"`
	PeerID       *PeerID        `json:"peer_id,omitempty"` // claimed on reconnect
	// RuntimeSession is the agent's runtime session id, as its SessionStart
	// registered it (#1550); absent from older hooks.
	RuntimeSession *string `json:"runtime_session,omitempty"`
	// NativeName is the runtime's own session name; it becomes the address.
	NativeName *string `json:"native_name,omitempty"`
	// HookEpoch is the epoch the connecting hook holds for its peer and pane
	// (#1399): "" for an epoch-aware client that has none yet, absent for one
	// that predates epochs.
	HookEpoch *string `json:"hook_epoch,omitempty"`
	// Provenance is explicit source evidence from native clients (OpenCode and
	// Pi send {source: "hook"}); absent keeps what the daemon knows.
	Provenance *Provenance `json:"provenance,omitempty"`
}

// ConnectedFrame is the daemon's reply. session_id IS the assigned peer_id.
type ConnectedFrame struct {
	Type        FrameType   `json:"type"` // "connected"
	SessionID   PeerID      `json:"session_id"`
	DisplayName DisplayName `json:"display_name"`
	// HookEpoch is the epoch this connection now holds, which its reconnects
	// present (#1399); absent for a client that predates epochs.
	HookEpoch string `json:"hook_epoch,omitempty"`
}

// StatusFrame reports liveness/turn (client -> daemon).
type StatusFrame struct {
	Type      FrameType  `json:"type"` // "status"
	Status    PeerStatus `json:"status"`
	TurnState *TurnState `json:"turn_state,omitempty"`
}

// ErrorFrame is bidirectional. Code is set for typed rejections (peer_retired).
// Final marks a rejection no proof can lift (an operator closed the peer_id): a
// runtime stops reconnecting. Clients that predate it still see peer_retired.
type ErrorFrame struct {
	Type          FrameType `json:"type"` // "error"
	Code          string    `json:"code,omitempty"`
	Error         string    `json:"error"`
	Final         bool      `json:"final,omitempty"`
	CorrelationID *string   `json:"correlation_id,omitempty"`
}

// QueryFrame is daemon -> client; expects a ResponseFrame keyed by CorrelationID.
type QueryFrame struct {
	Type          FrameType   `json:"type"` // "query"
	CorrelationID string      `json:"correlation_id"`
	FromPeer      DisplayName `json:"from_peer"`
	Text          string      `json:"text"`
	DeliveryID    *string     `json:"delivery_id,omitempty"`
}

// MarshalFrame is a tiny helper so implementers serialize with stable shape.
func MarshalFrame(v any) ([]byte, error) { return json.Marshal(v) }
