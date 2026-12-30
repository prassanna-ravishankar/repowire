package hub

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/proto"
)

func addMCPTool[T any](srv *mcp.Server, name, description string, fn func(context.Context, string, T) (string, error)) {
	addMCPToolRaw(srv, name, description, func(ctx context.Context, caller string, _ json.RawMessage, args T) (string, error) {
		return fn(ctx, caller, args)
	})
}

// addMCPToolRaw also hands the handler the raw arguments, for tools whose
// meaning depends on whether a key was sent at all.
func addMCPToolRaw[T any](srv *mcp.Server, name, description string, fn func(context.Context, string, json.RawMessage, T) (string, error)) {
	mcp.AddTool(srv, &mcp.Tool{Name: name, Description: description}, func(ctx context.Context, req *mcp.CallToolRequest, args T) (*mcp.CallToolResult, any, error) {
		var raw json.RawMessage
		if req != nil && req.Params != nil {
			raw = req.Params.Arguments
		}
		text, err := fn(ctx, callerIdentity(req), raw, args)
		if err != nil {
			return nil, nil, err
		}
		return textResult(text), nil, nil
	})
}

// mcpCallerPeer resolves the calling peer for a tool that acts on the
// caller's own state; the anonymous HTTP identity has none.
func (h *Hub) mcpCallerPeer(caller, tool string) (*proto.Peer, error) {
	if caller != mcpDefaultIdentity {
		if p, _ := h.reg.ResolvePeer(caller, nil); p != nil {
			return p, nil
		}
	}
	return nil, fmt.Errorf("%s requires a registered peer identity", tool)
}

func jsonResult(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

func requireMCPAdmin(h *Hub, cfg config.MCPHTTPConfig, caller, tool string) error {
	if caller != mcpDefaultIdentity {
		if peer, _ := h.reg.ResolvePeer(caller, nil); peer != nil {
			return nil
		}
	}
	if cfg.AllowDangerousTools {
		return nil
	}
	return fmt.Errorf("%s is disabled for anonymous HTTP MCP; enable daemon.mcp_http.allow_dangerous_tools or use a registered peer identity", tool)
}

// mcpKillCircle keeps destructive MCP control inside an ordinary caller's
// circle. Anonymous HTTP MCP remains the explicit CLI/admin surface, while
// bypass-capable roles may target another circle.
func (h *Hub) mcpKillCircle(caller, requested string) (*string, error) {
	if caller == mcpDefaultIdentity {
		return strPtr(requested), nil
	}
	peer, err := h.reg.ResolvePeer(caller, nil)
	if err != nil || peer == nil {
		return nil, fmt.Errorf("stop caller is not registered")
	}
	if peer.Role.BypassesCircles() {
		return strPtr(requested), nil
	}
	if requested != "" && requested != peer.Circle {
		return nil, fmt.Errorf("stop agents may only target their own circle (%s)", peer.Circle)
	}
	return &peer.Circle, nil
}

// mcpSpawnPlacement keeps agent spawns in the caller's circle and, when
// available, carries its pane so window-boundary placement stays server-derived.
// Direct /spawn callers (the CLI) intentionally bypass this MCP-specific policy.
func (h *Hub) mcpSpawnPlacement(caller, requested string) (circle, sourcePane string, err error) {
	if caller == mcpDefaultIdentity {
		if requested == "" {
			return "", "", fmt.Errorf("spawn requires circle for anonymous HTTP MCP")
		}
		return requested, "", nil
	}
	peer, err := h.reg.ResolvePeer(caller, nil)
	if err != nil || peer == nil {
		return "", "", fmt.Errorf("spawn caller is not registered")
	}
	if !peer.Role.BypassesCircles() && requested != "" && requested != peer.Circle {
		return "", "", fmt.Errorf("spawn agents may only spawn in their own circle (%s)", peer.Circle)
	}
	circle = firstNonempty(requested, peer.Circle)
	if circle == peer.Circle {
		sourcePane = derefString(peer.PaneID)
	}
	return circle, sourcePane, nil
}

type mcpReadMessageArgs struct {
	MessageID string `json:"message_id"`
	Peek      bool   `json:"peek,omitempty" jsonschema:"Return the message without marking it read"`
}

type mcpDescriptionArgs struct {
	Description string `json:"description"`
}
type mcpSpawnArgs struct {
	Path    string `json:"path"`
	Backend string `json:"backend,omitempty"`
	Profile string `json:"profile,omitempty"`
	Command string `json:"command,omitempty"`
	Circle  string `json:"circle,omitempty"`
	Message string `json:"message,omitempty"`
	// Container places the agent per spawn (#1557).
	Container string `json:"container,omitempty" jsonschema:"Where the agent's place opens: tmux or rex. Leave it out for the daemon's default (rex when you sit in a rex block)."`
	// SessionID adopts an existing conversation (antigravity only, #1197).
	// A plain string, so the published schema is a non-null string: the
	// SDK refuses a null before the handler, and the handler tells a key
	// given empty from one left out by the raw arguments (#1460).
	SessionID string `json:"session_id,omitempty" jsonschema:"Adopt this existing conversation by id instead of starting a new one: antigravity only, and path must be the conversation's directory. Leave it out to start a new conversation."`
}

type mcpKillArgs struct {
	PeerIdentifier string `json:"peer_identifier"`
	Circle         string `json:"circle,omitempty"`
}

func registerMCPParityTools(srv *mcp.Server, h *Hub, cfg config.MCPHTTPConfig) {
	describe := func(ctx context.Context, caller string, a mcpDescriptionArgs) (string, error) {
		found, err := h.reg.UpdateDescription(ctx, caller, a.Description, nil)
		if err == nil && !found {
			err = fmt.Errorf("peer not found: %s", caller)
		}
		return "description updated: " + a.Description, err
	}
	addMCPTool(srv, "describe", "Set the one line saying what you are working on, shown to the human and your peers.", describe)

	spawn := func(ctx context.Context, caller string, raw json.RawMessage, a mcpSpawnArgs) (string, error) {
		if err := requireMCPAdmin(h, cfg, caller, "spawn"); err != nil {
			return "", err
		}
		if err := required("path", a.Path); err != nil {
			return "", err
		}
		circle, sourcePane, err := h.mcpSpawnPlacement(caller, a.Circle)
		if err != nil {
			return "", err
		}
		var backend *proto.AgentType
		if a.Backend != "" {
			value := proto.AgentType(a.Backend)
			backend = &value
		}
		var session *string
		if keys := map[string]json.RawMessage{}; json.Unmarshal(raw, &keys) == nil && keys["session_id"] != nil {
			session = &a.SessionID // given, even empty: refused, never a fresh spawn
		}
		result, err := h.spawnPeer(ctx, SpawnRequest{Path: a.Path, Backend: backend, Profile: strPtr(a.Profile), Command: strPtr(a.Command), Circle: circle, Message: strPtr(a.Message), SourcePane: sourcePane, FromPeer: caller, SessionID: session, Container: a.Container})
		if err != nil {
			return "", err
		}
		out := fmt.Sprintf("Spawned %s (tmux: %s) peer_id=%s registration_state=%s", result.DisplayName, result.TmuxSession, derefString(result.PeerID), result.RegistrationState)
		if result.SeedState != "" {
			out += " opening_message=" + result.SeedState
		}
		for _, w := range result.Warnings {
			out += "\nwarning: " + w
		}
		return out, nil
	}
	addMCPToolRaw(srv, "spawn", "Start a new coding agent at path (backend claude-code, codex, opencode or pi in a tmux pane; antigravity as a daemon child, which may adopt an existing conversation by session_id), optionally with an opening message.", spawn)

	stop := func(ctx context.Context, caller string, a mcpKillArgs) (string, error) {
		if err := requireMCPAdmin(h, cfg, caller, "stop"); err != nil {
			return "", err
		}
		if err := required("peer_identifier", a.PeerIdentifier); err != nil {
			return "", err
		}
		circle, err := h.mcpKillCircle(caller, a.Circle)
		if err != nil {
			return "", err
		}
		result, err := h.killPeer(ctx, KillPeerRequest{PeerIdentifier: a.PeerIdentifier, Circle: circle, FromPeer: &caller})
		return jsonResult(result), err
	}
	addMCPTool(srv, "stop", "Stop an agent: deregister it and close its pane, only with proof the pane is its own.", stop)

	// the caller dies at the exit stage

}

func required(name, value string) error {
	if value == "" {
		return fmt.Errorf("%s is required", name)
	}
	return nil
}

func defaultInt(value, fallback int) int {
	if value > 0 {
		return value
	}
	return fallback
}

func firstNonempty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
