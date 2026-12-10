package hub

import (
	"context"
	"crypto/subtle"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/mcpalias"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// ============================================================================
// POST /mcp — MCP-over-HTTP (streamable HTTP transport, JSON responses),
// exposing the complete mesh tool surface over the same services as REST.
//
// Built on the official github.com/modelcontextprotocol/go-sdk (the FastMCP
// equivalent for Go — the Python daemon serves its own HTTP MCP via FastMCP,
// this is the parity path rather than a hand-rolled JSON-RPC decoder). The
// handler runs Stateless+JSONResponse: every POST is a self-contained
// request/response (no session-id handshake, no SSE stream) — the simplest
// shape that satisfies the streamable-HTTP spec for a single-shot tool caller.
//
// Gated by config.MCPHTTPConfig (see WithMCP); nil h.mcp or Enabled=false
// means the route is never registered.
//
// Identity: the caller's peer arrives via the X-Repowire-Peer header stamped
// by the thin stdio shim, proven by X-Repowire-Identity-Proof (the nonce of a
// daemon-minted birth certificate). A caller that presents no proof (a direct
// HTTP client, or a shim whose runtime has no mesh identity) acts as the
// daemon-owned "mcp-http" identity — mirrors repowire/mcp/server.py's
// _http_mcp_identity (name="mcp-http", circle="global", role="human"), the
// existing Python HTTP-MCP default. A proof that is presented and fails
// (unknown, expired, another peer's, or for a peer not registered) is never
// downgraded to mcp-http: every tool call fails with the reason and the
// rejection is journaled (mcp_identity_proof_rejected). Tool handlers read the header straight off
// req.Extra.Header (populated by the SDK's streamable transport per-request;
// no context plumbing needed).
//
// ============================================================================

// mcpDefaultIdentity mirrors Python's _http_mcp_identity default name: the
// caller identity assumed when no proven X-Repowire-Peer header is present.
const mcpDefaultIdentity = "mcp-http"

// Daemon-set request headers recording a rejected identity proof for the
// tool-call middleware. Client-supplied copies are always removed first.
const (
	mcpRejectedReasonHeader = "X-Repowire-Identity-Rejected"
	mcpRejectedClaimHeader  = "X-Repowire-Identity-Rejected-Claim"
)

// mcpDeps holds the /mcp route's config and the built SDK HTTP handler.
// Wired via WithMCP; nil -> registerMCPRoutes is a no-op.
type mcpDeps struct {
	cfg     config.MCPHTTPConfig
	handler http.Handler
}

// WithMCP builds the MCP server (tools bound to this hub + delivery) and wraps
// it in the SDK's streamable-HTTP handler. delivery may be nil in tests that
// only exercise whoami/list_peers; notify_peer/broadcast then return a tool
// error rather than panicking. Returns the hub for chaining; call before
// Routes.
func (h *Hub) WithMCP(cfg config.MCPHTTPConfig, delivery *service.PeerDelivery) *Hub {
	srv := h.newMCPServer(cfg, delivery)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return srv
	}, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
		// The same body limit as the HTTP control routes (rfcs/text-limits.md).
		MaxRequestBodyBytes: maxJSONBody,
	})

	h.mcp = &mcpDeps{cfg: cfg, handler: handler}
	return h
}

// newMCPServer is the one MCP server the daemon serves: every tool, the
// identity-proof gate and the legacy-name middleware. The agent tool manifest
// is listed from it too, so what plugins bake is what /mcp serves.
func (h *Hub) newMCPServer(cfg config.MCPHTTPConfig, delivery *service.PeerDelivery) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "repowire", Version: "0.1"}, nil)
	registerMCPTools(srv, h, delivery, cfg)
	srv.AddReceivingMiddleware(h.rejectUnprovenToolCalls, mcpalias.Hide(legacyTools))
	return srv
}

// registerMCPRoutes wires POST /mcp when the endpoint is configured+enabled.
// No-op otherwise (mirrors the other optional With*/register* pairs).
func (h *Hub) registerMCPRoutes(mux *http.ServeMux) {
	if h.mcp == nil || !h.mcp.cfg.Enabled {
		return
	}
	mux.Handle("/mcp", http.HandlerFunc(h.handleMCP))
}

// handleMCP enforces the HTTP-level auth policy, then hands off to the SDK's
// streamable-HTTP handler for JSON-RPC decoding/dispatch.
func (h *Hub) handleMCP(w http.ResponseWriter, r *http.Request) {
	if !h.mcpAuthorized(r) {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	h.validateMCPIdentity(r)
	h.mcp.handler.ServeHTTP(w, r)
}

// validateMCPIdentity canonicalizes a proven X-Repowire-Peer claim to its
// peer_id. An unproven claim is dropped (the caller is mcp-http by design); a
// failed proof, or the shim's report (X-Repowire-Identity-Problem) that its
// certificate failed, is dropped and recorded for rejectUnprovenToolCalls, so
// initialize and tools/list still work while every tool call fails loudly.
func (h *Hub) validateMCPIdentity(r *http.Request) {
	r.Header.Del(mcpRejectedReasonHeader)
	r.Header.Del(mcpRejectedClaimHeader)
	claimed := r.Header.Get("X-Repowire-Peer")
	proof := r.Header.Get("X-Repowire-Identity-Proof")
	problem := r.Header.Get("X-Repowire-Identity-Problem")
	r.Header.Del("X-Repowire-Peer")
	r.Header.Del("X-Repowire-Identity-Proof")
	r.Header.Del("X-Repowire-Identity-Problem")
	if claimed == "" || (proof == "" && problem == "") {
		return
	}
	reason := "store_unavailable"
	peer, _ := h.reg.ResolvePeer(claimed, nil)
	switch {
	case proof == "":
		// The shim holds this peer's certificate but could neither validate
		// nor renew it; only its two reasons are passed through.
		reason = "invalid"
		if problem == "expired" {
			reason = "expired"
		}
	case h.store == nil:
	case peer == nil:
		reason = "peer_not_registered"
	default:
		var err error
		if reason, err = h.store.MCPIdentityProofProblem(r.Context(), proof, string(peer.PeerID)); err != nil {
			reason = "lookup_failed"
		}
	}
	if reason != "" {
		r.Header.Set(mcpRejectedReasonHeader, reason)
		r.Header.Set(mcpRejectedClaimHeader, claimed)
		return
	}
	// Canonicalize display-name claims before the tool layer sees them.
	peerID := string(peer.PeerID)
	r.Header.Set("X-Repowire-Peer", peerID)
	_, _ = h.reg.TouchLastSeen(r.Context(), peerID, nil)
}

// rejectUnprovenToolCalls fails a tools/call whose identity proof was
// rejected, naming the reason, instead of running it as mcp-http (which would
// misattribute sends and break self-scoped tools). Each rejection is journaled.
func (h *Hub) rejectUnprovenToolCalls(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if method != "tools/call" {
			return next(ctx, method, req)
		}
		var header http.Header
		if extra := req.GetExtra(); extra != nil {
			header = extra.Header
		}
		reason := header.Get(mcpRejectedReasonHeader)
		if reason == "" {
			return next(ctx, method, req)
		}
		claimed, tool := header.Get(mcpRejectedClaimHeader), ""
		if call, ok := req.(*mcp.CallToolRequest); ok && call.Params != nil {
			tool = call.Params.Name
		}
		h.reg.AddEvent(ctx, "mcp_identity_proof_rejected", map[string]any{"claimed_peer": claimed, "reason": reason, "tool": tool})
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf(
			"repowire identity proof for %s was rejected (%s); %s was not run. "+
				"A Codex thread renews its proof at its next turn; a restarted session registers a fresh one.",
			claimed, reason, tool)}}}, nil
	}
}

// mcpAuthorized enforces the /mcp auth policy. RequireAuth demands a bearer
// token matching h.authToken (fail closed if authToken is unset — a
// RequireAuth=true daemon with no configured token is a misconfiguration, not
// an open door). Otherwise the request is allowed only when
// AllowUnauthenticatedLocalhost is set AND the caller is loopback (isLocalhost,
// shared with the lifecycle-hook routes).
func (h *Hub) mcpAuthorized(r *http.Request) bool {
	cfg := h.mcp.cfg
	if cfg.Bind == "localhost-only" && !isLocalhost(r) {
		return false
	}
	if cfg.RequireAuth {
		if h.authToken == "" {
			return false
		}
		const prefix = "Bearer "
		got := r.Header.Get("Authorization")
		if !strings.HasPrefix(got, prefix) {
			return false
		}
		token := strings.TrimPrefix(got, prefix)
		return subtle.ConstantTimeCompare([]byte(token), []byte(h.authToken)) == 1
	}
	return cfg.AllowUnauthenticatedLocalhost && isLocalhost(r)
}

// callerIdentity reads X-Repowire-Peer off the per-request headers the SDK
// attaches to CallToolRequest.Extra, falling back to the mcp-http daemon
// identity when absent (Python parity — see the package doc above).
func callerIdentity(req *mcp.CallToolRequest) string {
	if req != nil && req.Extra != nil && req.Extra.Header != nil {
		if v := req.Extra.Header.Get("X-Repowire-Peer"); v != "" {
			return v
		}
	}
	return mcpDefaultIdentity
}

// textResult wraps a single text block as a successful CallToolResult.
func textResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// ---- tool argument shapes ---------------------------------------------------

type mcpListPeersArgs struct {
	ShowOffline   bool   `json:"show_offline,omitempty" jsonschema:"Include offline peers"`
	IncludeSelf   bool   `json:"include_self,omitempty" jsonschema:"Include the calling peer"`
	Circle        string `json:"circle,omitempty" jsonschema:"Circle name or * for mesh-wide"`
	IncludeHidden bool   `json:"include_hidden,omitempty" jsonschema:"Include peers hidden from the default view: ones that cannot receive direct input, runtime-internal (system) threads, and sub-agents whose parent is offline"`
	Source        string `json:"source,omitempty" jsonschema:"Only peers from this source: hook, codex-app-server, or unknown"`
}

type mcpPeersArgs struct {
	ShowOffline   bool   `json:"show_offline,omitempty" jsonschema:"Include offline agents"`
	Circle        string `json:"circle,omitempty" jsonschema:"Circle name, or * for every circle"`
	IncludeHidden bool   `json:"include_hidden,omitempty" jsonschema:"Include agents hidden by default: ones that cannot take direct input, runtime-internal threads, and sub-agents whose parent is offline"`
}

type mcpNotifyPeerArgs struct {
	PeerName    string           `json:"peer_name" jsonschema:"Target peer display_name or peer_id"`
	Message     string           `json:"message" jsonschema:"Message text to deliver"`
	Circle      string           `json:"circle,omitempty" jsonschema:"Optional circle scope for resolving peer_name"`
	Attachments []map[string]any `json:"attachments,omitempty"`
	// CorrelationID threads a progress update under the human's ask (#477).
	CorrelationID string `json:"correlation_id,omitempty" jsonschema:"An open ask between you and the human that this message reports progress on: the human sees it in that ask's thread. It does not answer or close the ask; ack does that. Only for a message to the human."`
	InReplyTo     string `json:"in_reply_to,omitempty" jsonschema:"The message this replies to, by id (a message_id such as msg-..., or an ask's correlation_id). Shown as a reply link."`
}

type mcpBroadcastArgs struct {
	Message string `json:"message" jsonschema:"Message text to broadcast"`
}

// registerMCPTools installs the complete MCP tool set onto srv. Read and
// messaging tools are always present; lifecycle/admin tools enforce the
// configured dangerous-tool gate in their handlers.
func registerMCPTools(srv *mcp.Server, h *Hub, delivery *service.PeerDelivery, cfg config.MCPHTTPConfig) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "whoami",
		Description: "Return the caller's own peer identity (peer_id, display_name, circle, backend, status).",
	}, func(_ context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		return h.mcpWhoami(callerIdentity(req)), nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "peers",
		Description: "List the agents you can reach, one row each (name, role, status, path, description). The first line is you. Online agents in your circle by default.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args mcpPeersArgs) (*mcp.CallToolResult, any, error) {
		caller := callerIdentity(req)
		list := h.mcpListPeersText(ctx, mcpListPeersArgs{ShowOffline: args.ShowOffline, Circle: args.Circle, IncludeHidden: args.IncludeHidden}, caller)
		return textResult(h.youLine(caller) + "\n" + list), nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "list_peers",
		Description: "List peers in the mesh, optionally filtered by status, circle, or backend.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args mcpListPeersArgs) (*mcp.CallToolResult, any, error) {
		return textResult(h.mcpListPeersText(ctx, args, callerIdentity(req))), nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "notify_peer",
		Description: "Deprecated: use send. Send a necessary fire-and-forget update to one peer. Do not notify peers reflexively; they may be occupied.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args mcpNotifyPeerArgs) (*mcp.CallToolResult, any, error) {
		res, err := h.mcpNotifyPeer(ctx, delivery, args, callerIdentity(req))
		return res, nil, err
	})

	registerMCPParityTools(srv, h, cfg)
	registerMCPMailTools(srv, h, delivery)
	registerWireTools(srv, h)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "broadcast",
		Description: "Deprecated: use send with to=\"*\". Broadcast only an announcement that materially affects every eligible peer in the caller's circle.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args mcpBroadcastArgs) (*mcp.CallToolResult, any, error) {
		res, err := h.mcpBroadcast(ctx, delivery, args, callerIdentity(req))
		return res, nil, err
	})
}

// ---- tool implementations ---------------------------------------------------

// mcpWhoami resolves the caller's identity via the registry (the same lookup
// GET /peers/{identifier} uses). An unresolved identity (including the default
// mcp-http synthetic caller, which has no registry entry) is not an error —
// it reports the bare identity instead, mirroring Python's HTTP-MCP default
// caller shape (name/circle/role, no peer_id) rather than failing the call.
func (h *Hub) mcpWhoami(fromPeer string) *mcp.CallToolResult {
	if p, err := h.reg.GetPeerByName(fromPeer, nil); err == nil && p != nil {
		return textResult(h.mcpPeerTSV([]*proto.Peer{p}))
	}
	return textResult(fmt.Sprintf("display_name=%s circle=global backend=mcp-http status=unregistered", fromPeer))
}

// mcpListPeers mirrors h.listPeers' status/circle/backend filters (see
// routes_peer_read.go), rendered as a compact one-line-per-peer text block
// instead of the JSON PeersResponse.
func (h *Hub) mcpListPeersText(ctx context.Context, args mcpListPeersArgs, caller string) string {
	h.reg.LazyRepair(ctx)
	peers := h.reg.GetAllPeers()
	me, _ := h.reg.ResolvePeer(caller, nil)
	if !args.ShowOffline {
		peers = filterPeers(peers, func(p *proto.Peer) bool {
			return p.Status == proto.StatusOnline || p.Status == proto.StatusBusy
		})
	}
	effectiveCircle := args.Circle
	if effectiveCircle == "" && me != nil && me.Role != proto.RoleOrchestrator {
		effectiveCircle = me.Circle
	}
	if effectiveCircle != "" && effectiveCircle != "*" {
		peers = filterPeers(peers, func(p *proto.Peer) bool {
			return p.Circle == effectiveCircle || p.Role.BypassesCircles()
		})
	}
	if !args.IncludeSelf && me != nil {
		peers = filterPeers(peers, func(p *proto.Peer) bool {
			return p.PeerID != me.PeerID
		})
	}
	// A routing view lists peers someone can send work to; the rest are
	// hidden unless asked. Independent of show_offline and circle scope.
	if !args.IncludeHidden {
		peers = filterPeers(peers, h.listedByDefault)
	}
	if args.Source != "" {
		peers = filterPeers(peers, func(p *proto.Peer) bool {
			return string(p.Provenance.Normalized().Source) == args.Source
		})
	}
	text := h.mcpPeerTSV(peers)
	// Peers on the owner's other machines share only the caller's own shared
	// circle; "*" and other circles stay local.
	if h.remote != nil && me != nil && effectiveCircle == me.Circle && proto.SharedCircle(me.Circle) && !me.Role.BypassesCircles() && args.Source == "" {
		_, from, _ := h.remoteCaller(caller, false, false)
		text += remotePeerTSV(h.discoverRemote(ctx, from))
	}
	text += reservedCircleNote(h.remote != nil, effectiveCircle)
	return text
}

// youLine is the first line of peers: who the caller is on the mesh.
func (h *Hub) youLine(caller string) string {
	if p, err := h.reg.ResolvePeer(caller, nil); err == nil && p != nil {
		return fmt.Sprintf("# you: %s (%s), circle %s", p.DisplayName, p.PeerID, p.Circle)
	}
	return fmt.Sprintf("# you: %s (not registered on the mesh)", caller)
}

// reservedCircleNote says, under a listing of a reserved circle while
// circles span machines, why no other machine's agents are in it
// (rfcs/machines.md). It follows the rows, as # partial does, so readers
// that take the first line as the header keep working.
func reservedCircleNote(crossMachine bool, circle string) string {
	if !crossMachine || circle == "" || circle == "*" || proto.SharedCircle(circle) {
		return ""
	}
	return "\n# circle " + circle + " is local only: its agents don't share it with your other machines. Name the tmux session to share it (tmux rename-session team)."
}

// remotePeerTSV renders remote peers in mcpPeerTSV's columns, addressed as
// name@machine and peer_id@machine, then a partial line when discovery could
// not include every machine.
func remotePeerTSV(listing remoteListing) string {
	var b strings.Builder
	for _, row := range listing.rows {
		p := row.peer
		fmt.Fprintf(&b, "\n%s@%s\t%s@%s\t%s\t%s\tagent\t%s\t\t%s\t%s\t%s\t\t\t\tremote\t\ttrue\t\t",
			p.PeerID, row.machine, p.DisplayName, row.machine, p.Project, p.Circle, p.Status, row.machine, p.Description, p.Backend)
	}
	if len(listing.partial) > 0 {
		b.WriteString("\n# partial: " + strings.Join(listing.partial, ", "))
	}
	return b.String()
}

// mcpPeerTSV appends the provenance columns after the historical thirteen so
// positional consumers keep their indices.
func (h *Hub) mcpPeerTSV(peers []*proto.Peer) string {
	var b strings.Builder
	b.WriteString("peer_id\tname\tproject\tcircle\trole\tstatus\tpath\tmachine\tdescription\tbackend\tlast_seen\tturn_state\tmodel\tsource\tinitiator\taddressable\tparent_peer_id\tnickname")
	for _, p := range peers {
		project, _ := p.Metadata["project"].(string)
		nickname, _ := p.Metadata["agent_nickname"].(string)
		lastSeen, model, parent := "", "", ""
		if p.LastSeen != nil {
			lastSeen = p.LastSeen.Format(time.RFC3339Nano)
		}
		if p.Model != nil {
			model = *p.Model
		}
		if id := h.parentPeerID(p); id != nil {
			parent = string(*id)
		}
		prov := p.Provenance.Normalized()
		fmt.Fprintf(&b, "\n%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%t\t%s\t%s",
			p.PeerID, p.DisplayName, project, p.Circle, p.Role, p.Status, p.Path, p.Machine, p.Description, p.Backend, lastSeen, p.TurnState, model, prov.Source, prov.Initiator, prov.Addressable, parent, nickname)
	}
	return b.String()
}

// mcpNotifyPeer dispatches to service.PeerDelivery.Notify. A non-nil error
// return is auto-packed into an isError CallToolResult by the AddTool wrapper
// (see toolForErr in the SDK) — no manual CallToolResult.SetError needed here.
func (h *Hub) mcpNotifyPeer(ctx context.Context, delivery *service.PeerDelivery, args mcpNotifyPeerArgs, fromPeer string) (*mcp.CallToolResult, error) {
	sent, result, err := h.notifyOne(ctx, delivery, args, fromPeer)
	if err != nil {
		return nil, err
	}
	if sent.remote {
		return textResult(fmt.Sprintf("%s delivery_state=%s", sent.DeliveryID, sent.State)), nil
	}
	out := notifyToolResult(sent.DeliveryID, result, args.CorrelationID)
	if sent.Note != "" {
		// As the mail verbs report it (mailLine).
		out += " note: " + sent.Note
	}
	return textResult(out), nil
}

// notifyOne sends one notify, to a peer here, on another machine, or the
// human: notify_peer's operation, shared with the mail verbs.
func (h *Hub) notifyOne(ctx context.Context, delivery *service.PeerDelivery, args mcpNotifyPeerArgs, fromPeer string) (MailDelivery, service.NotifyResult, error) {
	if err := service.CheckMessage(args.Message); err != nil {
		return MailDelivery{}, service.NotifyResult{}, err
	}
	if args.PeerName == "" || args.Message == "" {
		return MailDelivery{}, service.NotifyResult{}, fmt.Errorf("peer_name and message are required")
	}
	to := args.PeerName
	args.PeerName = h.localAddress(args.PeerName)
	if err := service.CheckInReplyTo(args.InReplyTo); err != nil {
		return MailDelivery{}, service.NotifyResult{}, err
	}
	if delivery == nil {
		return MailDelivery{}, service.NotifyResult{}, fmt.Errorf("notify_peer is not wired (no delivery service configured)")
	}
	handled, id, state, kept, err := h.notifyAddress(ctx, fromPeer, args.PeerName, args.Message, args.Attachments, args.CorrelationID, args.InReplyTo)
	if handled {
		if err != nil {
			return MailDelivery{}, service.NotifyResult{}, err
		}
		return MailDelivery{To: to, DeliveryID: id, State: state, remote: true}, service.NotifyResult{}, nil
	}
	params := service.NotifyParams{
		FromPeer:    fromPeer,
		ToPeer:      args.PeerName,
		Text:        args.Message,
		Circle:      h.mcpSendCircle(fromPeer, args.Circle),
		Attachments: args.Attachments,
		ThreadID:    args.CorrelationID,
		InReplyTo:   args.InReplyTo,
	}
	var result service.NotifyResult
	var deliveryID string
	if h.messaging != nil {
		// Same traced path as HTTP /notify, so an MCP notify leaves a ledger
		// trail (it used to leave none).
		result, deliveryID, err = h.messaging.notifyTraced(ctx, params)
	} else {
		deliveryID = service.NewNotifyDeliveryID()
		params.DeliveryID = deliveryID
		result, err = delivery.Notify(ctx, params)
	}
	if err != nil {
		return MailDelivery{}, service.NotifyResult{}, fmt.Errorf("notify failed: %w", err)
	}
	sent := MailDelivery{To: to, DeliveryID: deliveryID, MessageID: result.MessageID, State: result.DeliveryState}
	if result.Refused() {
		detail, _ := result.HookDelivery["detail"].(string)
		sent.Note = firstNonempty(detail, "the session refused it") + "; it stays unread in their inbox"
	}
	if result.Inbox != nil {
		sent.InboxItem = result.Inbox.ItemID
	}
	if kept != "" {
		sent.Note = kept
	}
	return sent, result, nil
}

// notifyToolResult is the delivery id, plus the inbox receipt when the
// recipient is the human peer, and the thread when one was requested:
// thread=none says the ask did not qualify and the message went unthreaded.
func notifyToolResult(deliveryID string, result service.NotifyResult, thread string) string {
	if result.Inbox == nil {
		return deliveryID
	}
	out := fmt.Sprintf("%s inbox_item=%s surfaces=%s", deliveryID, result.Inbox.ItemID, surfaceList(result.Inbox.Surfaces))
	if thread != "" {
		out += " thread=" + firstNonempty(result.Inbox.Thread, "none")
	}
	return out
}

func surfaceList(surfaces []string) string {
	if len(surfaces) == 0 {
		return "none"
	}
	return strings.Join(surfaces, ",")
}

func (h *Hub) mcpSendCircle(caller, requested string) *string {
	if requested != "" {
		return &requested
	}
	if peer, _ := h.reg.ResolvePeer(caller, nil); peer != nil && peer.Circle != "" {
		return &peer.Circle
	}
	return nil
}

// mcpBroadcast dispatches to service.PeerDelivery.Broadcast, then to peers
// in the caller's shared circle on the owner's other machines.
func (h *Hub) mcpBroadcast(ctx context.Context, delivery *service.PeerDelivery, args mcpBroadcastArgs, fromPeer string) (*mcp.CallToolResult, error) {
	if err := service.CheckMessage(args.Message); err != nil {
		return nil, err
	}
	if args.Message == "" {
		return nil, fmt.Errorf("message is required")
	}
	if delivery == nil {
		return nil, fmt.Errorf("broadcast is not wired (no delivery service configured)")
	}
	sent, failed := delivery.Broadcast(ctx, fromPeer, args.Message, nil, false)
	text := fmt.Sprintf("sent=%d failed=%d", len(sent), len(failed))
	if remote := h.broadcastAcross(ctx, fromPeer, args.Message); remote != nil {
		text += remote.String()
	}
	return textResult(text), nil
}
