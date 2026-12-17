// Package hub owns the WebSocket server, message router, and HTTP route
// layer. It is the only network hub: every peer speaks the same wire protocol
// to it. Routing is keyed on proto.PeerID throughout, so a DisplayName can
// never be passed where a routing target is required.
//
// hub is the route/transport layer: it decodes requests, composes the
// application services in the service package (delivery, ask lifecycle,
// spawn, session control, scheduling), and writes responses. service must
// never import hub — see service's package doc for the layering rule.
package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// Hub is the network hub: it owns the transport, query tracker, message router,
// and the registry it routes against. Everything routing-sensitive flows through
// proto.PeerID. The hub wires reg.OnOffline to the tracker so a terminal/
// transport offline cascades query cancellation.
type Hub struct {
	// build is the daemon's own release (cli.Version): a ws-hook on another
	// is stale (#703). "" disables the check.
	build string
	// wsHandlers counts HandleWS calls still running, teardown included (a
	// disconnect marks the peer offline and syncs presence after the socket
	// is gone), so a test can wait for them before its store closes.
	wsHandlers sync.WaitGroup
	// paneProof is the agent-in-pane check on pane-backed connects (#1200).
	paneProof paneProof
	// epochs is which hook holds each pane-backed peer's socket (#1399).
	epochs hookEpochs
	// machine is this machine's name on the mesh (daemon.machine_name or the
	// hostname, #1403); see machineName.
	machine string
	// configWarnings are the config load's warnings, which /health reports
	// (a setting the daemon ignored, such as an unusable machine_name).
	configWarnings []string
	// paneGoneProbe replaces paneGone's tmux query in tests.
	paneGoneProbe func(proto.Pane) bool

	reg *peer.Registry
	// grants: a human's "Allow <Tool> for this session" (approval_grants.go).
	grants    service.ApprovalGrants
	transport *service.WebSocketTransport
	// delivering is what the router, delivery and the inbox send through: a
	// peer-owning plug for its peers, else transport (routed_transport.go).
	delivering *service.RoutedTransport
	// acp runs the peers whose runtime speaks ACP (acp_spawn.go).
	acp *service.ACPPeers
	// replaying serializes queue replays per peer (flushQueuedDeliveries).
	replaying sync.Map
	// replayAckTimeout, when set, replaces defaultReplayAckTimeout and
	// defaultHeldAckTimeout.
	replayAckTimeout time.Duration
	// replayers holds each peer's replay worker (*replayer).
	replayers sync.Map
	// bg joins the goroutines that write to the store after their connection
	// or request has gone (CloseBackground, #1099).
	bg background
	// replayWait, when set, replaces defaultReplayWait.
	replayWait time.Duration
	// holding maps a replayed row awaiting its receipt (heldKey) to the
	// connection it was written on.
	holding   sync.Map
	router    *service.MessageRouter
	authToken string
	// replyOnce makes inbox replies idempotent by the surface's message ref (#725).
	replyOnce replyOnce
	// beforeConnect, when set by a test, runs between a peer's registration
	// and the attach of its socket.
	beforeConnect func(proto.PeerID)
	// beforeReplayWrite, when set by a test, runs as a held replayed row's
	// frame is about to be written.
	beforeReplayWrite func(state.QueuedDelivery)
	// seeds are spawn opening messages waiting for their peers (spawn_seed.go).
	seeds spawnSeeds
	// codexSpawns lets one Codex spawn per path start at a time (#1560).
	codexSpawns codexSpawnGate

	// Read-path deps for the HTTP route groups. Optional and nil-safe: the
	// peer-read handlers degrade gracefully (no inbound-health probe) when these
	// are unset, mirroring Python's getattr(state, ..., None) pattern. Wired via
	// WithReadDeps from main once the service.AskTracker / state.Store exist.
	asks  *service.AskTracker
	store *state.Store
	// history holds the durable prior-ask counts the routing snapshot records.
	history *askHistory
	// replayGateOverride, when set by a test, replaces replayGate.
	replayGateOverride func(ctx context.Context, id proto.PeerID, via string) bool

	// messaging is the optional /notify + /broadcast route group, wired via
	// WithMessaging when the daemon has built a service.PeerDelivery. nil → those
	// endpoints are not registered (the spike daemon has no service.PeerDelivery yet).
	messaging *MessagingRoutes
	// sent holds POST /conversation's idempotency keys (one day, in memory).
	sent *sendOnce
	// convEvents announces conversation_item and activity_item.
	convEvents *convAnnouncer
	// reminders tracks turns for open-question reminders (ask_reminders.go).
	reminders *askReminders
	// inbox is the human peer's inbox, wired via WithInbox. nil → no human
	// peer: /inbox routes 503 and phone bridges are ordinary service peers.
	inbox *service.Inbox
	// attachmentRetention is the retention policy (WithRetention), for an
	// upload that would hit the directory cap; the zero policy keeps files.
	attachmentRetention     state.RetentionPolicy
	attachmentUploadTimeout time.Duration
	attachmentBindingsMu    sync.Mutex
	attachmentBindings      *attachmentBindings
	// attachmentRefs lists the attachments stored messages still name, so
	// expiry keeps a file in use (WithRetention). nil → none are.
	attachmentRefs attachmentReferrer
	// messages is the agent peers' message record behind /messages, wired
	// via WithMessages. nil → those routes 503.
	messages *service.Messages
	// wire is the orchestrator's read-only thread view (WithWire). nil →
	// its MCP tools answer an error and /wire routes are not registered.
	wire *service.Wire
	// dashboard is the inbox surface rendered over the dashboard's event
	// stream; nil without an inbox.
	dashboard *dashboardSurface
	// deliveryTraces is shared by notify and ask lifecycle paths so HTTP and MCP
	// asks write the same durable breadcrumb sequence as notifications.
	deliveryTraces deliveryTracer

	// lifecycle is the optional tmux-lifecycle hook route group (pane/session/
	// window/client), wired via WithLifecycle. nil → the /hooks/lifecycle/*
	// endpoints are not registered. Built in main with the tmux PaneLister.
	lifecycle *LifecycleHandler

	// ask holds the ask-lifecycle route dependencies (service.AskTracker + service.PeerDelivery
	// + the narrow registry seam), wired via WithAskLifecycle. The
	// /ask·/ack·/answer·/query·/asks/* handlers 503 while unwired.
	ask *askLifecycleDeps

	// Optional /schedules dependencies, wired via WithSchedules.
	scheduleStore       scheduleStore
	scheduleWaker       scheduleWaker
	schedulesConfigured bool

	// session holds the session-wiring route dependencies (registry + query
	// tracker + queued-delivery store), wired via WithSessionRoutes. The
	// /session/update·/deliveries/pending handlers 503 while unwired.
	session *sessionDeps

	// reviews is the JSON-backed review-queue store behind the /reviews routes,
	// wired via WithReviews. nil → a default store at ~/.repowire/review_queue.json
	// is created lazily at Routes() time so the endpoints are always available.
	reviews *ReviewQueueStore

	// relay is the optional relay config behind the /shares proxy routes, wired
	// via WithShares. nil (or disabled) → POST/DELETE 503, GET returns []
	// (matches Python when relay is not configured).
	relay *RelayConfig
	// relayMu guards relay's key, which reloadRelayKey swaps after a
	// rotation; relayKeySwap hands the new key to the relay client.
	relayMu      sync.RWMutex
	relayKeySwap func(key string)

	// remote joins this daemon to its owner's other machines through the
	// relay (rfcs/cross-machine-circles.md), wired via WithRemote. nil →
	// every address is local.
	remote *remoteMesh

	// relayStatus, when set (WithRelayStatus), returns the relay-client health
	// sub-object for /health. It also drives lazy self-heal: main's closure calls
	// the relay client's EnsureRunning before returning the snapshot. A plain func
	// (not the relay type) keeps hub decoupled from the relay package.
	relayStatus func() map[string]any
	// machines serves GET /machines (rfcs/machines.md).
	machines *machinesDeps

	// work holds the tracked-work / durable-job route dependencies (work store,
	// JobRunner, SessionControl, assigned-peer resolver), wired via WithWork /
	// assigned-peer resolver. The /work·/jobs handlers 503 while unwired.
	work *workRoutes

	// spawn holds the spawn-kill-restart route dependencies (SpawnService + the
	// narrow spawnRegistry seam + service.AskTracker quiesce barrier), wired via WithSpawn.
	// nil → the /spawn·/kill-peer·/peers/{name}/{restart,fork-backend,rehook}
	// handlers 503. Built in main with the tmux Container + PaneOwnership.
	spawn *spawnDeps

	// mcp holds the POST /mcp (MCP-over-HTTP JSON-RPC) route dependencies —
	// config.MCPHTTPConfig + the service.PeerDelivery notify_peer/broadcast
	// dispatch to — wired via WithMCP. nil, or cfg.Enabled=false, → /mcp is not
	// registered. See routes_mcp.go.
	mcp           *mcpDeps
	jobCompletion *service.JobCompletion

	// routing is the optional ask router and research ledger, wired via
	// WithRouting. nil behaves as mode off with recording off.
	routing *routingDeps
}

func (h *Hub) WithJobCompletion(completion *service.JobCompletion) *Hub {
	h.jobCompletion = completion
	return h
}

// WithReviews wires an explicit review-queue store onto the hub (e.g. a test
// store under a temp dir). When unset, Routes() lazily creates the default
// JSON-backed store. Returns the hub for chaining; call before Routes.
func (h *Hub) WithReviews(store *ReviewQueueStore) *Hub {
	h.reviews = store
	return h
}

// WithRelayStatus wires the relay-client health provider (see relayStatus).
// Returns the hub for chaining; call before Routes.
func (h *Hub) WithRelayStatus(fn func() map[string]any) *Hub {
	h.relayStatus = fn
	return h
}

// WithSchedules attaches the /schedules route group built over the schedules
// store and the scheduler wake. The scheduler's firing loop is started/stopped
// by main (it owns the goroutine lifecycle); this only wires the routes.
// Returns the hub for chaining; call before Routes.
func (h *Hub) WithSchedules(store scheduleStore, scheduler scheduleWaker) *Hub {
	h.scheduleStore = store
	h.scheduleWaker = scheduler
	h.schedulesConfigured = true
	return h
}

// WithLifecycle attaches the tmux-lifecycle hook route group built over the
// supplied handler. The handler is constructed in main (it needs the tmux
// PaneLister, a host concern). Returns the hub for chaining; call before Routes.
// WithMachine sets this machine's name on the mesh, as main resolved it
// (config.ResolveMachineName).
func (h *Hub) WithMachine(name string) *Hub {
	h.machine = name
	return h
}

// WithConfigWarnings sets the config load's warnings for /health.
func (h *Hub) WithConfigWarnings(warnings []string) *Hub {
	h.configWarnings = warnings
	return h
}

// machineName is this machine's name on the mesh: the one main set, else the
// hostname (a hub built without WithMachine, as in tests).
func (h *Hub) machineName() string {
	if h.machine != "" {
		return h.machine
	}
	if host, err := os.Hostname(); err == nil && host != "" {
		return host
	}
	return "unknown"
}

func (h *Hub) WithLifecycle(lh *LifecycleHandler) *Hub {
	h.lifecycle = lh
	return h
}

// WithMessaging attaches the messaging (notify/broadcast) route group built over
// the supplied service.PeerDelivery and optional delivery-trace store. The registry is
// the LazyRepair seam; auth reuses the hub's requireAuth wrapper. Returns the
// hub for chaining; call before Routes.
func (h *Hub) WithMessaging(delivery *service.PeerDelivery, traces deliveryTracer) *Hub {
	h.deliveryTraces = traces
	h.messaging = NewMessagingRoutes(delivery, h.reg, traces)
	return h
}

// WithBuild records the daemon's own release, which rehook compares each
// ws-hook's build with (#703).
func (h *Hub) WithBuild(build string) *Hub {
	h.build = build
	return h
}

// WithInbox wires the human inbox (routes, presence on surface connect/drop)
// and registers the dashboard as one of its surfaces.
func (h *Hub) WithInbox(inbox *service.Inbox) *Hub {
	h.inbox = inbox
	inbox.SetLabeler(func(id string) string { return h.lookup().Label(id) })
	h.dashboard = newDashboardSurface(func() { inbox.SyncPresence(context.Background()) })
	inbox.AddSurface(h.dashboard)
	return h
}

// WithReadDeps injects the service.AskTracker and state.Store the HTTP read routes use
// to derive per-peer inbound health (pending-ask counts, last injection
// success/failure). Returns the hub for chaining. nil-safe: handlers skip the
// corresponding health fields when a dep is absent.
func (h *Hub) WithReadDeps(asks *service.AskTracker, store *state.Store) *Hub {
	h.asks = asks
	h.store = store
	if asks != nil && store != nil {
		h.history = newAskHistory(store.AskRefs)
		asks.SetOnRegister(h.history.note)
	}
	return h
}

// StartRoutingHistory starts the background read of the prior-ask counts
// under ctx, the daemon's lifetime. Until it finishes, route_decision rows
// omit the counts. Call once, after WithReadDeps.
func (h *Hub) StartRoutingHistory(ctx context.Context) *Hub {
	if h.history != nil {
		h.history.start(ctx)
	}
	return h
}

// StopRoutingHistory cancels the loader and waits for it at most bound.
func (h *Hub) StopRoutingHistory(bound time.Duration) { h.history.stop(bound) }

// NewHub constructs the hub over an already-built registry, minting a fresh
// transport. The transport, tracker, and router are created here; OnOffline is
// wired so the registry can cascade query cancellation without learning about
// the tracker's shape. Use newHubWithTransport when the registry was built with
// the same transport as its liveness seam (the real wiring order in main).
func NewHub(reg *peer.Registry, authToken string) *Hub {
	return NewHubWithTransport(reg, service.NewWebSocketTransport(), authToken)
}

// NewHubWithTransport wraps a registry around a pre-built transport so callers
// can hand the SAME transport to peer.NewRegistry first (chicken-and-egg: the
// registry needs a peer.Transport at construction, and the hub needs that
// registry — building the transport up front breaks the cycle). This is the
// real wiring order in main.
func NewHubWithTransport(reg *peer.Registry, transport *service.WebSocketTransport, authToken string) *Hub {
	delivering := service.NewRoutedTransport(transport)
	h := &Hub{
		reg:        reg,
		transport:  transport,
		delivering: delivering,
		router:     service.NewMessageRouter(delivering, reg),
		authToken:  authToken,
	}
	return h
}

// Transport exposes the live transport so the registry can be constructed with
// it (peer.Transport) before the hub wraps it. Used by main wiring.
func (h *Hub) Transport() *service.WebSocketTransport { return h.transport }

// DeliveryTransport is the transport delivery routes through: the WebSocket
// transport plus any peer-owning plugs. Used by main wiring.
func (h *Hub) DeliveryTransport() *service.RoutedTransport { return h.delivering }

// Router exposes the message router for HTTP routes built outside this package.
func (h *Hub) Router() *service.MessageRouter { return h.router }

// Routes registers the hub's HTTP handlers on the mux.
func (h *Hub) Routes(mux *http.ServeMux) {
	mux.HandleFunc("/ws", h.HandleWS)
	mux.HandleFunc("/health", h.health)
	h.registerPeerReadRoutes(mux)
	h.registerPeerLifecycleRoutes(mux)
	h.registerPaneRoutes(mux)
	h.registerPeerMCPRoutes(mux)
	h.registerHistoryRoutes(mux)
	h.registerShutdownRoute(mux)
	h.registerOrchestratorRoutes(mux)
	h.EventRoutes(mux)
	h.EventsStreamRoutes(mux)
	h.registerAskLifecycleRoutes(mux)
	h.registerInboxRoutes(mux)
	h.registerConversationRoutes(mux)
	h.registerMessageRoutes(mux)
	h.registerMailRoutes(mux)
	if h.session != nil {
		h.registerSessionRoutes(mux)
	}
	if h.messaging != nil {
		h.messaging.remote = h
		h.messaging.wire = h.wire
		h.messaging.Register(mux, h.requireAuth)
	}
	if h.lifecycle != nil {
		h.LifecycleRoutes(mux, h.lifecycle)
	}
	if h.schedulesConfigured {
		h.registerScheduleRoutes(mux)
	}
	if h.work != nil {
		h.registerWorkRoutes(mux)
	}
	if h.spawn != nil {
		h.registerSpawnRoutes(mux)
	}
	h.registerMCPRoutes(mux)
	// reviews/shares/attachments are independent leaf endpoints, always
	// registered. Reviews lazily defaults its store; shares/attachments degrade
	// gracefully when their (relay) dependency is unset.
	if h.reviews == nil {
		h.reviews = NewReviewQueueStore(DefaultReviewQueuePath())
	}
	h.registerReviewRoutes(mux)
	h.registerShareRoutes(mux)
	mux.HandleFunc("POST /relay/reload-key", h.requireAuth(h.reloadRelayKey))
	h.registerAttachmentRoutes(mux)
	h.registerTraceRoutes(mux)
	h.registerWireRoutes(mux)
	h.registerPushRoutes(mux)
	h.registerSessionControlRoutes(mux)
	h.registerMachineRoutes(mux)
}

// requireAuth, writeJSON, writeError, and writeJSONError are package-shared HTTP
// helpers defined in routes_ask_lifecycle.go; server.go does not redeclare them.

// health returns liveness plus the live peer count and schema version. Like /ws,
// it opportunistically kicks lazy_repair in a tracked goroutine — maintenance
// piggy-backs on real requests, never a timer.
func (h *Hub) health(w http.ResponseWriter, r *http.Request) {
	h.reg.LazyRepairAsync(context.Background())
	peers := len(h.transport.GetAllSessions())
	out := map[string]any{
		"status":         "ok",
		"peers":          peers,
		"schema_version": state.SchemaVersion,
		"capabilities":   map[string]bool{"ask_pull_delivery": h.ask != nil, "asker_follow_up": h.ask != nil, "ask_answered_listing": h.ask != nil},
	}
	if h.spawn != nil {
		out["hook_proof"] = h.paneProofHealth()
	}
	if h.mcp != nil && h.mcp.toolSet.Hash != "" {
		out["mcp_tools"] = mcpToolsHealth{MCPToolSet: h.mcp.toolSet, StaleCalls: h.mcp.stale.counts()}
	}
	if h.relayStatus != nil {
		out["relay"] = h.relayStatus() // also triggers relay lazy self-heal
	}
	if len(h.configWarnings) > 0 {
		out["config_warnings"] = h.configWarnings
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(out)
}
