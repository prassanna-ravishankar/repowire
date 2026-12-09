package mcpalias

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A legacy name is gone from tools/list, still answers, and its result ends
// with its own line in a block of its own; a current name is untouched.
func TestHide(t *testing.T) {
	ctx := context.Background()
	srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	srv.AddReceivingMiddleware(Hide(map[string]string{"old": "old is now new."}))
	answer := func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"ok":true}`}}}, nil, nil
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "new"}, answer)
	mcp.AddTool(srv, &mcp.Tool{Name: "old"}, answer)
	serverSide, clientSide := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, serverSide, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "1"}, nil).Connect(ctx, clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Tools) != 1 || listed.Tools[0].Name != "new" {
		t.Fatalf("tools/list = %v", listed.Tools)
	}
	texts := func(name string) []string {
		t.Helper()
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name})
		if err != nil || res.IsError {
			t.Fatalf("%s: %v %v", name, err, res)
		}
		var out []string
		for _, c := range res.Content {
			out = append(out, c.(*mcp.TextContent).Text)
		}
		return out
	}
	if got := texts("old"); len(got) != 2 || got[0] != `{"ok":true}` || got[1] != "old is now new." {
		t.Fatalf("old = %q", got)
	}
	if got := texts("new"); len(got) != 1 {
		t.Fatalf("new = %q", got)
	}
}
