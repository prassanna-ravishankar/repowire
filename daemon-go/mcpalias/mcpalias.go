// Package mcpalias keeps a renamed MCP tool's old name working for a
// release. A legacy name is never listed by tools/list (the list is what
// costs an agent context), is still callable, and each of its results ends
// with a line saying what to use instead. The daemon's /mcp and the relay's
// /mcp each keep their own table and install it with Hide.
package mcpalias

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Hide is the middleware for a table of legacy tool names, each mapped to
// the line its results end with.
func Hide(legacy map[string]string) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			res, err := next(ctx, method, req)
			if err != nil {
				return res, err
			}
			switch r := res.(type) {
			case *mcp.ListToolsResult:
				tools := r.Tools[:0:0]
				for _, t := range r.Tools {
					if _, old := legacy[t.Name]; !old {
						tools = append(tools, t)
					}
				}
				r.Tools = tools
			case *mcp.CallToolResult:
				call, _ := req.(*mcp.CallToolRequest)
				if call == nil || call.Params == nil {
					break
				}
				if line, old := legacy[call.Params.Name]; old {
					// Its own text block, so a result that is JSON still parses.
					r.Content = append(r.Content, &mcp.TextContent{Text: line})
				}
			}
			return res, err
		}
	}
}
