package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/repowire/repowire/daemon-go/hooks"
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
	// The inbox (#1433): each peer's queued_deliveries rows are its one
	// ordered inbox, capped at queueMax, rendered by render and reported
	// taken by taken (WithInbox).
	gate     func(ctx context.Context, id proto.PeerID) bool
	render   ACPRender
	taken    func(ctx context.Context, d state.QueuedDelivery)
	queueTTL float64
	queueMax int
	// delivered is the rows the plug handed over, across its processes:
	// a row handed over whose delete never landed (a store error, a
	// replaced process) is dropped as a repeat, never prompted twice
	// (#1414's ledger, as the ws-hook and the Codex bridge keep).
	delivered *hooks.DeliveryLedger
	// busy is the per-peer lifecycle reservation (reserve, under mu): held
	// by a start of an earlier session or a restart, so only one of them
	// loads a session at a time.
	busy map[proto.PeerID]bool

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
	return &ACPPeers{reg: reg, store: store, asks: asks, questions: questions, chat: chat, mcp: mcpBinary, peers: map[proto.PeerID]*acpPeer{},
		render: func(_ context.Context, _ proto.PeerID, _ proto.DisplayName, d state.QueuedDelivery) (map[string]any, bool) {
			return QueuedFrame(d)
		},
		queueTTL: defaultQueueTTLSeconds, queueMax: defaultQueueMax, delivered: hooks.NewDeliveryLedger()}
}

// ACPRender is the frame a queued row is sent as; false drops the row (an
// ask settled while it waited).
type ACPRender func(ctx context.Context, id proto.PeerID, name proto.DisplayName, d state.QueuedDelivery) (map[string]any, bool)

// WithInbox plugs in the hub's side of the inbox: gate, whether the peer
// can take input at all (its rows are dropped when not), checked before a
// row is taken; render, the frame a row runs as; taken, a row's read
// receipt once its prompt is handed over.
func (a *ACPPeers) WithInbox(gate func(ctx context.Context, id proto.PeerID) bool, render ACPRender, taken func(ctx context.Context, d state.QueuedDelivery)) *ACPPeers {
	a.gate, a.render, a.taken = gate, render, taken
	return a
}

// WithQueueConfig sets the inbox's ttl and cap from the daemon's queue
// config (acpInboxLimits).
// reserve takes id's lifecycle reservation, or answers ErrACPBusy. The
// release is idempotent; callers defer it, so an error or a panic never
// leaks the reservation.
func (a *ACPPeers) reserve(id proto.PeerID) (func(), error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.busy[id] {
		return nil, ErrACPBusy
	}
	if a.busy == nil {
		a.busy = map[proto.PeerID]bool{}
	}
	a.busy[id] = true
	return sync.OnceFunc(func() {
		a.mu.Lock()
		delete(a.busy, id)
		a.mu.Unlock()
	}), nil
}

func (a *ACPPeers) WithQueueConfig(ttlSeconds float64, maxPerPeer int) *ACPPeers {
	a.queueTTL, a.queueMax = ttlSeconds, maxPerPeer
	return a
}

// Wake tells id's inbox worker, if it runs, that a row was queued.
func (a *ACPPeers) Wake(id proto.PeerID) {
	if p := a.get(id); p != nil {
		select {
		case p.wake <- struct{}{}:
		default: // already woken
		}
	}
}

// The inbox's defaults, the daemon's queue config defaults: an ACP peer has
// no inbox but its queue, so a setting that disables queueing means these.
const (
	acpInboxTTLSeconds = 86400
	acpInboxMax        = 100
)

func acpInboxLimits(ttlSeconds float64, maxPerPeer int) (float64, int) {
	if ttlSeconds <= 0 {
		ttlSeconds = acpInboxTTLSeconds
	}
	if maxPerPeer <= 0 {
		maxPerPeer = acpInboxMax
	}
	return ttlSeconds, maxPerPeer
}

// IsACPPeer reports whether p runs over this plug, running or not.
func IsACPPeer(p *proto.Peer) bool {
	if p == nil {
		return false
	}
	in, _ := p.Metadata["in_process"].(string)
	return in == ACPInProcess
}

// IsInboxFull reports a refusal at an agent inbox's cap: backpressure, to
// retry later, not an authorization failure.
func IsInboxFull(err error) bool {
	var refused *DeliveryInjectionError
	return errors.As(err, &refused) && refused.Detail == acpInboxFullDetail
}

const acpInboxFullDetail = "the agent's inbox is full"

func errACPInboxFull() error {
	return &DeliveryInjectionError{Status: "rejected", Detail: acpInboxFullDetail, HookDelivery: map[string]any{"status": "rejected"}}
}

// queuedFrameKey keeps a live frame on its row, so the row is sent exactly
// as the frame was (its reply hint and recall included).
const queuedFrameKey = "frame"

// QueuedFrame is the frame a row the ACP transport queued carries, if any.
func QueuedFrame(d state.QueuedDelivery) (map[string]any, bool) {
	f, ok := d.Metadata[queuedFrameKey].(map[string]any)
	return f, ok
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

// ErrACPStopping refuses a start while the daemon shuts down; a session it
// was taking back stays active for the next daemon.
var ErrACPStopping = errors.New("the daemon is stopping")

// ErrACPSignIn is the agent's auth_required: the user signs in to it once, in
// a terminal; the daemon never starts a sign-in.
// ErrACPBusy refuses to start a peer another start, restart or recovery
// holds: one process per peer, one way back at a time.
// acpHandoffWait bounds how long a stop waits for a prompt write in flight
// before it stops the process under it.
const acpHandoffWait = time.Second

var ErrACPBusy = errors.New("the peer is being started or restarted; try again shortly")

var ErrACPSignIn = errors.New("the agent needs a sign-in: run it once in a terminal and sign in, then spawn again")

const (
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
	// row is the inbox row it was claimed from, nil for a reminder; done
	// ends its entry in the plug's ledger.
	row  *state.QueuedDelivery
	done func(bool)
}

type acpPeer struct {
	plug    *ACPPeers
	id      proto.PeerID
	backend proto.AgentType
	path    string
	spec    ACPSpawn
	session string
	name    proto.DisplayName
	proc    *acp.Process
	// wake tells the worker a row was queued; reminderDue says a turn ended
	// with the open-asks reminder owed, run once the inbox is empty. takeMu orders a take after
	// a stop: a stopping peer takes no more rows.
	wake        chan struct{}
	reminderDue bool
	takeMu      sync.Mutex
	stopping    atomic.Bool
	// token names this process's claims on its inbox rows; broken says a
	// prompt could not be written, so it takes no more.
	token  string
	broken atomic.Bool
	// tookOver says the stale claims were released (next, under takeMu).
	tookOver bool
	// awaiting says the turn's prompt is not recorded yet: its updates wait
	// in early, so an answer never lands in the history before its request,
	// and the reader, which must keep reading while a large prompt is
	// written, never blocks on it (#1433 review). Under mu.
	awaiting bool
	early    []acp.Update
	// givenBack is the row a broken pipe gave back, for its restart's trace.
	givenBack *state.QueuedDelivery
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
	all, err := a.activeBindings(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ACPAdoption, 0, len(all))
	for _, ad := range all {
		if ad.Spawn.Command != "" && ad.Spawn.Machine == machine {
			out = append(out, ad)
		}
	}
	return out, nil
}

// activeBindings is every session the plug's bindings still hold active.
func (a *ACPPeers) activeBindings(ctx context.Context) ([]ACPAdoption, error) {
	bindings, err := a.store.ActiveBindingsOf(ctx, ACPInProcess)
	if err != nil {
		return nil, err
	}
	out := make([]ACPAdoption, 0, len(bindings))
	for _, b := range bindings {
		str := func(k string) string { v, _ := b.Metadata[k].(string); return v }
		if b.PeerID == nil || b.RuntimeSessionID == nil {
			continue
		}
		out = append(out, ACPAdoption{PeerID: proto.PeerID(*b.PeerID), SessionID: *b.RuntimeSessionID, Spawn: ACPSpawn{
			Backend: proto.AgentType(b.Backend), Command: str("command"), Profile: str("profile"), Path: b.ProjectPath,
			Circle: str("circle"), Role: proto.PeerRole(str("role")), Machine: str("machine"),
		}})
	}
	return out, nil
}

// boundSession is id's session a binding still holds active, if any.
func (a *ACPPeers) boundSession(ctx context.Context, id proto.PeerID) (ACPAdoption, bool) {
	if a.store == nil {
		return ACPAdoption{}, false
	}
	all, err := a.activeBindings(ctx)
	if err != nil {
		log.Printf("acp: bindings of %s: %v", id, err)
		return ACPAdoption{}, false
	}
	for _, ad := range all {
		if ad.PeerID == id {
			return ad, true
		}
	}
	return ACPAdoption{}, false
}

// Adopt takes an earlier session back: the same command, session/load of its
// session, and its peer_id. A session that cannot come back is marked lost,
// except for a sign-in, after which it can.
func (a *ACPPeers) Adopt(ctx context.Context, ad ACPAdoption) (ACPSpawned, error) {
	release, err := a.reserve(ad.PeerID)
	if err != nil {
		return ACPSpawned{}, err
	}
	defer release()
	if p := a.get(ad.PeerID); p != nil && !p.exited() {
		// Back already (a takeback read the binding before another
		// brought it back): busy, the live binding left alone (#1433).
		return ACPSpawned{}, ErrACPBusy
	}
	return a.adoptHeld(ctx, ad)
}

// adoptHeld is Adopt under a reservation its caller holds.
func (a *ACPPeers) adoptHeld(ctx context.Context, ad ACPAdoption) (ACPSpawned, error) {
	spawned, err := a.start(ctx, ad.Spawn, &ad)
	if err != nil && !errors.Is(err, ErrACPSignIn) && !errors.Is(err, ErrACPStopping) {
		a.bind(ctx, ad.PeerID, ad.Spawn, ad.SessionID, state.BindingLost, "adopt_failed")
	}
	return spawned, err
}

// Abandon marks a session that will not be taken back lost, so it is not
// tried again: its spawn config refused it.
func (a *ACPPeers) Abandon(ctx context.Context, ad ACPAdoption, reason string) {
	a.bind(ctx, ad.PeerID, ad.Spawn, ad.SessionID, state.BindingLost, reason)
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
	release, err := a.reserve(id)
	if err != nil {
		return ACPSpawned{}, err
	}
	defer release()
	p := a.get(id)
	if p == nil {
		return ACPSpawned{}, fmt.Errorf("%s is not an ACP peer of this daemon", id)
	}
	if err := p.stop(ctx); err != nil {
		log.Printf("acp: restart %s: stop: %v", id, err)
	}
	return a.adoptHeld(ctx, ACPAdoption{PeerID: id, SessionID: p.session, Spawn: p.spec})
}

// start runs the agent for a new session, or, given from, for an earlier one
// under its peer_id; then the caller holds from's reservation.
func (a *ACPPeers) start(ctx context.Context, s ACPSpawn, from *ACPAdoption) (ACPSpawned, error) {
	a.mu.Lock()
	closed := a.closed
	a.mu.Unlock()
	if closed {
		return ACPSpawned{}, ErrACPStopping
	}
	argv, err := acpArgv(s.Command)
	if err != nil {
		return ACPSpawned{}, err
	}
	env := acpEnviron(os.Environ())
	for k, v := range s.Env {
		env = append(env, k+"="+v)
	}
	p := &acpPeer{plug: a, backend: s.Backend, path: s.Path, spec: s, wake: make(chan struct{}, 1), token: "acp-" + uuid.NewString()}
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
	if from == nil {
		if p.session, err = proc.NewSession(startCtx, s.Path, servers); err != nil {
			return fail(fmt.Errorf("acp session/new: %w", err))
		}
	} else {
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
	p.id, p.name = id, name
	if err := p.issueCertificate(ctx); err != nil {
		_, _ = a.reg.MarkOfflineWithReason(ctx, id, true, "acp_spawn_failed")
		return fail(fmt.Errorf("issue identity: %w", err))
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		_, _ = a.reg.MarkOfflineWithReason(ctx, id, false, "daemon_stopped")
		return fail(ErrACPStopping)
	}
	if old := a.peers[id]; old != nil && old != p && !old.exited() {
		// Never two processes for a peer: the reservation keeps a second
		// start out, and this refuses one that got past it.
		a.mu.Unlock()
		return fail(fmt.Errorf("%s already runs in a live process", id))
	}
	a.peers[id] = p
	a.mu.Unlock()
	a.bind(ctx, id, s, p.session, state.BindingActive, "")
	go p.work()
	go p.watch()
	return ACPSpawned{PeerID: id, DisplayName: name, SessionID: p.session}, nil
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

func (a *ACPPeers) get(id proto.PeerID) *acpPeer {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.peers[id]
}

// --- PeerContainer --------------------------------------------------------

func (a *ACPPeers) Kind() string { return "acp" }

// Owns reports whether this plug owns p outright: runs it, or holds its session.
//
// It owns a peer with no process too while its binding holds the session
// active (offline after a broken pipe): the next daemon would resume it,
// so an operator close must reach the plug to retire it (#1433 review).
func (a *ACPPeers) Owns(p *proto.Peer) bool {
	if a.Running(p) {
		return true
	}
	if p == nil || p.Metadata["transport"] != "acp" {
		return false
	}
	_, bound := a.boundSession(context.Background(), p.PeerID)
	return bound
}

// Running reports whether p runs in a process of this plug.
func (a *ACPPeers) Running(p *proto.Peer) bool { return p != nil && a.get(p.PeerID) != nil }

// StopPeer ends p's session and process. The caller closes the peer.
func (a *ACPPeers) StopPeer(ctx context.Context, p *proto.Peer) error {
	ap := a.get(p.PeerID)
	if ap == nil {
		// No process: retire the session its binding holds, so no daemon
		// takes it back; never under a start that is bringing it back.
		ad, bound := a.boundSession(ctx, p.PeerID)
		if !bound {
			return fmt.Errorf("%s is not an ACP peer of this daemon", p.PeerID)
		}
		release, err := a.reserve(p.PeerID)
		if err != nil {
			return err
		}
		defer release()
		if a.get(p.PeerID) != nil {
			return ErrACPBusy // brought back meanwhile: kill again
		}
		a.bind(ctx, ad.PeerID, ad.Spawn, ad.SessionID, state.BindingArchived, "stopped")
		return nil
	}
	err := ap.stop(ctx)
	a.bind(ctx, ap.id, ap.spec, ap.session, state.BindingArchived, "stopped")
	return err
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
	// Stopping first, not under takeMu: a prompt write blocked on a full
	// pipe holds takeMu until the process is gone, so waiting for it here
	// would hang a kill (#1433 review). Its rows stay, in order.
	p.stopping.Store(true)
	// A handoff in flight settles first, so session/close never overtakes
	// a claimed prompt; one blocked on a full pipe is cut short by stopping
	// the process, which fails its write and gives its row back.
	settled := make(chan struct{})
	go func() {
		p.takeMu.Lock()
		close(settled)
	}()
	var err error
	select {
	case <-settled:
		closeCtx, cancel := context.WithTimeout(ctx, time.Second)
		_ = p.proc.CloseSession(closeCtx, p.session)
		cancel()
		err = p.proc.Stop(acpStopGrace)
	case <-time.After(acpHandoffWait):
		err = p.proc.Stop(acpStopGrace)
		<-settled
	}
	p.takeMu.Unlock()
	p.plug.forget(p)
	p.transcript.close()
	return err
}

func (p *acpPeer) exited() bool {
	select {
	case <-p.proc.Exited():
		return true
	default:
		return false
	}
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
	// A prompt write in flight when it ended resolves first (takeMu is held
	// from the take to the handoff), so a broken pipe is never read as a
	// plain exit (#1433 review).
	p.takeMu.Lock()
	p.takeMu.Unlock() //nolint:staticcheck // a barrier, not a critical section
	defer p.plug.forget(p)
	if p.stopping.Load() {
		return
	}
	// Its exit bookkeeping runs under the peer's lifecycle reservation and
	// before it leaves the plug, so a restart never comes back in between
	// and has its new process marked offline by the old one's exit. Held
	// already, a restart has this peer: the exit is its business (#1433).
	release, err := p.plug.reserve(p.id)
	if err != nil {
		p.transcript.close()
		return
	}
	defer func() { p.plug.forget(p); release() }() // gone from the plug before a restart can start
	if p.broken.Load() {
		// Stopped for a prompt it could not take: offline, its binding
		// active and its rows kept, the given-back one first. A restart
		// by hand, or the next daemon, takes the session back (#1433).
		p.transcript.close()
		ctx := context.Background()
		log.Printf("acp: %s stopped after a broken prompt pipe (%v); restart it to resume its inbox", p.id, p.proc.ExitErr())
		_, _ = p.plug.reg.MarkOfflineWithReason(ctx, p.id, false, "acp_transport_broken")
		if p.givenBack != nil {
			p.trace(ctx, *p.givenBack, "acp_transport_broken", map[string]any{"reason": "prompt_write_failed"})
		}
		return
	}
	p.transcript.close()
	log.Printf("acp: %s exited (%v)", p.id, p.proc.ExitErr())
	_, _ = p.plug.reg.MarkOfflineWithReason(context.Background(), p.id, false, "acp_exited")
	p.plug.bind(context.Background(), p.id, p.spec, p.session, state.BindingLost, "acp_exited")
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

// SendAndWaitDeliveryAck appends the frame to the peer's inbox, its durable
// queue (#1433), behind everything already there: mail queued while it was
// away and earlier sends alike. It is accepted once stored, and runs as a
// prompt when the turns before it end, never interrupting one. At the cap
// it is refused, never dropped.
func (t acpTransport) SendAndWaitDeliveryAck(ctx context.Context, id proto.PeerID, v any, _ time.Duration) (map[string]any, error) {
	p := t.get(id)
	if p == nil {
		return nil, ErrNotConnected
	}
	frame, _ := v.(map[string]any)
	typ, _ := frame["type"].(string)
	if typ != string(proto.FrameAsk) && typ != string(proto.FrameNotify) && typ != "broadcast" {
		return nil, nil // control frames have no ACP meaning
	}
	if t.store == nil {
		return nil, ErrQueueUnavailable
	}
	str := func(k string) string { v, _ := frame[k].(string); return v }
	row := state.QueuedDelivery{
		DeliveryID: str("delivery_id"), PeerID: string(id), Kind: state.DeliveryNotify,
		FromPeerName: str("from_peer"), ToPeerName: string(p.name), Text: str("text"),
		Metadata: map[string]any{queuedFrameKey: frame},
	}
	if typ == string(proto.FrameAsk) {
		row.Kind = state.DeliveryAsk
		if cid := str("correlation_id"); cid != "" {
			row.CorrelationID = &cid
		}
	}
	if mid := str("message_id"); mid != "" {
		row.Metadata["message_id"] = mid
		if nudge, _ := frame["nudge"].(bool); nudge {
			row.Metadata[QueuedNudgeKey] = true // read only when fetched
		}
	}
	if atts, ok := frame["attachments"].([]map[string]any); ok {
		row.Attachments = atts
	}
	ttl, max := acpInboxLimits(t.queueTTL, t.queueMax)
	queued, err := t.store.AppendDelivery(ctx, row, ttl, max, time.Time{})
	if errors.Is(err, state.ErrInboxFull) {
		t.Wake(id) // a worker stalled on a passing store error resumes (#1433 review)
		return nil, errACPInboxFull()
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrQueueUnavailable, err)
	}
	p.trace(ctx, *queued, "acp_queued", map[string]any{"note": acpQueuedNote})
	// Whichever process runs it now: a restart may have replaced p.
	t.Wake(id)
	// Queued, not yet delivered: its turn's start is the handoff
	// (thread_input_accepted), so one that expires first reads expired.
	return map[string]any{"type": "delivery_ack", "delivery_id": queued.DeliveryID, "message_type": typ, "status": "queued", "detail": acpQueuedNote}, nil
}

const acpQueuedNote = "queued in the agent's inbox"

// trace records a stage of a row's delivery under its trace: an ask's
// correlation id, else the delivery id.
func (p *acpPeer) trace(ctx context.Context, d state.QueuedDelivery, stage string, detail map[string]any) {
	traceID := d.DeliveryID
	if d.Kind == state.DeliveryAsk && d.CorrelationID != nil {
		traceID = *d.CorrelationID
	}
	from := ""
	if d.FromPeerID != nil {
		from = *d.FromPeerID
	}
	if err := p.plug.store.RecordTrace(ctx, traceID, string(d.Kind), stage, "ok", d.DeliveryID, string(p.id), from, detail); err != nil {
		log.Printf("acp: trace %s %s: %v", stage, d.DeliveryID, err)
	}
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

// work runs the inbox one turn at a time, oldest first, until the process
// ends. It first takes over the peer's inbox: rows an earlier process
// claimed and never handed over run first again. A row is claimed under
// takeMu, held until its prompt is written, so a stop never falls between
// a take and its handoff.
func (p *acpPeer) work() {
	for {
		select {
		case <-p.proc.Exited():
			return
		default:
		}
		p.takeMu.Lock()
		if t, ok := p.next(context.Background()); ok {
			p.turn(t, p.takeMu.Unlock)
			continue
		}
		p.takeMu.Unlock()
		select {
		case <-p.proc.Exited():
			return
		case <-p.wake:
		}
	}
}

// next claims the inbox's head row (one transaction, so two takers never
// share a row), or, with the inbox empty and a reminder due, the open-asks
// reminder, read now. A peer that cannot take input takes nothing (the gate
// drops its rows, as a replay does); a row handed over already is deleted
// as a repeat; a row the render drops (an ask settled while it waited) is
// deleted; an expired one goes as the queue reports expiry. A stopping or
// broken process takes nothing: its rows stay for the next one. The caller
// holds takeMu.
func (p *acpPeer) next(ctx context.Context) (acpTurn, bool) {
	if p.stopping.Load() || p.broken.Load() {
		return acpTurn{}, false
	}
	if !p.tookOver && p.plug.store != nil {
		// Takes over the inbox first: rows an earlier process claimed and
		// never handed over run first again. Retried on each wake until it
		// lands, so a transient failure never leaves the head held.
		n, err := p.plug.store.ReleaseStaleClaims(ctx, string(p.id), p.token)
		if err != nil {
			log.Printf("acp: take over %s's inbox: %v", p.id, err)
			return acpTurn{}, false
		}
		if n > 0 {
			log.Printf("acp: %s's inbox: %d row(s) an earlier process never handed over run first", p.id, n)
		}
		p.tookOver = true
	}
	for p.plug.store != nil {
		if p.plug.gate != nil && p.plug.gate(ctx, p.id) {
			return acpTurn{}, false
		}
		d, err := p.plug.store.ClaimDelivery(ctx, string(p.id), p.token, time.Time{})
		if err != nil {
			log.Printf("acp: take from %s's inbox: %v", p.id, err)
			break
		}
		if d == nil {
			break
		}
		seen, done, err := p.plug.delivered.Begin(ctx, d.DeliveryID)
		if err != nil {
			p.release(ctx, *d)
			break
		}
		if seen {
			log.Printf("acp: %s for %s was handed over already; dropped as a repeat", d.DeliveryID, p.id)
			if p.remove(ctx, *d) != nil {
				break // yield: the next wake tries again, never a spin under takeMu
			}
			continue
		}
		frame, ok := p.plug.render(ctx, p.id, p.name, *d)
		if !ok {
			done(false)
			if p.remove(ctx, *d) != nil {
				break
			}
			continue
		}
		str := func(k string) string { v, _ := frame[k].(string); return v }
		return acpTurn{text: renderFrame(frame), messageID: str("message_id"), correlationID: str("correlation_id"), row: d, done: done}, true
	}
	p.mu.Lock()
	due := p.reminderDue
	p.reminderDue = false
	p.mu.Unlock()
	if !due {
		return acpTurn{}, false
	}
	// Read now, not when it fell due: a turn in between may have answered
	// the asks it would name.
	if r := p.openAsksReminder(ctx); r != "" {
		return acpTurn{text: r, reminder: true}, true
	}
	return acpTurn{}, false
}

func (p *acpPeer) remove(ctx context.Context, d state.QueuedDelivery) error {
	_, err := p.plug.store.DeleteDelivery(ctx, d.DeliveryID)
	if err != nil {
		log.Printf("acp: remove %s from %s's inbox: %v", d.DeliveryID, p.id, err)
	}
	return err
}

func (p *acpPeer) release(ctx context.Context, d state.QueuedDelivery) {
	if err := p.plug.store.ReleaseClaim(ctx, d.DeliveryID, p.token); err != nil {
		log.Printf("acp: give back %s to %s's inbox: %v", d.DeliveryID, p.id, err)
	}
}

// handedOver is the moment a row's prompt reached the agent, or could not.
// Written: the ledger remembers it first, so a row whose delete fails is
// never prompted again; then the row leaves the inbox, with its delivery
// (thread_input_accepted) and read receipt. Not written: the row is given
// back in its place, and the process, whose pipe is broken, takes no more
// and is stopped, so a restart or the next daemon resumes the inbox.
func (p *acpPeer) handedOver(ctx context.Context, t acpTurn, written bool) {
	d := t.row
	if d == nil {
		return
	}
	t.done(written)
	if !written {
		// Broken before the row is back, so watch, which waits for this
		// handoff, sees why the process ended.
		first := p.broken.CompareAndSwap(false, true)
		p.givenBack = d
		p.release(ctx, *d)
		if first && !p.stopping.Load() {
			log.Printf("acp: %s: a prompt could not be written; stopping the process (acp_transport_broken)", p.id)
			go func() { _ = p.proc.Stop(acpStopGrace) }()
		}
		return
	}
	_ = p.remove(ctx, *d) // a failed one is a repeat the ledger drops
	p.trace(ctx, *d, "thread_input_accepted", map[string]any{"transport": "acp"})
	if p.plug.taken != nil {
		p.plug.taken(ctx, *d)
	}
}

// turn runs one prompt. release is called once, as soon as the prompt was
// written or could not be.
func (p *acpPeer) turn(t acpTurn, release func()) {
	release = sync.OnceFunc(release)
	defer release()
	ctx := context.Background()
	if err := p.renewCertificate(ctx); err != nil {
		log.Printf("acp: renew identity for %s: %v", p.id, err)
	}
	busy, working, online, idle := proto.StatusBusy, proto.TurnWorking, proto.StatusOnline, proto.TurnIdle
	_ = p.plug.reg.ReportStatus(ctx, p.id, &busy, &working)
	turnID := "acp-turn-" + uuid.NewString()
	settle := sync.OnceFunc(p.promptRecorded)
	defer settle()
	p.mu.Lock()
	p.turnID, p.awaiting = turnID, true
	p.mu.Unlock()
	kind := "delivery"
	if t.reminder {
		kind = "reminder"
	}
	stop, err := p.proc.PromptWritten(ctx, p.session, t.text, func(written bool) {
		if written {
			// The agent has it: only now is it a turn of the conversation.
			p.record(ctx, "user", t.text, nil)
			p.transcript.write(map[string]any{"type": "prompt", "turn_id": turnID, "kind": kind, "text": t.text, "message_id": t.messageID, "correlation_id": t.correlationID})
		}
		settle()
		p.handedOver(ctx, t, written)
		release()
	})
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
		log.Printf("acp: %s turn: %v", p.id, err)
		return
	}
	if stop == "end_turn" && !t.reminder {
		p.mu.Lock()
		p.reminderDue = true // once the inbox is empty
		p.mu.Unlock()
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
	if p.awaiting {
		p.early = append(p.early, u) // its prompt goes in the history first
		return
	}
	p.apply(u)
}

// promptRecorded applies the updates that came while the turn's prompt was
// being recorded, in order, and lets later ones through.
func (p *acpPeer) promptRecorded() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.awaiting = false
	for _, u := range p.early {
		p.apply(u)
	}
	p.early = nil
}

// apply records an update of the turn. The caller holds mu.
func (p *acpPeer) apply(u acp.Update) {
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
