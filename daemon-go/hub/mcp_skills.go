package hub

import (
	"context"
	"log"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/repowire/repowire/daemon-go/skills"
)

// The MCP Skills extension (io.modelcontextprotocol/skills, SEP-2640):
// `repowire mcp` serves the embedded skills (daemon-go/skills) as
// skills/list, skills/get, and their files as skill:// resources, so a client
// that speaks the extension loads them without a plugin.

// skillsTTLMs is how long a client may cache the skills it was served. They
// change only with the binary.
const skillsTTLMs = 300_000

type skillsListParams struct {
	mcp.ParamsBase
	Cursor string `json:"cursor,omitempty"`
}

type skillsListResult struct {
	mcp.ResultBase
	mcp.Cacheable
	ResultType string         `json:"resultType"`
	Skills     []skills.Skill `json:"skills"`
}

type skillsGetParams struct {
	mcp.ParamsBase
	URI string `json:"uri"`
}

type skillsGetResult struct {
	mcp.ResultBase
	mcp.Cacheable
	ResultType string       `json:"resultType"`
	Skill      skills.Skill `json:"skill"`
}

func skillsCacheable() mcp.Cacheable {
	return mcp.Cacheable{TTLMs: skillsTTLMs, CacheScope: "public"}
}

// mcpServerOptions declares the skills extension beside the capabilities the
// server always had. tools.listChanged stays: the stale-tool answer sends
// tools/list_changed inline (mcp_stale.go), and a client that was not told
// listChanged may skip its re-list handler. Resources never change, so
// resources do not advertise it (the relay advertises it for neither, as it
// sends no list_changed; #1548).
func mcpServerOptions() *mcp.ServerOptions {
	caps := &mcp.ServerCapabilities{
		Logging:   &mcp.LoggingCapabilities{},
		Tools:     &mcp.ToolCapabilities{ListChanged: true},
		Resources: &mcp.ResourceCapabilities{},
	}
	caps.AddExtension(skills.Extension, nil)
	return &mcp.ServerOptions{Capabilities: caps}
}

// registerMCPSkills serves the catalog: one page of skills/list, skills/get
// by a SKILL.md URI (-32602 for any other), and every file by resources/read.
func registerMCPSkills(srv *mcp.Server) error {
	catalog, err := skills.Load()
	if err != nil {
		return err
	}
	for _, f := range catalog.Files {
		f := f
		srv.AddResource(&mcp.Resource{URI: f.URI, Name: f.Name, Description: f.Description, MIMEType: f.MIMEType, Size: int64(len(f.Data))},
			func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
				return &mcp.ReadResourceResult{Cacheable: skillsCacheable(), Contents: []*mcp.ResourceContents{skillContents(f)}}, nil
			})
	}
	if err := mcp.AddReceivingCustomMethod(srv, "skills/list", func(_ context.Context, _ *mcp.ServerSession, p *skillsListParams) (*skillsListResult, error) {
		if p != nil && p.Cursor != "" { // one page: no cursor was ever issued
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "invalid cursor"}
		}
		return &skillsListResult{Cacheable: skillsCacheable(), ResultType: "complete", Skills: catalog.Skills}, nil
	}); err != nil {
		return err
	}
	return mcp.AddReceivingCustomMethod(srv, "skills/get", func(_ context.Context, _ *mcp.ServerSession, p *skillsGetParams) (*skillsGetResult, error) {
		if p == nil { // a request with no params names no skill
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "skills/get needs a uri"}
		}
		skill, ok := catalog.Skill(p.URI)
		if !ok {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "unknown skill: " + p.URI}
		}
		return &skillsGetResult{Cacheable: skillsCacheable(), ResultType: "complete", Skill: skill}, nil
	})
}

// skillContents is a file's resources/read content: text as it is, a binary
// file as a blob (base64 on the wire), so the bytes a client decodes are the
// bytes its manifest digest covers.
func skillContents(f skills.File) *mcp.ResourceContents {
	if f.Binary {
		return &mcp.ResourceContents{URI: f.URI, MIMEType: f.MIMEType, Blob: f.Data}
	}
	return &mcp.ResourceContents{URI: f.URI, MIMEType: f.MIMEType, Text: string(f.Data)}
}

// serveMCPSkills logs, rather than fails, a catalog that cannot be served:
// the tools still work, and the embedded catalog is checked by its tests.
func serveMCPSkills(srv *mcp.Server) {
	if err := registerMCPSkills(srv); err != nil {
		log.Printf("mcp: skills not served: %v", err)
	}
}
