package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/repowire/repowire/daemon-go/config"
)

// The manifest setup bakes into the OpenCode and Pi plugins is what /mcp
// serves: the same names, descriptions and input schemas, in the same order.
func TestAgentToolManifestIsWhatMCPServes(t *testing.T) {
	h, _ := newMCPTestHub(t, config.MCPHTTPConfig{Enabled: true, RequireAuth: false, AllowUnauthenticatedLocalhost: true})
	mux := http.NewServeMux()
	h.Routes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	_, envelope := mcpRPC(t, srv.URL+"/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}, nil)
	var served struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			InputSchema any    `json:"inputSchema"`
		} `json:"tools"`
	}
	decodeResult(t, envelope, &served)

	manifest, err := AgentToolManifest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest) != len(served.Tools) || len(manifest) != 10 {
		t.Fatalf("manifest has %d tools, /mcp serves %d, want the ten", len(manifest), len(served.Tools))
	}
	for i, tool := range manifest {
		got := served.Tools[i]
		if tool.Name != got.Name || tool.Description != got.Description {
			t.Errorf("tool %d: manifest %q, /mcp serves %q", i, tool.Name, got.Name)
		}
		a, _ := json.Marshal(tool.InputSchema)
		b, _ := json.Marshal(got.InputSchema)
		var x, y any
		_ = json.Unmarshal(a, &x)
		_ = json.Unmarshal(b, &y)
		if !reflect.DeepEqual(x, y) {
			t.Errorf("%s: manifest schema %s, /mcp serves %s", tool.Name, a, b)
		}
	}
}
