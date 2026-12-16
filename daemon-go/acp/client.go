package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// ProtocolVersion is the ACP version this client speaks.
const ProtocolVersion = 1

// Handler receives what the agent sends unasked.
type Handler struct {
	// Update is called for each session/update, in order, on the reader
	// goroutine. It must not block: hand slow work to another goroutine.
	Update func(Update)
	// Permission answers a session/request_permission, in its own goroutine.
	// ctx ends when the turn is cancelled or the connection closes; the
	// request is then already answered cancelled and the return value is
	// dropped. Nil answers every request cancelled.
	Permission func(ctx context.Context, req PermissionRequest) PermissionOutcome
}

// Update is one session/update notification. Text is set for message and
// thought chunks; Raw is the whole update, for callers that need more.
type Update struct {
	SessionID string
	Kind      string // sessionUpdate: agent_message_chunk, tool_call, tool_call_update, ...
	Text      string
	Raw       json.RawMessage
}

// ToolCall is what a permission request is about.
type ToolCall struct {
	ID    string `json:"toolCallId"`
	Title string `json:"title"`
	Kind  string `json:"kind,omitempty"` // read, edit, delete, move, search, execute, think, fetch, other
	// Name is the agent's own tool name (agy: read_file, run_command), when
	// it sends one; ACP does not define it.
	Name      string          `json:"name,omitempty"`
	Locations []Location      `json:"locations,omitempty"`
	RawInput  json.RawMessage `json:"rawInput,omitempty"`
}

// Location is a file a tool call touches.
type Location struct {
	Path string `json:"path"`
}

// PermissionOption is one answer the agent offers.
type PermissionOption struct {
	ID   string `json:"optionId"`
	Name string `json:"name"`
	Kind string `json:"kind"` // allow_once, allow_always, reject_once, reject_always
}

// PermissionRequest asks the client to allow or reject one tool call.
type PermissionRequest struct {
	SessionID string             `json:"sessionId"`
	ToolCall  ToolCall           `json:"toolCall"`
	Options   []PermissionOption `json:"options"`
}

// PermissionOutcome is the client's answer: the chosen option, or cancelled
// when OptionID is empty.
type PermissionOutcome struct{ OptionID string }

// EnvVariable is one environment variable for an MCP server.
type EnvVariable struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// MCPServer is a stdio MCP server the agent starts for the session.
type MCPServer struct {
	Name    string        `json:"name"`
	Command string        `json:"command"`
	Args    []string      `json:"args"`
	Env     []EnvVariable `json:"env"`
}

// AuthMethod is a way the agent offers to sign in.
type AuthMethod struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// InitializeResult is what the agent says about itself.
type InitializeResult struct {
	ProtocolVersion   int `json:"protocolVersion"`
	AgentCapabilities struct {
		LoadSession bool `json:"loadSession"`
	} `json:"agentCapabilities"`
	AuthMethods []AuthMethod `json:"authMethods"`
}

// Client speaks ACP to one agent over r and w.
type Client struct {
	conn    *conn
	handler Handler

	mu      sync.Mutex
	waiting map[string]map[*permissionWait]struct{} // by session id
}

type permissionWait struct {
	cancel context.CancelFunc
	reply  func(any, *Error)
}

// NewClient starts reading the agent's output from r; requests go to w.
func NewClient(r io.Reader, w io.Writer, h Handler) *Client {
	c := &Client{handler: h, waiting: map[string]map[*permissionWait]struct{}{}}
	c.conn = newConn(r, w, c.notified, c.requested)
	return c
}

// Done is closed when the agent's output ends.
func (c *Client) Done() <-chan struct{} { return c.conn.done }

// Initialize negotiates the protocol. The client offers no file system and
// no terminal: the agent works in its own.
func (c *Client) Initialize(ctx context.Context) (InitializeResult, error) {
	var out InitializeResult
	err := c.conn.call(ctx, "initialize", map[string]any{
		"protocolVersion": ProtocolVersion,
		"clientCapabilities": map[string]any{
			"fs":       map[string]any{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		},
	}, &out)
	return out, err
}

// NewSession starts a session in cwd with the given MCP servers and returns
// its id. An agent that needs a sign-in answers with an error IsAuthRequired
// recognises.
func (c *Client) NewSession(ctx context.Context, cwd string, servers []MCPServer) (string, error) {
	var out struct {
		SessionID string `json:"sessionId"`
	}
	if err := c.conn.call(ctx, "session/new", map[string]any{"cwd": cwd, "mcpServers": normalize(servers)}, &out); err != nil {
		return "", err
	}
	if out.SessionID == "" {
		return "", &Error{Code: -32603, Message: "session/new returned no sessionId"}
	}
	return out.SessionID, nil
}

// LoadSession reopens an earlier session. The agent replays its history as
// updates before it answers.
func (c *Client) LoadSession(ctx context.Context, sessionID, cwd string, servers []MCPServer) error {
	return c.conn.call(ctx, "session/load", map[string]any{"sessionId": sessionID, "cwd": cwd, "mcpServers": normalize(servers)}, nil)
}

// SessionInfo is one session the agent knows (session/list).
type SessionInfo struct {
	SessionID string `json:"sessionId"`
	CWD       string `json:"cwd"`
	Title     string `json:"title,omitempty"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

// maxSessionPages bounds FindSession against an agent whose cursor never ends.
const maxSessionPages = 100

// ErrSessionListIncomplete is a FindSession that could not read the whole
// list (a repeated cursor, or more pages than maxSessionPages): the id was
// not found, but its absence is not established either.
var ErrSessionListIncomplete = errors.New("session/list did not finish")

// FindSession looks sessionID up in the agent's own list (session/list,
// every page), so a caller can refuse an id the agent does not know before
// loading it. Only a list read to its end reports a miss; one that cannot
// finish is ErrSessionListIncomplete.
func (c *Client) FindSession(ctx context.Context, sessionID string) (SessionInfo, bool, error) {
	cursor := ""
	for page := 0; page < maxSessionPages; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var out struct {
			Sessions   *[]SessionInfo `json:"sessions"`
			NextCursor string         `json:"nextCursor"`
		}
		if err := c.conn.call(ctx, "session/list", params, &out); err != nil {
			return SessionInfo{}, false, err
		}
		if out.Sessions == nil {
			// Not a page (no sessions array, or null): nothing about the id
			// is established. An empty array is a page.
			return SessionInfo{}, false, fmt.Errorf("%w: a reply with no sessions", ErrSessionListIncomplete)
		}
		for _, s := range *out.Sessions {
			if s.SessionID == sessionID {
				return s, true, nil
			}
		}
		if out.NextCursor == "" {
			return SessionInfo{}, false, nil
		}
		if out.NextCursor == cursor {
			return SessionInfo{}, false, fmt.Errorf("%w: cursor %q repeated", ErrSessionListIncomplete, cursor)
		}
		cursor = out.NextCursor
	}
	return SessionInfo{}, false, fmt.Errorf("%w: more than %d pages", ErrSessionListIncomplete, maxSessionPages)
}

// Prompt sends one user turn and waits for it to end. It returns the stop
// reason: end_turn, max_tokens, max_turn_requests, refusal or cancelled.
func (c *Client) Prompt(ctx context.Context, sessionID, text string) (string, error) {
	return c.PromptWritten(ctx, sessionID, text, nil)
}

// PromptWritten is Prompt that calls written once it is known whether the
// prompt reached the agent's stdin: false means the agent never got it.
func (c *Client) PromptWritten(ctx context.Context, sessionID, text string, written func(bool)) (string, error) {
	var out struct {
		StopReason string `json:"stopReason"`
	}
	err := c.conn.callWritten(ctx, "session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt":    []map[string]any{{"type": "text", "text": text}},
	}, &out, written)
	return out.StopReason, err
}

// Cancel asks the agent to stop the session's current turn, and answers that
// session's open permission requests cancelled, as the protocol requires.
// The turn's Prompt then returns with stop reason cancelled.
func (c *Client) Cancel(sessionID string) error {
	err := c.conn.notify("session/cancel", map[string]any{"sessionId": sessionID})
	c.mu.Lock()
	waits := c.waiting[sessionID]
	delete(c.waiting, sessionID)
	c.mu.Unlock()
	for w := range waits {
		w.reply(cancelledOutcome(), nil)
		w.cancel()
	}
	return err
}

// CloseSession ends a session the agent keeps; its history stays loadable.
func (c *Client) CloseSession(ctx context.Context, sessionID string) error {
	return c.conn.call(ctx, "session/close", map[string]any{"sessionId": sessionID}, nil)
}

func (c *Client) notified(method string, params json.RawMessage) {
	if method != "session/update" || c.handler.Update == nil {
		return
	}
	var n struct {
		SessionID string          `json:"sessionId"`
		Update    json.RawMessage `json:"update"`
	}
	if json.Unmarshal(params, &n) != nil {
		return
	}
	var u struct {
		Kind    string `json:"sessionUpdate"`
		Content struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	_ = json.Unmarshal(n.Update, &u)
	c.handler.Update(Update{SessionID: n.SessionID, Kind: u.Kind, Text: u.Content.Text, Raw: n.Update})
}

func (c *Client) requested(ctx context.Context, method string, params json.RawMessage, reply func(any, *Error)) {
	if method != "session/request_permission" {
		reply(nil, &Error{Code: CodeMethodNotFound, Message: "method not supported"})
		return
	}
	var req PermissionRequest
	if err := json.Unmarshal(params, &req); err != nil {
		reply(nil, &Error{Code: -32602, Message: "invalid params"})
		return
	}
	if c.handler.Permission == nil {
		reply(cancelledOutcome(), nil)
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w := &permissionWait{cancel: cancel, reply: reply}
	c.mu.Lock()
	if c.waiting[req.SessionID] == nil {
		c.waiting[req.SessionID] = map[*permissionWait]struct{}{}
	}
	c.waiting[req.SessionID][w] = struct{}{}
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.waiting[req.SessionID], w)
		if len(c.waiting[req.SessionID]) == 0 {
			delete(c.waiting, req.SessionID)
		}
		c.mu.Unlock()
	}()
	outcome := c.handler.Permission(ctx, req)
	if outcome.OptionID == "" {
		reply(cancelledOutcome(), nil)
		return
	}
	reply(map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": outcome.OptionID}}, nil)
}

func cancelledOutcome() map[string]any {
	return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}
}

// normalize sends empty lists, never null: agents parse args and env as
// arrays.
func normalize(servers []MCPServer) []MCPServer {
	out := make([]MCPServer, 0, len(servers))
	for _, s := range servers {
		if s.Args == nil {
			s.Args = []string{}
		}
		if s.Env == nil {
			s.Env = []EnvVariable{}
		}
		out = append(out, s)
	}
	return out
}
