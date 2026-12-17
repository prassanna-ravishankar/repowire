package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/mcpstdio"
	"github.com/repowire/repowire/daemon-go/skills"
)

// modernCall is a 2026-07-28 request: the protocol version, client info and
// capabilities in _meta.
func modernCall(method string, params map[string]any) map[string]any {
	if params == nil {
		params = map[string]any{}
	}
	params["_meta"] = map[string]any{
		mcp.MetaKeyProtocolVersion:    "2026-07-28",
		mcp.MetaKeyClientInfo:         map[string]any{"name": "test", "version": "1"},
		mcp.MetaKeyClientCapabilities: map[string]any{},
	}
	return map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params}
}

// proxied posts body as `repowire mcp` forwards a stdio line: with the
// transport headers the proxy derives from it, and its JSON-RPC answer
// decoded whatever the HTTP status (a 2026-07-28 error comes with a 400).
func proxied(t *testing.T, url string, body map[string]any) (int, map[string]json.RawMessage) {
	t.Helper()
	line, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(line))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range mcpstdio.HTTPHeaders(line) {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var env map[string]json.RawMessage
	_ = json.NewDecoder(resp.Body).Decode(&env)
	return resp.StatusCode, env
}

// /mcp serves the embedded skills through the Skills extension: discover
// declares it, skills/list is the catalog, skills/get takes a SKILL.md URI and
// refuses any other with -32602, and resources/read serves each file.
func TestMCPServesTheSkillsCatalog(t *testing.T) {
	h, _ := newMCPTestHub(t, config.MCPHTTPConfig{Enabled: true, AllowUnauthenticatedLocalhost: true})
	mux := http.NewServeMux()
	h.Routes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	url := srv.URL + "/mcp"
	catalog, err := skills.Load()
	if err != nil {
		t.Fatal(err)
	}

	status, env := proxied(t, url, modernCall("server/discover", nil))
	if status != http.StatusOK || env == nil {
		t.Fatalf("server/discover = %d %v", status, env)
	}
	var discover struct {
		SupportedVersions []string `json:"supportedVersions"`
		Capabilities      struct {
			Resources  json.RawMessage           `json:"resources"`
			Tools      json.RawMessage           `json:"tools"`
			Extensions map[string]map[string]any `json:"extensions"`
		} `json:"capabilities"`
	}
	decodeResult(t, env, &discover)
	if _, ok := discover.Capabilities.Extensions[skills.Extension]; !ok || discover.Capabilities.Resources == nil || discover.Capabilities.Tools == nil {
		t.Fatalf("discover capabilities = %+v", discover.Capabilities)
	}
	// tools/list_changed is sent (inline, on a stale-tool answer); resources
	// never change (#1548).
	if got, want := string(discover.Capabilities.Tools), `{"listChanged":true}`; got != want {
		t.Errorf("discover tools = %s, want %s", got, want)
	}
	if got, want := string(discover.Capabilities.Resources), `{}`; got != want {
		t.Errorf("discover resources = %s, want %s", got, want)
	}

	status, env = proxied(t, url, modernCall("skills/list", nil))
	if status != http.StatusOK || env == nil {
		t.Fatalf("skills/list = %d %v", status, env)
	}
	var list struct {
		ResultType string         `json:"resultType"`
		TTLMs      int            `json:"ttlMs"`
		CacheScope string         `json:"cacheScope"`
		NextCursor *string        `json:"nextCursor"`
		Skills     []skills.Skill `json:"skills"`
	}
	decodeResult(t, env, &list)
	if list.ResultType != "complete" || list.TTLMs != skillsTTLMs || list.CacheScope != "public" || list.NextCursor != nil || len(list.Skills) != len(catalog.Skills) {
		t.Fatalf("skills/list = %+v", list)
	}
	for i, s := range list.Skills {
		want := catalog.Skills[i]
		if s.URI != want.URI || s.Frontmatter["name"] != want.Frontmatter["name"] || s.Frontmatter["description"] != want.Frontmatter["description"] || len(s.Resources) != len(want.Resources) || s.Resources[0] != want.Resources[0] {
			t.Errorf("skills/list[%d] = %+v, want %+v", i, s, want)
		}
	}

	// One page: a cursor was never issued, so any cursor is invalid.
	if _, env := proxied(t, url, modernCall("skills/list", map[string]any{"cursor": "x"})); env == nil || !bytes.Contains(env["error"], []byte("-32602")) {
		t.Fatalf("skills/list with a cursor = %v, want -32602", env)
	}

	status, env = proxied(t, url, modernCall("skills/get", map[string]any{"uri": "skill://delegate/SKILL.md"}))
	var got struct {
		ResultType string       `json:"resultType"`
		TTLMs      int          `json:"ttlMs"`
		Skill      skills.Skill `json:"skill"`
	}
	if status != http.StatusOK || env == nil {
		t.Fatalf("skills/get = %d %v", status, env)
	}
	decodeResult(t, env, &got)
	if got.ResultType != "complete" || got.TTLMs != skillsTTLMs || got.Skill.URI != "skill://delegate/SKILL.md" {
		t.Fatalf("skills/get = %+v", got)
	}
	for _, bad := range []string{"skill://nope/SKILL.md", "skill://delegate/other.md", ""} {
		status, env = proxied(t, url, modernCall("skills/get", map[string]any{"uri": bad}))
		var rpcErr struct {
			Code int `json:"code"`
		}
		if env == nil || json.Unmarshal(env["error"], &rpcErr) != nil || rpcErr.Code != -32602 {
			t.Errorf("skills/get %q = %d %s, want -32602", bad, status, env["error"])
		}
	}

	status, env = proxied(t, url, modernCall("resources/read", map[string]any{"uri": "skill://delegate/SKILL.md"}))
	if status != http.StatusOK || env == nil {
		t.Fatalf("resources/read = %d %v", status, env)
	}
	var read struct {
		Contents []struct {
			URI, MIMEType, Text string
		} `json:"contents"`
	}
	decodeResult(t, env, &read)
	want := catalog.Files["skill://delegate/SKILL.md"]
	if len(read.Contents) != 1 || read.Contents[0].URI != want.URI || read.Contents[0].MIMEType != "text/markdown" || read.Contents[0].Text != string(want.Data) {
		t.Fatalf("resources/read = %+v", read.Contents)
	}
}

// A request with no params is answered, not crashed on: skills/list is the
// one page, skills/get names no skill (-32602).
func TestSkillsRequestsWithoutParamsAreAnswered(t *testing.T) {
	h, _ := newMCPTestHub(t, config.MCPHTTPConfig{Enabled: true, AllowUnauthenticatedLocalhost: true})
	mux := http.NewServeMux()
	h.Routes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	for _, params := range []any{nil, "omit"} {
		for method, want := range map[string]string{"skills/list": `"skills"`, "skills/get": "-32602"} {
			body := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method}
			if params != "omit" {
				body["params"] = params
			}
			raw, _ := json.Marshal(body)
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/mcp", bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			var env map[string]json.RawMessage
			_ = json.NewDecoder(resp.Body).Decode(&env)
			resp.Body.Close()
			if got := string(env["result"]) + string(env["error"]); !strings.Contains(got, want) {
				t.Errorf("%s with params %v = %d %v, want %s", method, params, resp.StatusCode, env, want)
			}
		}
	}
}

// A 2025 client's initialize still works and sees the extension too.
func TestMCPInitializeDeclaresTheSkillsExtension(t *testing.T) {
	h, _ := newMCPTestHub(t, config.MCPHTTPConfig{Enabled: true, AllowUnauthenticatedLocalhost: true})
	mux := http.NewServeMux()
	h.Routes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	status, env := mcpRPC(t, srv.URL+"/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}}, nil)
	var init struct {
		Capabilities struct {
			Logging    json.RawMessage           `json:"logging"`
			Extensions map[string]map[string]any `json:"extensions"`
		} `json:"capabilities"`
	}
	if status != http.StatusOK || env == nil {
		t.Fatalf("initialize = %d %v", status, env)
	}
	decodeResult(t, env, &init)
	if _, ok := init.Capabilities.Extensions[skills.Extension]; !ok || init.Capabilities.Logging == nil {
		t.Fatalf("initialize capabilities = %+v", init.Capabilities)
	}
}

// A binary skill file is read back byte for byte: as a blob, whose decoded
// bytes are what its digest covers.
func TestABinarySkillFileIsReadAsItsBytes(t *testing.T) {
	data := []byte{0x89, 'P', 'N', 'G', 0xff, 0x00, 0xfe}
	raw, err := json.Marshal(skillContents(skills.File{URI: "skill://x/a.png", MIMEType: "image/png", Data: data, Binary: true}))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Text string `json:"text"`
		Blob []byte `json:"blob"`
	}
	if err := json.Unmarshal(raw, &got); err != nil || got.Text != "" || !bytes.Equal(got.Blob, data) {
		t.Fatalf("binary content = %s", raw)
	}
	raw, _ = json.Marshal(skillContents(skills.File{URI: "skill://x/SKILL.md", MIMEType: "text/markdown", Data: []byte("hi")}))
	if err := json.Unmarshal(raw, &got); err != nil || got.Text != "hi" {
		t.Fatalf("text content = %s", raw)
	}
}

// subscriptions/listen is refused at once, as the relay refuses it: no
// stream is opened, with or without the version and its headers.
func TestSubscriptionsAreRefusedWithoutAStream(t *testing.T) {
	h, _ := newMCPTestHub(t, config.MCPHTTPConfig{Enabled: true, AllowUnauthenticatedLocalhost: true})
	mux := http.NewServeMux()
	h.Routes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	modern, _ := json.Marshal(modernCall("subscriptions/listen", map[string]any{"notifications": map[string]any{"toolsListChanged": true}}))
	legacy := []byte(`{"jsonrpc":"2.0","id":1,"method":"subscriptions/listen","params":{"notifications":{"resourcesListChanged":true}}}`)
	for name, line := range map[string][]byte{"modern": modern, "without a version": legacy} {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/mcp", bytes.NewReader(line))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		for k, v := range mcpstdio.HTTPHeaders(line) {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		cancel()
		if err != nil {
			t.Fatalf("%s: the answer stayed open: %v %q", name, err, body)
		}
		if !strings.Contains(string(body), "-32601") || strings.Contains(string(body), "acknowledged") {
			t.Fatalf("%s: answer = %q, want -32601 and no acknowledgment", name, body)
		}
	}
}
