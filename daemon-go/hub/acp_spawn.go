package hub

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// WithACPPeers plugs in the runtimes the daemon runs over ACP (agy): they
// spawn through acp, receive deliveries through it, and stop through it. Call
// after WithSpawn and WithAskLifecycle, before Routes.
func (h *Hub) WithACPPeers(plug *service.ACPPeers) *Hub {
	h.acp = plug
	h.delivering.Plug(plug.Transport())
	if h.spawn != nil && h.spawn.svc != nil {
		h.spawn.svc.WithPeerContainers(plug)
	}
	return h
}

// acpBackend reports whether backend runs over ACP rather than in a pane.
func acpBackend(backend proto.AgentType) bool { return backend == proto.AgentAntigravity }

// spawnACP starts an ACP runtime as a daemon child: no pane, so the opening
// message is delivered at once, as the peer's first prompt.
func (h *Hub) spawnACP(ctx context.Context, req SpawnRequest, backend proto.AgentType, command string) (SpawnResponse, error) {
	if h.acp == nil {
		return SpawnResponse{}, &service.SpawnError{Status: http.StatusServiceUnavailable, Detail: string(backend) + " runs over ACP, which this daemon has not enabled"}
	}
	cfg, err := h.spawn.svc.PrepareDaemonOwned(service.SpawnConfig{
		Path: req.Path, Circle: req.Circle, TargetPane: req.SourcePane, Backend: backend, Command: command, Role: req.Role,
	})
	if err != nil {
		return SpawnResponse{}, err
	}
	spawned, err := h.acp.Spawn(ctx, service.ACPSpawn{
		Backend: backend, Command: command, Path: cfg.Path, Circle: cfg.Circle, Role: req.Role, Machine: h.spawn.selfMachine, Env: cfg.Env,
	})
	if errors.Is(err, service.ErrACPSignIn) {
		return SpawnResponse{}, &service.SpawnError{Status: http.StatusConflict, Detail: map[string]any{"error": "sign_in_required", "backend": string(backend), "hint": err.Error()}}
	}
	if err != nil {
		return SpawnResponse{}, &service.SpawnError{Status: http.StatusBadGateway, Detail: map[string]any{"error": "acp_start_failed", "backend": string(backend), "hint": err.Error()}}
	}
	id := string(spawned.PeerID)
	resp := SpawnResponse{OK: true, DisplayName: string(spawned.DisplayName), PeerID: &id, RegistrationState: "registered", Warnings: []string{}}
	if req.Message == nil || *req.Message == "" {
		return resp, nil
	}
	from := req.FromPeer
	if from == "" {
		from = mcpDefaultIdentity
	}
	res, err := h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: from, ToPeer: id, Text: *req.Message, BypassCircle: true, SkipSeedGate: true})
	if err != nil || res.DeliveryState != "delivered" {
		detail := res.DeliveryState
		if err != nil {
			detail = err.Error()
		}
		log.Printf("spawn: opening message for %s (%s) not delivered: %s", spawned.DisplayName, id, detail)
		resp.SeedState = "undeliverable"
		resp.Warnings = append(resp.Warnings, "the opening message was not delivered ("+detail+"); send it again")
		return resp, nil
	}
	resp.SeedState = "delivered"
	h.reg.SeedDescription(ctx, spawned.PeerID, taskLine(*req.Message))
	return resp, nil
}
