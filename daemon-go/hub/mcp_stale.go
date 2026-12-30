package hub

// mcp_stale.go repairs an agent's stale tool list on its first stale call.
//
// A runtime lists its MCP tools once, when it starts the `repowire mcp` stdio
// proxy. The proxy outlives any daemon restart (each call is a stateless
// HTTP POST), so a daemon switch is never an MCP reconnect and the runtime
// keeps calling the tools it listed. A call to a tool this daemon does not
// serve is therefore the signal that the caller's list is stale. The answer
// names what replaced the tool and, for a request from the stdio proxy, is
// followed by notifications/tools/list_changed: the proxy writes the body's
// lines to the runtime as they are, so the runtime gets both messages.
// Claude Code re-lists on that notification; Codex does not, and nothing
// reaches a loaded Codex thread's list (it re-lists only when resumed after
// every client left it), so its text says to restart and, meanwhile, to use
// the repowire CLI from its shell. Each answer is logged and counted by
// runtime (/health mcp_tools.stale_calls, doctor).

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/repowire/repowire/daemon-go/mcpstdio"
	"github.com/repowire/repowire/daemon-go/state"
)

// removedTool says what replaced a tool the agent surface no longer serves:
// a tool to call (with how, in args), a command to run, or nothing.
type removedTool struct {
	tool, args, cli string
}

// removedTools are the names cut from the agent surface (#1016, #1113).
var removedTools = map[string]removedTool{
	"notify_peer":         {tool: "send"},
	"broadcast":           {tool: "send", args: ` with to="*"`},
	"ask":                 {tool: "send", args: " with expect_reply=true"},
	"ask_many":            {tool: "send", args: " to several peers with expect_reply=true"},
	"ask_many_result":     {tool: "wait"},
	"wait_on_ack":         {tool: "wait"},
	"ack":                 {tool: "reply"},
	"answer":              {tool: "reply", args: " with option_id"},
	"decline":             {tool: "reply", args: " with the reason"},
	"delegate":            {tool: "forward"},
	"list_messages":       {tool: "inbox"},
	"read_message":        {tool: "read"},
	"list_peers":          {tool: "peers"},
	"whoami":              {tool: "peers", args: " (its first line is you)"},
	"list_machines":       {tool: "peers", args: " (remote agents are name@machine)"},
	"orchestrator_status": {tool: "peers", args: " (the orchestrator is the row with role orchestrator)"},
	"spawn_peer":          {tool: "spawn"},
	"kill_peer":           {tool: "stop"},
	"set_description":     {tool: "describe"},

	"restart_peer":         {cli: "repowire peers restart"},
	"set_message_delivery": {cli: "repowire peers delivery"},
	"schedule_create":      {cli: "repowire advanced schedule"},
	"schedule_cron":        {cli: "repowire advanced schedule"},
	"schedule_self":        {cli: "repowire advanced schedule"},
	"schedule_list":        {cli: "repowire advanced schedule"},
	"schedule_delete":      {cli: "repowire advanced schedule"},
	"job_create":           {cli: "repowire advanced jobs"},
	"job_list":             {cli: "repowire advanced jobs"},
	"job_runs":             {cli: "repowire advanced jobs"},
	"job_status":           {cli: "repowire advanced jobs"},
	"job_show":             {cli: "repowire advanced jobs"},
	"job_update":           {cli: "repowire advanced jobs"},
	"job_result":           {cli: "repowire advanced jobs"},
	"job_cancel":           {cli: "repowire advanced jobs"},
	"share_session":        {cli: "repowire advanced share"},
	"revoke_share":         {cli: "repowire advanced share"},
	"wire_query":           {cli: "repowire advanced wire ls"},
	"wire_show":            {cli: "repowire advanced wire show"},
	"set_wire_visibility":  {cli: "repowire advanced wire visibility"},
	"cancel_ask":           {cli: "repowire advanced wire cancel"},
	"nudge":                {cli: "repowire advanced wire nudge"},
	"reassign":             {cli: "repowire advanced wire reassign"},
	"review_queue":         {},
	"mark_reviewed":        {},
}

const (
	refreshingList = "your tool list is being refreshed"
	restartSession = "restart this session to load the new tools"
	// codexMeanwhile keeps a stale Codex session on the mesh until its
	// restart: the CLI in its shell acts as its thread's peer.
	codexMeanwhile = " Until then you still have the mesh through the repowire CLI in your shell, which acts as you: `repowire peers`, `repowire send TO MESSAGE`, `repowire inbox`, `repowire reply MESSAGE_ID MESSAGE`."
)

// The runtimes a stale call is told apart by, from its _meta.
const (
	staleClaude = "claude-code"
	staleCodex  = "codex"
	staleOther  = "other"
)

// staleRuntime is the runtime that made a tools/call: Claude Code sends
// claudecode/ metadata, Codex its threadId.
func staleRuntime(meta map[string]any) string {
	runtime := staleOther
	for key := range meta {
		switch {
		case strings.HasPrefix(key, "claudecode/"):
			return staleClaude
		case key == "threadId":
			runtime = staleCodex
		}
	}
	return runtime
}

// staleCalls counts the stale calls answered since the daemon started, by
// runtime.
type staleCalls struct {
	mu sync.Mutex
	n  map[string]int
}

func (s *staleCalls) add(runtime string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.n == nil {
		s.n = map[string]int{}
	}
	s.n[runtime]++
}

func (s *staleCalls) counts() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.n) == 0 {
		return nil
	}
	out := make(map[string]int, len(s.n))
	for k, v := range s.n {
		out[k] = v
	}
	return out
}

// staleToolText is what a call to a tool this daemon does not serve reads.
// refreshing says the runtime was sent list_changed and re-lists on it.
func staleToolText(name string, refreshing bool) string {
	gone, known := removedTools[name]
	switch {
	case !known && refreshing:
		return fmt.Sprintf("Unknown tool %q: %s; call a tool from the new list.", name, refreshingList)
	case !known:
		return fmt.Sprintf("Unknown tool %q: this session's tool list is older than the daemon's; %s.", name, restartSession)
	case gone.tool != "" && refreshing:
		return fmt.Sprintf("%s was renamed to %s; %s, call %s%s.", name, gone.tool, refreshingList, gone.tool, gone.args)
	case gone.tool != "":
		return fmt.Sprintf("%s was renamed to %s; %s, then call %s%s.", name, gone.tool, restartSession, gone.tool, gone.args)
	}
	what := name + " was removed from the agent tools, with no replacement."
	if gone.cli != "" {
		what = fmt.Sprintf("%s was removed from the agent tools; run `%s` in a shell instead.", name, gone.cli)
	}
	if refreshing {
		return what + " Your tool list is being refreshed."
	}
	return what + " Restart this session to load the new tools."
}

// mcpToolsHealth is /health's mcp_tools: the tool set this daemon lists,
// since when, and the stale calls it answered since it started.
type mcpToolsHealth struct {
	state.MCPToolSet
	StaleCalls map[string]int `json:"stale_calls,omitempty"`
}

// toolListChanged is the notification a stale caller's runtime re-lists on.
var toolListChanged = []byte(`{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}`)

// fromStdioProxy says a request came from the `repowire mcp` stdio proxy,
// which writes a response body's lines to the runtime one message each. The
// proxy says so (mcpstdio.ProxyHeader); it also adds MCP-Protocol-Version for
// a 2026-07-28 client, so that header alone tells nothing. A proxy from an
// earlier release, still running in a session, sends neither header nor a
// User-Agent of its own.
func fromStdioProxy(r *http.Request) bool {
	if r.Header.Get(mcpstdio.ProxyHeader) != "" {
		return true
	}
	return strings.HasPrefix(r.Header.Get("User-Agent"), "Go-http-client/") && r.Header.Get("Mcp-Protocol-Version") == ""
}

// answerStaleToolCall answers a tools/call to a tool this daemon does not
// serve, before identity or the SDK: a stale list is the runtime's, whoever
// the caller is. It reports whether it answered; any other request is left
// to the SDK with its body intact.
func (h *Hub) answerStaleToolCall(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost || r.Body == nil {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxJSONBody+1))
	r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))
	if err != nil {
		return false
	}
	var call struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name string         `json:"name"`
			Meta map[string]any `json:"_meta"`
		} `json:"params"`
	}
	// No recorded tool set (its listing failed) answers nothing here.
	if len(h.mcp.tools) == 0 || json.Unmarshal(body, &call) != nil || call.Method != "tools/call" || len(call.ID) == 0 || h.mcp.tools[call.Params.Name] {
		return false
	}
	proxy := fromStdioProxy(r)
	// Only Claude Code is known to re-list on list_changed. Any other runtime
	// is told to restart, and Codex how to reach the mesh until it does.
	runtime := staleRuntime(call.Params.Meta)
	refreshing := proxy && runtime == staleClaude
	text, told := staleToolText(call.Params.Name, refreshing), "restart"
	switch {
	case refreshing:
		told = "list refreshed"
	case runtime == staleCodex:
		text, told = text+codexMeanwhile, "restart, the CLI meanwhile"
	}
	h.mcp.stale.add(runtime)
	caller := r.Header.Get("X-Repowire-Peer")
	if caller == "" {
		caller = "an unidentified caller"
	}
	log.Printf("mcp: stale tool list: %s called %q (%s); told %s", caller, call.Params.Name, runtime, told)
	result := map[string]any{}
	raw, _ := json.Marshal(mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}})
	_ = json.Unmarshal(raw, &result)
	// A 2026-07-28 caller (its version in _meta) requires the result's type;
	// this answer bypasses the SDK, which would add it.
	if _, modern := call.Params.Meta[mcp.MetaKeyProtocolVersion]; modern {
		result["resultType"] = "complete"
	}
	answer, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": call.ID, "result": result})
	if proxy {
		answer = append(append(answer, '\n'), toolListChanged...)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(answer)
	return true
}

// listedTools lists a server's tools in-process, as tools/list serves them.
func listedTools(ctx context.Context, srv *mcp.Server) ([]*mcp.Tool, error) {
	serverSide, clientSide := mcp.NewInMemoryTransports()
	session, err := srv.Connect(ctx, serverSide, nil)
	if err != nil {
		return nil, err
	}
	defer session.Close()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "repowire-tools", Version: "0.1"}, nil).Connect(ctx, clientSide, nil)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	listed, err := client.ListTools(ctx, nil)
	if err != nil {
		return nil, err
	}
	return listed.Tools, nil
}

// ToolSetHash names a tool set by its sorted names.
func ToolSetHash(names []string) string {
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	sum := sha256.Sum256([]byte(strings.Join(sorted, "\n")))
	return hex.EncodeToString(sum[:8])
}

// recordToolSet keeps the set of tools srv serves for answerStaleToolCall,
// and notes in the store since when this daemon has listed it, for doctor's
// count of sessions holding an older list.
func (h *Hub) recordToolSet(srv *mcp.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tools, err := listedTools(ctx, srv)
	if err != nil {
		return
	}
	names := make([]string, 0, len(tools))
	h.mcp.tools = make(map[string]bool, len(tools))
	for _, t := range tools {
		names = append(names, t.Name)
		h.mcp.tools[t.Name] = true
	}
	h.mcp.toolSet.Hash = ToolSetHash(names)
	if h.store != nil {
		if set, err := h.store.RecordMCPToolSet(ctx, h.mcp.toolSet.Hash, time.Now()); err == nil {
			h.mcp.toolSet = set
		}
	}
}
