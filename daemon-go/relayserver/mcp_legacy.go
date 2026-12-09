package relayserver

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The arguments of the legacy names (relayLegacyTools), unchanged.
type legacyMachineArgs struct {
	DaemonID string `json:"daemon_id" jsonschema:"Exact machine ID returned by list_machines"`
}
type legacyAgentListArgs struct {
	DaemonID string `json:"daemon_id" jsonschema:"Exact machine ID returned by list_machines"`
	Circle   string `json:"circle,omitempty" jsonschema:"Optional circle filter"`
}
type legacyMessageArgs struct {
	DaemonID string `json:"daemon_id" jsonschema:"Exact machine ID returned by list_machines"`
	PeerID   string `json:"peer_id" jsonschema:"Exact peer_id returned by list_agents; never a display name"`
	Message  string `json:"message" jsonschema:"Self-contained message or task, including relevant context"`
}
type legacyReplyArgs struct {
	DaemonID    string `json:"daemon_id" jsonschema:"Machine ID returned with the request"`
	RequestID   string `json:"request_id" jsonschema:"Request ID returned by ask_agent"`
	WaitSeconds int    `json:"wait_seconds,omitempty" jsonschema:"Wait 0 to 20 seconds; default 0 returns immediately. A pending result does not cancel work."`
}

// registerRelayLegacyMCP serves the names in relayLegacyTools with their
// old arguments and results, over the same work as the new tools. The
// release after next deletes this file.
func (s *Server) registerRelayLegacyMCP(srv *mcp.Server) {
	mcp.AddTool(srv, relayTool("list_machines", "Legacy name of machines.", true), func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		g, err := relayGrant(ctx, false)
		if err != nil {
			return nil, nil, err
		}
		return toolResult(s.mcpMachines(g))
	})
	mcp.AddTool(srv, relayTool("list_agents", "Legacy name of peers.", true), func(ctx context.Context, _ *mcp.CallToolRequest, a legacyAgentListArgs) (*mcp.CallToolResult, any, error) {
		g, conn, err := s.mcpCall(ctx, false, a.DaemonID)
		if err != nil {
			return nil, nil, err
		}
		rows, err := s.mcpPeers(ctx, g, conn, a.Circle)
		if err != nil {
			return nil, nil, err
		}
		return toolResult(map[string]any{"daemon_id": conn.daemonID, "agents": rows})
	})
	mcp.AddTool(srv, relayTool("ask_agent", "Legacy name of send with expect_reply=true.", false), func(ctx context.Context, _ *mcp.CallToolRequest, a legacyMessageArgs) (*mcp.CallToolResult, any, error) {
		g, conn, err := s.mcpCall(ctx, true, a.DaemonID)
		if err != nil {
			return nil, nil, err
		}
		id, err := s.mcpAsk(ctx, g, conn, a.PeerID, a.Message)
		if err != nil {
			return nil, nil, err
		}
		return toolResult(map[string]any{"daemon_id": conn.daemonID, "peer_id": a.PeerID, "request_id": id, "status": "pending"})
	})
	mcp.AddTool(srv, relayTool("send_message", "Legacy name of send.", false), func(ctx context.Context, _ *mcp.CallToolRequest, a legacyMessageArgs) (*mcp.CallToolResult, any, error) {
		g, conn, err := s.mcpCall(ctx, true, a.DaemonID)
		if err != nil {
			return nil, nil, err
		}
		out, err := s.mcpNotify(ctx, g, conn, a.PeerID, a.Message)
		if err != nil {
			return nil, nil, err
		}
		out["daemon_id"], out["peer_id"] = conn.daemonID, a.PeerID
		return toolResult(out)
	})
	mcp.AddTool(srv, relayTool("get_reply", "Legacy name of wait.", true), func(ctx context.Context, _ *mcp.CallToolRequest, a legacyReplyArgs) (*mcp.CallToolResult, any, error) {
		g, conn, err := s.mcpCall(ctx, false, a.DaemonID)
		if err != nil {
			return nil, nil, err
		}
		data, err := s.mcpWait(ctx, g, conn, a.RequestID, a.WaitSeconds)
		if err != nil {
			return nil, nil, err
		}
		data["daemon_id"], data["request_id"] = conn.daemonID, a.RequestID
		return toolResult(data)
	})
	mcp.AddTool(srv, relayTool("list_requests", "Legacy name of inbox.", true), func(ctx context.Context, _ *mcp.CallToolRequest, a legacyMachineArgs) (*mcp.CallToolResult, any, error) {
		g, conn, err := s.mcpCall(ctx, false, a.DaemonID)
		if err != nil {
			return nil, nil, err
		}
		rows, err := s.mcpOpenThreads(ctx, g, conn)
		if err != nil {
			return nil, nil, err
		}
		requests := make([]map[string]any, len(rows))
		for i, r := range rows {
			requests[i] = map[string]any{"request_id": r["id"], "to_agent": r["to"], "message": r["message"], "created_at": r["created_at"]}
		}
		return toolResult(map[string]any{"daemon_id": conn.daemonID, "requests": requests})
	})
}
