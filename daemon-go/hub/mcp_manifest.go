package hub

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/repowire/repowire/daemon-go/config"
)

// ManifestTool is one agent tool as tools/list serves it.
type ManifestTool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	InputSchema any    `json:"input_schema"`
}

// AgentToolManifest lists the agent tools in-process, through the same server
// /mcp serves, so a client that cannot speak MCP itself (the OpenCode and Pi
// plugins) can be given the exact tool surface to proxy at setup time.
func AgentToolManifest(ctx context.Context) ([]ManifestTool, error) {
	srv := (&Hub{}).newMCPServer(config.MCPHTTPConfig{}, nil)
	serverSide, clientSide := mcp.NewInMemoryTransports()
	session, err := srv.Connect(ctx, serverSide, nil)
	if err != nil {
		return nil, err
	}
	defer session.Close()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "repowire-manifest", Version: "0.1"}, nil).Connect(ctx, clientSide, nil)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	listed, err := client.ListTools(ctx, nil)
	if err != nil {
		return nil, err
	}
	tools := make([]ManifestTool, 0, len(listed.Tools))
	for _, t := range listed.Tools {
		var schema any
		if raw, err := json.Marshal(t.InputSchema); err == nil {
			_ = json.Unmarshal(raw, &schema)
		}
		tools = append(tools, ManifestTool{Name: t.Name, Description: t.Description, InputSchema: schema})
	}
	return tools, nil
}
