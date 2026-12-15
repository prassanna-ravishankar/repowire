package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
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

	// bindMu orders binding writes that race: an exit's lost, a publish's
	// active and an operator close's archived, so a close stays a close.
	// Taken before mu, never after.
	bindMu sync.Mutex

	mu     sync.Mutex
	peers  map[proto.PeerID]*acpPeer
	closed bool
	// starting are the peer ids whose start has registered but not yet
	// published; true once an operator closed one (Retire), so that start
	// is not published. An entry lives only while its start runs.
	starting map[proto.PeerID]bool
	// beforePublish, set only by tests, runs as a start is about to publish.
	beforePublish func(proto.PeerID)
	// drained is told when a peer's prompt queue has emptied, so mail that
	// waited in the store while the queue was full goes next (OnDrained).
	drained func(proto.PeerID)
	// claimed are the conversations an adopt is taking over right now, so a
	// second adopt of one is refused until the first ends (#1197).
	claimed map[string]bool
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
	// Profile is the spawn profile Command was resolved with, if any: a
	// session is taken back only while it still resolves to Command.
	Profile string
	Path    string
	Circle  string
	Role    proto.PeerRole
	Machine string
	Env     map[string]string
	// SessionID, when set, is a conversation the agent already has, started
	// outside the mesh (in agy's terminal or app): the peer takes it over
	// with session/load under a new peer_id, instead of opening a new one.
	SessionID string
}

// ACPSpawned names the started peer.
type ACPSpawned struct {
	PeerID      proto.PeerID
	DisplayName proto.DisplayName
	SessionID   string
}

// ACPAdoption is a session the plug ran when the daemon last stopped, to take
// back under its peer_id with session/load. Spawn.Env is not kept: the
// caller derives it again from today's config.
type ACPAdoption struct {
	PeerID    proto.PeerID
	SessionID string
	Spawn     ACPSpawn
}

// ErrACPSessionNotFound refuses adopting a conversation the agent's own
// session/list does not name: nothing is loaded or registered.
var ErrACPSessionNotFound = errors.New("the agent has no conversation with that id")

// ACPSessionOwnedError refuses adopting a conversation the mesh already runs:
// a live peer's, an active binding's (a peer the daemon takes back when it
// starts), or one another adopt is taking over now (Peer "").
type ACPSessionOwnedError struct{ Peer proto.PeerID }

func (e *ACPSessionOwnedError) Error() string {
	if e.Peer == "" {
		return "another spawn is taking this conversation over"
	}
	return "this conversation is " + string(e.Peer) + "'s; restart or kill that peer instead"
}

// ACPSessionCircleError refuses re-adopting a lost conversation in another
// circle than its peer's: the adopt takes that peer back (one conversation,
// one identity), and an adopt never moves a peer across circles.
type ACPSessionCircleError struct {
	Peer   proto.PeerID
	Circle string
	Closed bool // the peer was killed: the adopt is a new peer, in that circle
}

func (e *ACPSessionCircleError) Error() string {
	if e.Closed {
		return "this conversation was closed peer " + string(e.Peer) + "'s, in circle " + e.Circle + "; adopt it in that circle"
	}
	return "this conversation is peer " + string(e.Peer) + "'s, in circle " + e.Circle + "; adopt it in that circle"
}

// ACPSessionCWDError refuses adopting a conversation in another directory
// than the spawn's path: it names the conversation's, never guessing one.
type ACPSessionCWDError struct{ CWD string }

func (e *ACPSessionCWDError) Error() string {
	return "this conversation's directory is " + e.CWD + "; spawn with that path"
}

// ErrACPStopping refuses a start while the daemon shuts down; a session it
// was taking back stays active for the next daemon.
var ErrACPStopping = errors.New("the daemon is stopping")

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
	// The delivered frame's ids, for the transcript's provenance.
	messageID, correlationID string
}

type acpPeer struct {
	plug     *ACPPeers
	id       proto.PeerID
	backend  proto.AgentType
	path     string
	spec     ACPSpawn
	session  string
	proc     *acp.Process
	queue    chan acpTurn
	stopping atomic.Bool
	// loading is set while session/load replays the session's history:
	// those updates are past turns, not this one.
	loading    atomic.Bool
	transcript *acpTranscript

	mu      sync.Mutex
	cert    map[string]any
	turnID  string // the running turn's, for its transcript lines
	text    strings.Builder
	tools   []ChatToolCall
	touched time.Time
}

// Spawn starts the agent, opens its session with the repowire MCP server,
// registers the peer and issues its birth certificate. Nothing is left
// behind when it fails.
func (a *ACPPeers) Spawn(ctx context.Context, s ACPSpawn) (ACPSpawned, error) {
	return a.start(ctx, s, nil)
}

// Adoptable lists the sessions this machine's plug ran when the daemon last
// stopped: their bindings are still active.
func (a *ACPPeers) Adoptable(ctx context.Context, machine string) ([]ACPAdoption, error) {
	if a.store == nil {
		return nil, nil
	}
	bindings, err := a.store.ActiveBindingsOf(ctx, ACPInProcess)
	if err != nil {
		return nil, err
	}
	out := make([]ACPAdoption, 0, len(bindings))
	for _, b := range bindings {
		str := func(k string) string { v, _ := b.Metadata[k].(string); return v }
		if b.PeerID == nil || b.RuntimeSessionID == nil || str("command") == "" || str("machine") != machine {
			continue
		}
		out = append(out, ACPAdoption{PeerID: proto.PeerID(*b.PeerID), SessionID: *b.RuntimeSessionID, Spawn: ACPSpawn{
			Backend: proto.AgentType(b.Backend), Command: str("command"), Profile: str("profile"), Path: b.ProjectPath,
			Circle: str("circle"), Role: proto.PeerRole(str("role")), Machine: machine,
		}})
	}
	return out, nil
}

// Adopt takes an earlier session back: the same command, session/load of its
// session, and its peer_id. A session that cannot come back is marked lost,
// except for a sign-in, after which it can.
func (a *ACPPeers) Adopt(ctx context.Context, ad ACPAdoption) (ACPSpawned, error) {
	spawned, err := a.start(ctx, ad.Spawn, &ad)
	if err != nil && !errors.Is(err, ErrACPSignIn) && !errors.Is(err, ErrACPStopping) {
		a.markLost(ctx, ad.PeerID, ad.Spawn, ad.SessionID, "adopt_failed")
	}
	return spawned, err
}

// Abandon marks a session that will not be taken back lost, so it is not
// tried again: its spawn config refused it.
func (a *ACPPeers) Abandon(ctx context.Context, ad ACPAdoption, reason string) {
	a.markLost(ctx, ad.PeerID, ad.Spawn, ad.SessionID, reason)
}

// Spec is what the plug runs id with, and its session.
func (a *ACPPeers) Spec(id proto.PeerID) (ACPSpawn, string, bool) {
	p := a.get(id)
	if p == nil {
		return ACPSpawn{}, "", false
	}
	return p.spec, p.session, true
}

// Restart ends the peer's process and takes its session back in a new one,
// with the command it ran: the conversation goes on under the same peer_id.
// The caller checks that command is still today's (Hub.restartACP).
func (a *ACPPeers) Restart(ctx context.Context, id proto.PeerID) (ACPSpawned, error) {
	p := a.get(id)
	if p == nil {
		return ACPSpawned{}, fmt.Errorf("%s is not an ACP peer of this daemon", id)
	}
	if err := p.stop(ctx); err != nil {
		log.Printf("acp: restart %s: stop: %v", id, err)
	}
	return a.Adopt(ctx, ACPAdoption{PeerID: id, SessionID: p.session, Spawn: p.spec})
}

// start runs the agent for a new session, or, given from, for an earlier one
// under its peer_id.
func (a *ACPPeers) start(ctx context.Context, s ACPSpawn, from *ACPAdoption) (ACPSpawned, error) {
	a.mu.Lock()
	closed := a.closed
	a.mu.Unlock()
	if closed {
		return ACPSpawned{}, ErrACPStopping
	}
	if from == nil && s.SessionID != "" {
		release, err := a.claimSession(ctx, s.Backend, s.SessionID, s.Circle)
		if err != nil {
			return ACPSpawned{}, err
		}
		defer release()
		// A lost peer comes back under its own path: the registry matches
		// paths as written, and another spelling of the same directory (a
		// case difference) would make a new peer and strand its mail.
		if was := a.lostPath(ctx, s.Backend, s.SessionID); was != "" && sameDir(was, s.Path) {
			s.Path = was
		}
	}
	argv, err := acpArgv(s.Command)
	if err != nil {
		return ACPSpawned{}, err
	}
	env := acpEnviron(os.Environ())
	for k, v := range s.Env {
		env = append(env, k+"="+v)
	}
	p := &acpPeer{plug: a, backend: s.Backend, path: s.Path, spec: s, queue: make(chan acpTurn, acpQueueSize)}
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
	servers := []acp.MCPServer{{Name: "repowire", Command: a.mcp, Args: []string{"mcp"}, Env: shimEnv(s.Backend)}}
	params := peer.AllocateParams{Circle: s.Circle, Backend: s.Backend, Path: &s.Path, Machine: s.Machine, Role: s.Role}
	switch {
	case from == nil && s.SessionID != "":
		// A conversation from outside the mesh: the agent's own list proves
		// it exists, and where, before anything is loaded.
		info, ok, err := proc.FindSession(startCtx, s.SessionID)
		if err != nil {
			return fail(fmt.Errorf("acp session/list: %w", err))
		}
		if !ok {
			return fail(ErrACPSessionNotFound)
		}
		if !sameDir(info.CWD, s.Path) {
			return fail(&ACPSessionCWDError{CWD: info.CWD})
		}
		p.session = s.SessionID
		p.loading.Store(true)
		err = proc.LoadSession(startCtx, s.SessionID, s.Path, servers)
		p.loading.Store(false)
		if err != nil {
			return fail(fmt.Errorf("acp session/load: %w", err))
		}
	case from == nil:
		if p.session, err = proc.NewSession(startCtx, s.Path, servers); err != nil {
			return fail(fmt.Errorf("acp session/new: %w", err))
		}
	default:
		p.session = from.SessionID
		p.loading.Store(true)
		err := proc.LoadSession(startCtx, from.SessionID, s.Path, servers)
		p.loading.Store(false)
		if err != nil {
			return fail(fmt.Errorf("acp session/load: %w", err))
		}
		claim := from.PeerID
		params.ClaimedPeerID = &claim
	}
	p.transcript = openACPTranscript(p.session)
	fail = func(err error) (ACPSpawned, error) {
		p.transcript.close()
		_ = proc.Stop(acpStopGrace)
		return ACPSpawned{}, err
	}
	pid, idle := proc.PID(), proto.TurnIdle
	params.AgentPID, params.TurnState = &pid, &idle
	// Its prompt queue is a runtime inbox: a delivery is accepted while a
	// turn runs and becomes the next prompt.
	params.Metadata = map[string]any{"in_process": ACPInProcess, "transport": "acp", "runtime_session_id": p.session, "capabilities": []string{proto.CapDeliveryReceipts, proto.CapRuntimeInbox}}
	id, name, err := a.reg.AllocateAndRegister(ctx, params)
	if err != nil {
		return fail(fmt.Errorf("register: %w", err))
	}
	if from != nil && id != from.PeerID {
		_, _ = a.reg.MarkOfflineWithReason(ctx, id, true, "acp_spawn_failed")
		return fail(fmt.Errorf("register: the registry gave %s, not %s", id, from.PeerID))
	}
	p.id = id
	a.mu.Lock()
	if a.starting == nil {
		a.starting = map[proto.PeerID]bool{}
	}
	a.starting[id] = false
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.starting, id)
		a.mu.Unlock()
	}()
	if err := p.issueCertificate(ctx); err != nil {
		_, _ = a.reg.MarkOfflineWithReason(ctx, id, true, "acp_spawn_failed")
		return fail(fmt.Errorf("issue identity: %w", err))
	}
	if a.beforePublish != nil {
		a.beforePublish(id)
	}
	a.bindMu.Lock()
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		a.bindMu.Unlock()
		_, _ = a.reg.MarkOfflineWithReason(ctx, id, false, "daemon_stopped")
		return fail(ErrACPStopping)
	}
	if a.starting[id] {
		// An operator closed id while it was starting: the close stands.
		a.mu.Unlock()
		a.bindMu.Unlock()
		return fail(fmt.Errorf("%s was closed while it was starting", id))
	}
	a.peers[id] = p
	a.mu.Unlock()
	a.bind(ctx, id, s, p.session, state.BindingActive, "")
	a.bindMu.Unlock()
	go p.work()
	go p.watch()
	return ACPSpawned{PeerID: id, DisplayName: name, SessionID: p.session}, nil
}

// claimSession reserves a conversation for one adopt. It is refused while a
// live peer of this plug runs it, an active binding names it (a peer comes
// back with it when the daemon starts) or another adopt holds it, and when a
// lost binding names a peer in another circle than circle (the adopt would
// take that peer back). release ends the claim;
// by then a started peer's own binding is active, which keeps refusing it.
func (a *ACPPeers) claimSession(ctx context.Context, backend proto.AgentType, session, circle string) (release func(), err error) {
	a.mu.Lock()
	if a.claimed[session] {
		a.mu.Unlock()
		return nil, &ACPSessionOwnedError{}
	}
	for id, p := range a.peers { // live, whatever its binding row says
		if p.backend == backend && p.session == session {
			a.mu.Unlock()
			return nil, &ACPSessionOwnedError{Peer: id}
		}
	}
	if a.claimed == nil {
		a.claimed = map[string]bool{}
	}
	a.claimed[session] = true
	a.mu.Unlock()
	release = func() {
		a.mu.Lock()
		delete(a.claimed, session)
		a.mu.Unlock()
	}
	if a.store != nil {
		bk := string(backend)
		b, err := a.store.GetByRuntimeSession(ctx, session, &bk, nil)
		if err != nil {
			release()
			return nil, fmt.Errorf("check the conversation's bindings: %w", err)
		}
		if b != nil && b.Status == state.BindingActive && b.PeerID != nil {
			release()
			return nil, &ACPSessionOwnedError{Peer: proto.PeerID(*b.PeerID)}
		}
		// A lost binding whose peer an operator closed is archived now: a
		// close before Retire existed left it lost, and only the close's
		// retirement record (kept about 72 hours) still says so.
		if b != nil && b.Status == state.BindingLost && b.PeerID != nil && a.closedPeer(ctx, proto.PeerID(*b.PeerID)) {
			a.Retire(ctx, proto.PeerID(*b.PeerID))
			b.Status = state.BindingArchived
		}
		// A conversation stays in its circle: its history is that circle's.
		// A lost peer is taken back there; a killed one (archived) is retired
		// for good, and the conversation starts a new peer there.
		if b != nil && (b.Status == state.BindingLost || b.Status == state.BindingArchived) && b.PeerID != nil {
			id := proto.PeerID(*b.PeerID)
			was, _ := b.Metadata["circle"].(string)
			if p, ok := a.getPeer(id); ok {
				was = p.Circle
			}
			if was != "" && was != circle {
				release()
				return nil, &ACPSessionCircleError{Peer: id, Circle: was, Closed: b.Status == state.BindingArchived}
			}
		}
	}
	return release, nil
}

// lostPath is the directory a lost binding of session recorded, or "".
func (a *ACPPeers) lostPath(ctx context.Context, backend proto.AgentType, session string) string {
	if a.store == nil {
		return ""
	}
	bk := string(backend)
	b, err := a.store.GetByRuntimeSession(ctx, session, &bk, nil)
	if err != nil || b == nil || b.Status != state.BindingLost {
		return ""
	}
	return b.ProjectPath
}

// sameDir reports whether two paths name one directory: by its identity
// when both exist (a case-insensitive volume, /tmp and /private/tmp), else
// by their resolved spelling.
func sameDir(x, y string) bool {
	xi, errX := os.Stat(x)
	yi, errY := os.Stat(y)
	if errX == nil && errY == nil {
		return os.SameFile(xi, yi)
	}
	resolve := func(path string) string {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			return resolved
		}
		return filepath.Clean(path)
	}
	return resolve(x) == resolve(y)
}

// bind records the session in its binding: active while the plug runs it,
// and still active after the daemon stops, which is what Adoptable reads;
// archived once killed; lost when it ends on its own or cannot come back.
// The command is kept as it was run, never filled in.
func (a *ACPPeers) bind(ctx context.Context, id proto.PeerID, s ACPSpawn, session string, status state.BindingStatus, ended string) {
	if a.store == nil {
		return
	}
	pid, path := string(id), s.Path
	metadata := map[string]any{"container": ACPInProcess, "command": s.Command, "profile": s.Profile, "circle": s.Circle, "role": string(s.Role), "machine": s.Machine}
	if ended != "" {
		metadata["ended"] = ended
	}
	source := ACPSourceURI(session)
	if _, err := a.store.UpsertObservation(ctx, state.Observation{
		PeerID: &pid, Backend: string(s.Backend), ProjectPath: &path, RuntimeSessionID: &session, RuntimeSourceURI: &source,
		Provenance: map[string]any{"source_kind": "acp_plug"}, Status: status, Metadata: metadata,
	}); err != nil {
		log.Printf("acp: binding for %s: %v", id, err)
	}
}

// closedPeer reports whether id holds a hard retirement (an operator close).
func (a *ACPPeers) closedPeer(ctx context.Context, id proto.PeerID) bool {
	retired, err := a.store.LoadRetired(ctx, time.Time{})
	if err != nil {
		log.Printf("acp: retirements: %v", err)
		return false
	}
	r, ok := retired[id]
	return ok && r.Hard
}

// getPeer is the registry's peer id, if there is a registry.
func (a *ACPPeers) getPeer(id proto.PeerID) (*proto.Peer, bool) {
	if a.reg == nil {
		return nil, false
	}
	p, ok := a.reg.GetPeer(id)
	return p, ok && p != nil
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
	err := ap.stop(ctx)
	a.endBinding(ctx, ap.id, ap.spec, ap.session, state.BindingArchived, "stopped")
	return err
}

// Retire archives what is left of id's conversations after an operator
// closed it: a binding lost when its agent exited, or one still active that
// this daemon has not taken back since it started. Without it the next adopt
// of the conversation would be held to a closed peer's circle, or take the
// closed peer's id back. StopPeer archives a running peer's own binding.
func (a *ACPPeers) Retire(ctx context.Context, id proto.PeerID) {
	a.bindMu.Lock()
	defer a.bindMu.Unlock()
	a.mu.Lock()
	if _, ok := a.starting[id]; ok {
		a.starting[id] = true // a start in flight is not published
	}
	running := a.peers[id] // published just before the close saw it
	a.mu.Unlock()
	if running != nil {
		_ = running.stop(ctx)
	}
	if a.store == nil {
		return
	}
	bindings, err := a.store.ListBindingsByPeer(ctx, string(id))
	if err != nil {
		log.Printf("acp: bindings of closed %s: %v", id, err)
		return
	}
	for _, b := range bindings {
		if b.Status == state.BindingArchived || b.Metadata["container"] != ACPInProcess || b.RuntimeSessionID == nil {
			continue
		}
		path := b.ProjectPath
		if _, err := a.store.UpsertObservation(ctx, state.Observation{
			PeerID: b.PeerID, Backend: b.Backend, ProjectPath: &path, RuntimeSessionID: b.RuntimeSessionID, RuntimeSourceURI: b.RuntimeSourceURI,
			Status: state.BindingArchived, Metadata: map[string]any{"ended": "operator_close"},
		}); err != nil {
			log.Printf("acp: archive binding of closed %s: %v", id, err)
		}
	}
}

// Close stops every peer as the daemon shuts down; each goes offline,
// reclaimable, and its binding stays active, so the next daemon takes it
// back (Adoptable). A daemon that dies without Close takes its agents with
// it, their stdin closing, and its bindings stay active the same way.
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
	p.transcript.close()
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
	p.transcript.close()
	log.Printf("acp: %s exited (%v)", p.id, p.proc.ExitErr())
	_, _ = p.plug.reg.MarkOfflineWithReason(context.Background(), p.id, false, "acp_exited")
	p.plug.markLost(context.Background(), p.id, p.spec, p.session, "acp_exited")
}

// markLost records that id's conversation is lost (its agy exited, or it
// could not be taken back), while the binding is still id's: an operator
// close (Retire archived it) is final, and a binding a later adopt took over
// (another peer's) is not id's to change.
func (a *ACPPeers) markLost(ctx context.Context, id proto.PeerID, s ACPSpawn, session, reason string) {
	a.endBinding(ctx, id, s, session, state.BindingLost, reason)
}

// endBinding writes status (lost or archived) to session's binding while it
// is still id's: a binding a later adopt took over (another peer's) is not
// id's to change, and an archive (an operator close) is never made lost
// again. It is ordered with publish and Retire on bindMu.
func (a *ACPPeers) endBinding(ctx context.Context, id proto.PeerID, s ACPSpawn, session string, status state.BindingStatus, reason string) {
	a.bindMu.Lock()
	defer a.bindMu.Unlock()
	if a.store != nil {
		bk := string(s.Backend)
		b, err := a.store.GetByRuntimeSession(ctx, session, &bk, nil)
		if err != nil {
			log.Printf("acp: binding of %s: %v", id, err)
			return
		}
		if b != nil && (b.PeerID == nil || proto.PeerID(*b.PeerID) != id) {
			return
		}
		if b != nil && status == state.BindingLost && b.Status == state.BindingArchived {
			return
		}
	}
	a.bind(ctx, id, s, session, status, reason)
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
	ids := func(k string) string { v, _ := frame[k].(string); return v }
	if !p.enqueue(acpTurn{text: renderFrame(frame), messageID: ids("message_id"), correlationID: ids("correlation_id")}) {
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

// OnDrained registers f, called (in its own goroutine) after a turn when the
// peer's prompt queue is empty: the moment mail the agent had no room for can
// go. The hub replays the peer's queued mail there.
func (a *ACPPeers) OnDrained(f func(proto.PeerID)) {
	a.mu.Lock()
	a.drained = f
	a.mu.Unlock()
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
	turnID := "acp-turn-" + uuid.NewString()
	p.mu.Lock()
	p.turnID = turnID
	p.mu.Unlock()
	kind := "delivery"
	if t.reminder {
		kind = "reminder"
	}
	p.transcript.write(map[string]any{"type": "prompt", "turn_id": turnID, "kind": kind, "text": t.text, "message_id": t.messageID, "correlation_id": t.correlationID})
	stop, err := p.proc.Prompt(ctx, p.session, t.text)
	end := map[string]any{"type": "turn_end", "turn_id": turnID, "stop_reason": stop}
	if err != nil {
		end["error"] = err.Error()
	}
	p.transcript.write(end)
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
		// The agent is still there: the next queued mail can still go.
		log.Printf("acp: %s turn: %v", p.id, err)
	} else if stop == "end_turn" && !t.reminder {
		if reminder := p.openAsksReminder(ctx); reminder != "" {
			p.enqueue(acpTurn{text: reminder, reminder: true})
		}
	}
	if len(p.queue) == 0 {
		p.plug.mu.Lock()
		drained := p.plug.drained
		p.plug.mu.Unlock()
		if drained != nil {
			go drained(p.id)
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
	if p.loading.Load() {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !acpNoise[u.Kind] && len(u.Raw) > 0 {
		p.transcript.write(map[string]any{"type": "update", "turn_id": p.turnID, "update": json.RawMessage(u.Raw)})
	}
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
