package hub

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// WithACPPeers plugs in the runtimes the daemon runs over ACP (agy): they
// spawn through acp, receive deliveries through it, and stop through it. Call
// after WithSpawn and WithAskLifecycle, before Routes.
func (h *Hub) WithACPPeers(plug *service.ACPPeers) *Hub {
	// The peer's inbox gates on addressability before each take, as a
	// replay does, and renders a row as a replay would.
	h.acp = plug.WithInbox(func(ctx context.Context, id proto.PeerID) bool { return h.replayGate(ctx, id, "acp_inbox") }, h.queuedFrame, h.queuedDelivered).
		WithVet(h.vetACP)
	if h.ask != nil && h.ask.delivery != nil {
		h.ask.delivery.WithQueuedHook(plug.Wake) // a row queued while it starts still wakes it
	}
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
		Backend: backend, Command: command, Profile: derefString(req.Profile), Path: cfg.Path, Circle: cfg.Circle, Role: req.Role, Machine: h.spawn.selfMachine, Env: cfg.Env,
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
	if err == nil && res.Queued() {
		// In the agent's inbox, its first prompt once the session is up.
		resp.SeedState = "queued"
		h.reg.SeedDescription(ctx, spawned.PeerID, taskLine(*req.Message))
		return resp, nil
	}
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

// AdoptACPPeers takes back the ACP sessions this daemon ran when it last
// stopped (#1165). Each is checked against today's spawn config, loaded in a
// new agent under its peer_id, and handed the mail queued for it meanwhile.
// One that cannot come back is journaled and marked lost.
func (h *Hub) AdoptACPPeers(ctx context.Context) {
	if h.acp == nil || h.spawn == nil || h.spawn.svc == nil {
		return
	}
	adoptable, err := h.acp.Adoptable(ctx, h.spawn.selfMachine)
	if err != nil {
		log.Printf("acp: list sessions to take back: %v", err)
		return
	}
	for _, ad := range adoptable {
		if _, err := h.adoptACP(ctx, ad); err != nil {
			log.Printf("acp: take back %s: %v", ad.PeerID, err)
		}
	}
}

func (h *Hub) adoptACP(ctx context.Context, ad service.ACPAdoption) (service.ACPSpawned, error) {
	fail := func(err error) (service.ACPSpawned, error) {
		h.reg.AddEvent(ctx, "acp_adopt_failed", map[string]any{"peer_id": string(ad.PeerID), "runtime_session_id": ad.SessionID, "detail": err.Error()})
		return service.ACPSpawned{}, err
	}
	ad, refused, err := h.vetACP(ctx, ad)
	if err != nil {
		h.acp.Abandon(ctx, ad, refused)
		return fail(err)
	}
	spawned, err := h.acp.Adopt(ctx, ad)
	if err != nil {
		return fail(err)
	}
	h.reg.AddEvent(ctx, "acp_peer_adopted", map[string]any{"peer_id": string(spawned.PeerID), "runtime_session_id": spawned.SessionID})
	return spawned, nil
}

// vetACP is the plug's ACPVet: the session's command must still be what
// today's config resolves to, and its path one spawns may use. Read only.
func (h *Hub) vetACP(_ context.Context, ad service.ACPAdoption) (service.ACPAdoption, string, error) {
	if err := h.acpCommandCurrent(ad.Spawn); err != nil {
		return ad, "spawn_command_changed", err
	}
	if h.spawn == nil || h.spawn.svc == nil {
		return ad, "spawn_refused", errors.New("spawning is not enabled")
	}
	cfg, err := h.spawn.svc.PrepareReadopt(service.SpawnConfig{Path: ad.Spawn.Path, Circle: ad.Spawn.Circle, Backend: ad.Spawn.Backend, Command: ad.Spawn.Command, Role: ad.Spawn.Role})
	if err != nil {
		return ad, "spawn_refused", err
	}
	ad.Spawn.Path, ad.Spawn.Env = cfg.Path, cfg.Env
	return ad, "", nil
}

// acpCommandCurrent reports whether s.Command is still what today's
// daemon.spawn.commands (and its profile) resolve to, byte for byte. A
// session started under another command, say the bypass template before the
// user configured plain agy, is never taken back with the older one.
func (h *Hub) acpCommandCurrent(s service.ACPSpawn) error {
	var profile *string
	if s.Profile != "" {
		profile = &s.Profile
	}
	today, err := h.spawn.svc.ResolveCommand(s.Backend, profile)
	if err != nil {
		return fmt.Errorf("spawn_command_changed: %s no longer resolves: %w", s.Backend, err)
	}
	if today != s.Command {
		return fmt.Errorf("spawn_command_changed: it ran %q, and daemon.spawn.commands now says %q; spawn it again", s.Command, today)
	}
	return nil
}

// restartACP restarts an ACP peer in place: its agent process ends and a new
// one loads the same session (session/load) under the same peer_id, with the
// command it ran. There is no pane, so none of the pane stages apply, and it
// finishes before it answers.
func (h *Hub) restartACP(ctx context.Context, p *proto.Peer, req RestartPeerRequest) RestartResult {
	session := ""
	if id := runtimeSessionIDFromMetadata(p.Metadata); id != nil {
		session = *id
	}
	result := RestartResult{
		Outcome: restartOutcomePlanned, RestartID: newRestartID(), Stage: restartStagePrepare,
		OldPeerID: string(p.PeerID), DisplayName: string(p.DisplayName), Circle: p.Circle, Role: p.Role,
		RuntimeSessionID: session, ResumeMode: "resumed", ResumeReason: "acp session/load",
		WouldRun:  RestartLaunch{Backend: p.Backend, CWD: p.Path, ResumeID: session},
		Defaulted: []string{}, Warnings: []string{}, StartedAt: nowISO(),
	}
	if !h.acp.Owns(p) && h.acp.Recovering(p.PeerID) {
		// The daemon is restarting it after a broken pipe: one load of the
		// session at a time (#1433 review).
		result.Outcome, result.FinishedAt = restartOutcomeFailed, nowISO()
		result.Failed = &RestartFailure{Stage: restartStagePrepare, Reason: "recovering", Hint: "the daemon is restarting " + string(p.DisplayName) + " after a broken pipe; try again shortly"}
		if !req.DryRun {
			h.recordFinishedRestart(p.PeerID, result)
		}
		return result
	}
	if !h.acp.Owns(p) {
		// No process here, but a binding still active (a restart after a
		// broken pipe that failed): it is taken back as the next daemon
		// would, through the same command and path checks (#1433 review).
		// A dry run checks it the same way and launches nothing.
		if ad, ok := h.acpAdoptable(ctx, p.PeerID); ok {
			if req.DryRun {
				if _, refused, err := h.vetACP(ctx, ad); err != nil {
					result.Outcome = restartOutcomeFailed
					result.Failed = &RestartFailure{Stage: restartStagePrepare, Reason: refused, Hint: err.Error()}
				}
				return result
			}
			spawned, err := h.adoptACP(ctx, ad)
			result.FinishedAt = nowISO()
			if err != nil {
				result.Outcome, result.Stage = restartOutcomeFailed, restartStageLaunch
				result.Failed = &RestartFailure{Stage: restartStageLaunch, Reason: "acp_start_failed", Hint: err.Error()}
				h.recordFinishedRestart(p.PeerID, result)
				return result
			}
			return h.acpRestarted(ctx, p, req, result, spawned)
		}
	}
	if !h.acp.Owns(p) {
		result.Outcome, result.FinishedAt = restartOutcomeFailed, nowISO()
		result.Failed = &RestartFailure{Stage: restartStagePrepare, Reason: "not_running", Hint: "this daemon is not running " + string(p.DisplayName) + "; spawn it again"}
		h.recordFinishedRestart(p.PeerID, result)
		return result
	}
	spec, _, _ := h.acp.Spec(p.PeerID)
	if err := h.acpCommandCurrent(spec); err != nil {
		result.Outcome, result.FinishedAt = restartOutcomeFailed, nowISO()
		result.Failed = &RestartFailure{Stage: restartStagePrepare, Reason: "spawn_command_changed", Hint: err.Error()}
		h.recordFinishedRestart(p.PeerID, result)
		return result
	}
	if req.DryRun {
		return result
	}
	spawned, err := h.acp.Restart(ctx, p.PeerID)
	result.FinishedAt = nowISO()
	if err != nil {
		result.Outcome, result.Stage = restartOutcomeFailed, restartStageLaunch
		result.Failed = &RestartFailure{Stage: restartStageLaunch, Reason: "acp_start_failed", Hint: err.Error()}
		h.recordFinishedRestart(p.PeerID, result)
		return result
	}
	return h.acpRestarted(ctx, p, req, result, spawned)
}

// acpRestarted records a restart that brought p back as spawned.
func (h *Hub) acpRestarted(ctx context.Context, p *proto.Peer, req RestartPeerRequest, result RestartResult, spawned service.ACPSpawned) RestartResult {
	result.Outcome, result.Stage, result.NewPeerID = restartOutcomeRestarted, restartStageRegister, string(spawned.PeerID)
	run := &restartRun{result: result, cancel: func() {}, done: make(chan struct{})}
	close(run.done)
	h.spawn.restarts.start(p.PeerID, run) // what lastRestart shows
	h.restartEvent(ctx, "peer_restart_restarted", result, nil)
	if req.Message != nil && *req.Message != "" && h.ask != nil && h.ask.delivery != nil {
		from := restartSender
		if req.FromPeer != nil && *req.FromPeer != "" {
			from = *req.FromPeer
		}
		if _, err := h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: from, ToPeer: string(spawned.PeerID), Text: *req.Message, BypassCircle: true, SkipSeedGate: true}); err != nil {
			result.Warnings = append(result.Warnings, "the message was not delivered: "+err.Error())
		}
	}
	return result
}

// acpAdoptable is id's binding that is still active, if any.
func (h *Hub) acpAdoptable(ctx context.Context, id proto.PeerID) (service.ACPAdoption, bool) {
	if h.spawn == nil {
		return service.ACPAdoption{}, false
	}
	all, err := h.acp.Adoptable(ctx, h.spawn.selfMachine)
	if err != nil {
		return service.ACPAdoption{}, false
	}
	for _, ad := range all {
		if ad.PeerID == id {
			return ad, true
		}
	}
	return service.ACPAdoption{}, false
}
