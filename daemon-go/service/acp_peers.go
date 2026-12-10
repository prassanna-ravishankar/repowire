package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/repowire/repowire/daemon-go/acp"
	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

// ACPPeers runs spawned peers whose runtime speaks the Agent Client Protocol
// (agy): one `<command> acp` child process and one session per peer. There
// is no tmux pane and no hook. The plug is the peer's container (it starts
// and stops it), its transport (a delivery is a prompt queued for the next
// turn), and its reporter (busy and idle from the turn itself, the transcript
// from the session's updates). Delivery, routing and identity stay the
// daemon's; this only speaks to the process (rfcs/agent-container.md).
type ACPPeers struct {
	reg       acpRegistry
	store     *state.Store
	asks      *AskTracker
	questions *BlockingQuestions
	chat      ChatRecorder
	mcp       string // the repowire binary agents start as their MCP server

	mu     sync.Mutex
	peers  map[proto.PeerID]*acpPeer
	closed bool
}

// ACPInProcess marks a peer's metadata as the plug's: its execution is a
// daemon child, so it has no WebSocket to be judged by (peer.InProcess).
const ACPInProcess = "acp"

type acpRegistry interface {
	AllocateAndRegister(ctx context.Context, p peer.AllocateParams) (proto.PeerID, proto.DisplayName, error)
	GetPeer(id proto.PeerID) (*proto.Peer, bool)
	ReportStatus(ctx context.Context, id proto.PeerID, status *proto.PeerStatus, ts *proto.TurnState) error
	MarkOfflineWithReason(ctx context.Context, id proto.PeerID, terminal bool, reason string) (int, error)
	TouchLastSeen(ctx context.Context, identifier string, circle *string) (bool, error)
}

// ChatToolCall is one tool call of a recorded turn.
type ChatToolCall struct {
	Name  string `json:"name"`
	Input string `json:"input"`
}

// ChatRecorder records one finished chat turn for the dashboard, with the
// same effects as a hook's POST /events/chat.
type ChatRecorder func(ctx context.Context, peerID proto.PeerID, role, text, sessionID string, tools []ChatToolCall)

// NewACPPeers builds the plug. mcpBinary is the repowire executable each
// agent starts as its `mcp` server.
func NewACPPeers(reg acpRegistry, store *state.Store, asks *AskTracker, questions *BlockingQuestions, chat ChatRecorder, mcpBinary string) *ACPPeers {
	return &ACPPeers{reg: reg, store: store, asks: asks, questions: questions, chat: chat, mcp: mcpBinary, peers: map[proto.PeerID]*acpPeer{}}
}

// ACPSpawn is what to start. Command is the resolved spawn command; "acp" is
// inserted after its first word.
type ACPSpawn struct {
	Backend proto.AgentType
	Command string
	Path    string
	Circle  string
	Role    proto.PeerRole
	Machine string
	Env     map[string]string
}

// ACPSpawned names the started peer.
type ACPSpawned struct {
	PeerID      proto.PeerID
	DisplayName proto.DisplayName
	SessionID   string
}

// ErrACPSignIn is the agent's auth_required: the user signs in to it once, in
// a terminal; the daemon never starts a sign-in.
var ErrACPSignIn = errors.New("the agent needs a sign-in: run it once in a terminal and sign in, then spawn again")

const (
	acpQueueSize   = 64
	acpStartWithin = 60 * time.Second
	acpStopGrace   = 5 * time.Second
	// acpTouchEvery spaces the last_seen refreshes a working turn's updates
	// make, so stale-busy repair never ends a turn that is still going.
	acpTouchEvery = 10 * time.Second
)

type acpTurn struct {
	text     string
	reminder bool
}

type acpPeer struct {
	plug     *ACPPeers
	id       proto.PeerID
	backend  proto.AgentType
	path     string
	session  string
	proc     *acp.Process
	queue    chan acpTurn
	stopping atomic.Bool

	mu      sync.Mutex
	cert    map[string]any
	text    strings.Builder
	tools   []ChatToolCall
	touched time.Time
}

// Spawn starts the agent, opens its session with the repowire MCP server,
// registers the peer and issues its birth certificate. Nothing is left
// behind when it fails.
func (a *ACPPeers) Spawn(ctx context.Context, s ACPSpawn) (ACPSpawned, error) {
	argv, err := acpArgv(s.Command)
	if err != nil {
		return ACPSpawned{}, err
	}
	env := acpEnviron(os.Environ())
	for k, v := range s.Env {
		env = append(env, k+"="+v)
	}
	p := &acpPeer{plug: a, backend: s.Backend, path: s.Path, queue: make(chan acpTurn, acpQueueSize)}
	proc, err := acp.Start(acp.Command{Path: argv[0], Args: argv[1:], Dir: s.Path, Env: env}, acp.Handler{Update: p.update, Permission: p.permission})
	if err != nil {
		return ACPSpawned{}, fmt.Errorf("start %s: %w", strings.Join(argv, " "), err)
	}
	p.proc = proc
	fail := func(err error) (ACPSpawned, error) {
		_ = proc.Stop(acpStopGrace)
		if acp.IsAuthRequired(err) {
			return ACPSpawned{}, ErrACPSignIn
		}
		return ACPSpawned{}, err
	}
	startCtx, cancel := context.WithTimeout(ctx, acpStartWithin)
	defer cancel()
	if _, err := proc.Initialize(startCtx); err != nil {
		return fail(fmt.Errorf("acp initialize: %w", err))
	}
	server := acp.MCPServer{Name: "repowire", Command: a.mcp, Args: []string{"mcp"}, Env: shimEnv(s.Backend)}
	session, err := proc.NewSession(startCtx, s.Path, []acp.MCPServer{server})
	if err != nil {
		return fail(fmt.Errorf("acp session/new: %w", err))
	}
	p.session = session
	pid, path, idle := proc.PID(), s.Path, proto.TurnIdle
	id, name, err := a.reg.AllocateAndRegister(ctx, peer.AllocateParams{
		Circle: s.Circle, Backend: s.Backend, Path: &path, Machine: s.Machine, Role: s.Role, AgentPID: &pid, TurnState: &idle,
		// Its prompt queue is a runtime inbox: a delivery is accepted while a
		// turn runs and becomes the next prompt.
		Metadata: map[string]any{"in_process": ACPInProcess, "transport": "acp", "runtime_session_id": session, "capabilities": []string{proto.CapDeliveryReceipts, proto.CapRuntimeInbox}},
	})
	if err != nil {
		return fail(fmt.Errorf("register: %w", err))
	}
	p.id = id
	if err := p.issueCertificate(ctx); err != nil {
		_, _ = a.reg.MarkOfflineWithReason(ctx, id, true, "acp_spawn_failed")
		return fail(fmt.Errorf("issue identity: %w", err))
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		_, _ = a.reg.MarkOfflineWithReason(ctx, id, true, "acp_spawn_failed")
		return fail(errors.New("the daemon is stopping"))
	}
	a.peers[id] = p
	a.mu.Unlock()
	go p.work()
	go p.watch()
	return ACPSpawned{PeerID: id, DisplayName: name, SessionID: session}, nil
}

func (a *ACPPeers) get(id proto.PeerID) *acpPeer {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.peers[id]
}

// --- PeerContainer --------------------------------------------------------

func (a *ACPPeers) Kind() string { return "acp" }

// Owns reports whether this plug runs p.
func (a *ACPPeers) Owns(p *proto.Peer) bool { return p != nil && a.get(p.PeerID) != nil }

// StopPeer ends p's session and process. The caller closes the peer.
func (a *ACPPeers) StopPeer(ctx context.Context, p *proto.Peer) error {
	ap := a.get(p.PeerID)
	if ap == nil {
		return fmt.Errorf("%s is not an ACP peer of this daemon", p.PeerID)
	}
	return ap.stop(ctx)
}

// Close stops every peer as the daemon shuts down; each goes offline,
// reclaimable. A daemon that dies without Close takes its agents with it:
// their stdin closes, and the next daemon starts with no live peers.
func (a *ACPPeers) Close(ctx context.Context) {
	a.mu.Lock()
	a.closed = true
	peers := make([]*acpPeer, 0, len(a.peers))
	for _, p := range a.peers {
		peers = append(peers, p)
	}
	a.mu.Unlock()
	for _, p := range peers {
		_ = p.stop(ctx)
		_, _ = a.reg.MarkOfflineWithReason(ctx, p.id, false, "daemon_stopped")
	}
}

func (p *acpPeer) stop(ctx context.Context) error {
	p.stopping.Store(true)
	closeCtx, cancel := context.WithTimeout(ctx, time.Second)
	_ = p.proc.CloseSession(closeCtx, p.session)
	cancel()
	err := p.proc.Stop(acpStopGrace)
	p.plug.forget(p)
	return err
}

func (a *ACPPeers) forget(p *acpPeer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.peers[p.id] == p {
		delete(a.peers, p.id)
	}
}

// watch takes the peer offline, reclaimable, when its process ends on its
// own.
func (p *acpPeer) watch() {
	<-p.proc.Exited()
	p.plug.forget(p)
	if p.stopping.Load() {
		return
	}
	log.Printf("acp: %s exited (%v)", p.id, p.proc.ExitErr())
	_, _ = p.plug.reg.MarkOfflineWithReason(context.Background(), p.id, false, "acp_exited")
}

// --- PeerTransport ----------------------------------------------------------

// OwnsID reports whether this plug carries id (service.PeerTransport).
type acpTransport struct{ *ACPPeers }

// Transport is the plug as a PeerTransport for RoutedTransport.
func (a *ACPPeers) Transport() PeerTransport { return acpTransport{a} }

func (t acpTransport) Owns(id proto.PeerID) bool { return t.get(id) != nil }

func (t acpTransport) Send(ctx context.Context, id proto.PeerID, v any) error {
	_, err := t.SendAndWaitDeliveryAck(ctx, id, v, 0)
	return err
}

// SendAndWaitDeliveryAck queues the frame as the peer's next prompt. It is
// accepted once queued: the prompt runs when the current turn ends, never
// interrupting it.
func (t acpTransport) SendAndWaitDeliveryAck(_ context.Context, id proto.PeerID, v any, _ time.Duration) (map[string]any, error) {
	p := t.get(id)
	if p == nil {
		return nil, ErrNotConnected
	}
	frame, _ := v.(map[string]any)
	typ, _ := frame["type"].(string)
	if typ != string(proto.FrameAsk) && typ != string(proto.FrameNotify) && typ != "broadcast" {
		return nil, nil // control frames have no ACP meaning
	}
	if !p.enqueue(acpTurn{text: renderFrame(frame)}) {
		return nil, &DeliveryInjectionError{Status: "rejected", Detail: "the agent's prompt queue is full", HookDelivery: map[string]any{"status": "rejected"}}
	}
	return map[string]any{"type": "delivery_ack", "delivery_id": frame["delivery_id"], "message_type": typ, "status": "accepted", "detail": "acp prompt queued"}, nil
}

func (t acpTransport) IsConnected(id proto.PeerID) bool { return t.get(id) != nil }

func (t acpTransport) GetAllSessions() []proto.PeerID {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]proto.PeerID, 0, len(t.peers))
	for id := range t.peers {
		out = append(out, id)
	}
	return out
}

func (t acpTransport) ConnectionPaneID(proto.PeerID) (string, bool) { return "", false }

func (t acpTransport) Ping(_ context.Context, id proto.PeerID, _ time.Duration) (map[string]any, error) {
	if t.get(id) == nil {
		return nil, ErrNotConnected
	}
	return map[string]any{"type": "pong", "transport": "acp"}, nil
}

// renderFrame is the text a hook would inject for the same frame.
func renderFrame(frame map[string]any) string {
	str := func(k string) string { s, _ := frame[k].(string); return s }
	from := str("from_peer")
	if from == "" {
		from = "unknown"
	}
	text := str("text") + proto.FormatAttachments(frame["attachments"])
	return proto.FormatInbound(from, str("from_role"), str("to_peer"), str("type"), str("correlation_id"), str("message_id"), text) + proto.RecallBlock(str("recall"))
}

// --- the turn ---------------------------------------------------------------

func (p *acpPeer) enqueue(t acpTurn) bool {
	select {
	case p.queue <- t:
		return true
	default:
		return false
	}
}

// work runs the queued prompts one turn at a time until the process ends.
func (p *acpPeer) work() {
	for {
		select {
		case <-p.proc.Exited():
			return
		case t := <-p.queue:
			p.turn(t)
		}
	}
}

func (p *acpPeer) turn(t acpTurn) {
	ctx := context.Background()
	if err := p.renewCertificate(ctx); err != nil {
		log.Printf("acp: renew identity for %s: %v", p.id, err)
	}
	busy, working, online, idle := proto.StatusBusy, proto.TurnWorking, proto.StatusOnline, proto.TurnIdle
	_ = p.plug.reg.ReportStatus(ctx, p.id, &busy, &working)
	p.record(ctx, "user", t.text, nil)
	stop, err := p.proc.Prompt(ctx, p.session, t.text)
	p.mu.Lock()
	text, tools := p.text.String(), p.tools
	p.text.Reset()
	p.tools = nil
	p.mu.Unlock()
	if text != "" || len(tools) > 0 {
		p.record(ctx, "assistant", text, tools)
	}
	if p.stopping.Load() || errors.Is(err, acp.ErrClosed) {
		return // the process is ending: watch, or the stopper, owns its status
	}
	_ = p.plug.reg.ReportStatus(ctx, p.id, &online, &idle)
	if err != nil {
		log.Printf("acp: %s turn: %v", p.id, err)
		return
	}
	if stop == "end_turn" && !t.reminder {
		if reminder := p.openAsksReminder(ctx); reminder != "" {
			p.enqueue(acpTurn{text: reminder, reminder: true})
		}
	}
}

func (p *acpPeer) record(ctx context.Context, role, text string, tools []ChatToolCall) {
	if p.plug.chat != nil {
		p.plug.chat(ctx, p.id, role, text, p.session, tools)
	}
}

// openAsksReminder is what Claude's Stop hook says when a turn ends with asks
// still open: the only thing that resurfaces an unanswered one.
func (p *acpPeer) openAsksReminder(ctx context.Context) string {
	if p.plug.asks == nil {
		return ""
	}
	open, err := p.plug.asks.PendingForPeer(ctx, p.id, 5, "inbound")
	if err != nil || len(open) == 0 {
		return ""
	}
	lines := []string{"You still have open asks. Answer each with the reply tool, or decline it:"}
	for _, ask := range open {
		body := strings.Join(strings.Fields(ask.Text), " ")
		if r := []rune(body); len(r) > 150 {
			body = string(r[:149]) + "…"
		}
		lines = append(lines, fmt.Sprintf("Still open, from @%s: %s\n%s", ask.FromPeerName, body, proto.AskHint(ask.CorrelationID, ask.Question != nil)))
	}
	return strings.Join(lines, "\n")
}

// update collects the turn's transcript. It runs on the client's reader.
func (p *acpPeer) update(u acp.Update) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if now := time.Now(); now.Sub(p.touched) >= acpTouchEvery {
		p.touched = now
		_, _ = p.plug.reg.TouchLastSeen(context.Background(), string(p.id), nil)
	}
	switch u.Kind {
	case "agent_message_chunk":
		p.text.WriteString(u.Text)
	case "tool_call":
		var call struct {
			Title string `json:"title"`
			Kind  string `json:"kind"`
		}
		_ = json.Unmarshal(u.Raw, &call)
		name := call.Title
		if name == "" {
			name = call.Kind
		}
		p.tools = append(p.tools, ChatToolCall{Name: name})
	}
}

// permission asks the human, as a blocking tool-permission question shaped
// like Claude's PreToolUse approval: "Allow once" first (a lock-screen Allow
// takes the first option), then "Allow <tool> for this session", a grant
// (ApprovalGrants) that answers the tool's later requests at once. Either
// allow answers agy's allow_once: the session grant stands in for its
// allow_always. Denied, timed out or unanswerable is agy's reject_once; a
// cancelled turn withdraws the question.
func (p *acpPeer) permission(ctx context.Context, req acp.PermissionRequest) acp.PermissionOutcome {
	allow, reject := pickOption(req.Options, "allow_once", "allow_always"), pickOption(req.Options, "reject_once", "reject_always")
	if allow == "" {
		return acp.PermissionOutcome{OptionID: reject} // nothing the human could allow
	}
	action := permissionAction(req.ToolCall)
	q := BlockingQuestion{
		Prompt: action + "?", Scope: "tool_permission",
		Options: []BlockingOption{
			{ID: AllowOption, Title: "Allow once"},
			{ID: AllowSessionOption, Title: "Allow for this session"},
		},
		// The grant is the action itself: reading a file never allows
		// editing it, nor one command another.
		Grant:         &GrantKey{Peer: string(p.id), Session: p.session, Tool: action},
		CorrelationID: "ask-acp-" + strings.ReplaceAll(uuid.NewString()[:8], "-", ""),
		Origin:        "acp", From: string(p.id), Metadata: map[string]any{"tool_name": firstNonEmpty(req.ToolCall.Name, req.ToolCall.Kind, "tool"), "tool_kind": req.ToolCall.Kind, "session_id": p.session},
	}
	answer, err := p.plug.questions.Ask(ctx, q)
	if ctx.Err() != nil {
		p.plug.asks.Close(context.Background(), q.CorrelationID, "the agent cancelled the turn")
		return acp.PermissionOutcome{}
	}
	// BlockingQuestions answers allow_session as AllowOption (and records the
	// grant when the human gave it), as for Claude's hook.
	if err == nil && answer.Outcome == "answered" && answer.OptionID != nil && *answer.OptionID == AllowOption {
		return acp.PermissionOutcome{OptionID: allow}
	}
	return acp.PermissionOutcome{OptionID: reject} // with no reject option: cancelled
}

// acpVerbs names what a tool call of each ACP kind does.
var acpVerbs = map[string]string{
	"read": "Read", "edit": "Edit", "delete": "Delete", "move": "Move",
	"search": "Search", "execute": "Run:", "fetch": "Fetch",
}

// permissionAction is what a permission request asks to do, as the human
// reads it on a phone: its verb from the call's kind, then the command for
// execute, else the absolute paths from locations, else agy's title (a
// path relative to its cwd). A kind with no verb is the title alone.
func permissionAction(call acp.ToolCall) string {
	var input map[string]any
	_ = json.Unmarshal(call.RawInput, &input)
	subject := ""
	if call.Kind == "execute" {
		subject = firstString(input, "CommandLine", "command", "cmd")
	} else {
		paths := []string{}
		for _, l := range call.Locations {
			if l.Path != "" {
				paths = append(paths, l.Path)
			}
		}
		subject = strings.Join(paths, ", ")
		if subject == "" && call.Kind == "fetch" {
			subject = firstString(input, "url", "Url", "URL")
		}
	}
	verb := acpVerbs[call.Kind]
	switch {
	case verb != "" && subject != "":
		return verb + " " + subject
	case verb != "" && call.Title != "":
		return verb + " " + call.Title
	}
	return "Allow " + firstNonEmpty(call.Title, call.Name, call.Kind, "a tool call")
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// pickOption is the id of the agent's first option of the first kind listed.
func pickOption(options []acp.PermissionOption, kinds ...string) string {
	for _, kind := range kinds {
		for _, o := range options {
			if o.Kind == kind {
				return o.ID
			}
		}
	}
	return ""
}

// --- identity ---------------------------------------------------------------

func (p *acpPeer) issueCertificate(ctx context.Context) error {
	peerRecord, ok := p.plug.reg.GetPeer(p.id)
	if !ok {
		return fmt.Errorf("%s is not registered", p.id)
	}
	cert, err := IssueBirthCertificate(ctx, p.plug.store, peerRecord, p.path, p.session, p.proc.PID())
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.cert = cert
	p.mu.Unlock()
	return nil
}

// renewCertificate re-issues the certificate at a turn's start once it is
// past half its life, so a tool call never presents an expired one.
func (p *acpPeer) renewCertificate(ctx context.Context) error {
	p.mu.Lock()
	cert := p.cert
	p.mu.Unlock()
	if !pastHalfLife(cert, time.Now()) {
		return nil
	}
	return p.issueCertificate(ctx)
}

func pastHalfLife(cert map[string]any, now time.Time) bool {
	issued, err1 := time.Parse(time.RFC3339Nano, fmt.Sprint(cert["issued_at"]))
	expires, err2 := time.Parse(time.RFC3339Nano, fmt.Sprint(cert["expires_at"]))
	if err1 != nil || err2 != nil {
		return true
	}
	return !now.Before(issued.Add(expires.Sub(issued) / 2))
}

// shimEnv pins the agent's MCP shim to this daemon: its config (so its
// address and token) and its HOME (where IssueBirthCertificate keeps the
// certificate), whatever environment the agent itself runs with.
func shimEnv(backend proto.AgentType) []acp.EnvVariable {
	env := []acp.EnvVariable{{Name: "REPOWIRE_BACKEND", Value: string(backend)}, {Name: "REPOWIRE_CONFIG", Value: config.Path()}}
	if home, err := os.UserHomeDir(); err == nil {
		env = append(env, acp.EnvVariable{Name: "HOME", Value: home})
	}
	return env
}

// acpArgv is the spawn command with "acp" after its program, the word
// validateCommandHead checks: past a leading env and its assignments.
func acpArgv(command string) ([]string, error) {
	words, ok := splitShellWords(command)
	if !ok || len(words) == 0 {
		return nil, fmt.Errorf("spawn command %q does not parse", command)
	}
	var argv []string
	inserted := false
	for _, w := range words {
		argv = append(argv, w.Value)
		if !inserted && w.Value != "env" && !strings.Contains(w.Value, "=") {
			argv = append(argv, "acp")
			inserted = true
		}
	}
	if !inserted {
		return nil, fmt.Errorf("spawn command %q names no program", command)
	}
	return argv, nil
}

// acpEnviron is the daemon's environment without its tmux placement: an ACP
// agent has no pane, and its MCP shim must not claim the daemon's.
func acpEnviron(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		if strings.HasPrefix(kv, "TMUX=") || strings.HasPrefix(kv, "TMUX_PANE=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}
