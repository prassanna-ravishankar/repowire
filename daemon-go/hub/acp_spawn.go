package hub

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// WithACPPeers plugs in the runtimes the daemon runs over ACP (agy): they
// spawn through acp, receive deliveries through it, and stop through it. Call
// after WithSpawn and WithAskLifecycle, before Routes.
func (h *Hub) WithACPPeers(plug *service.ACPPeers) *Hub {
	h.acp = plug
	h.delivering.Plug(plug.Transport())
	// Mail that waited while the agent's prompt queue was full goes once it
	// empties.
	plug.OnDrained(func(id proto.PeerID) {
		if p, ok := h.reg.GetPeer(id); ok {
			h.replayVia(context.Background(), plug.Transport(), id, p.DisplayName)
		}
	})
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
		SessionID: req.SessionID,
	})
	var owned *service.ACPSessionOwnedError
	var elsewhere *service.ACPSessionCWDError
	var otherCircle *service.ACPSessionCircleError
	switch {
	case errors.Is(err, service.ErrACPSessionNotFound):
		return SpawnResponse{}, &service.SpawnError{Status: http.StatusNotFound, Detail: map[string]any{"error": "session_not_found", "backend": string(backend), "session_id": req.SessionID, "hint": err.Error()}}
	case errors.As(err, &owned):
		detail := map[string]any{"error": "session_owned", "backend": string(backend), "session_id": req.SessionID, "hint": err.Error()}
		if owned.Peer != "" {
			detail["peer_id"] = string(owned.Peer)
		}
		return SpawnResponse{}, &service.SpawnError{Status: http.StatusConflict, Detail: detail}
	case errors.As(err, &otherCircle):
		return SpawnResponse{}, &service.SpawnError{Status: http.StatusConflict, Detail: map[string]any{"error": "session_circle_mismatch", "backend": string(backend), "session_id": req.SessionID, "peer_id": string(otherCircle.Peer), "circle": otherCircle.Circle, "hint": err.Error()}}
	case errors.As(err, &elsewhere):
		return SpawnResponse{}, &service.SpawnError{Status: http.StatusUnprocessableEntity, Detail: map[string]any{"error": "session_cwd_mismatch", "backend": string(backend), "session_id": req.SessionID, "cwd": elsewhere.CWD, "hint": err.Error()}}
	}
	if errors.Is(err, service.ErrACPSignIn) {
		return SpawnResponse{}, &service.SpawnError{Status: http.StatusConflict, Detail: map[string]any{"error": "sign_in_required", "backend": string(backend), "hint": err.Error()}}
	}
	if err != nil {
		return SpawnResponse{}, &service.SpawnError{Status: http.StatusBadGateway, Detail: map[string]any{"error": "acp_start_failed", "backend": string(backend), "hint": err.Error()}}
	}
	// A re-adopted conversation is its lost peer back: mail queued for it
	// while it was away comes first, as on a restart (empty for a new peer).
	h.replayToACP(ctx, spawned.PeerID, spawned.DisplayName)
	id := string(spawned.PeerID)
	resp := SpawnResponse{OK: true, DisplayName: string(spawned.DisplayName), PeerID: &id, RegistrationState: "registered", Warnings: []string{}}
	if req.SessionID != "" {
		// ACP cannot tell whether the conversation is still open elsewhere.
		resp.Warnings = append(resp.Warnings, "if this conversation is still open in "+string(backend)+" (a terminal or the app), close it there: two clients writing one conversation conflict")
	}
	if req.Message == nil || *req.Message == "" {
		return resp, nil
	}
	from := req.FromPeer
	if from == "" {
		from = mcpDefaultIdentity
	}
	// Mail the replay could not hand over yet (more than the agent's prompt
	// queue holds) still comes first: the opening message queues behind it.
	behind := false
	if h.store != nil {
		left, err := h.store.ListDeliveries(ctx, id, 1, time.Time{})
		behind = err == nil && len(left) > 0
	}
	res, err := h.ask.delivery.Notify(ctx, service.NotifyParams{FromPeer: from, ToPeer: id, Text: *req.Message, BypassCircle: true, SkipSeedGate: true, QueueBehind: behind})
	if err == nil && behind && res.DeliveryState == "queued" {
		// The backlog may have drained between the check and the queue
		// write, its last callback finding nothing: replay now, so the
		// opening message never waits for an unrelated turn.
		h.replayToACP(ctx, spawned.PeerID, spawned.DisplayName)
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
	if err := h.acpCommandCurrent(ad.Spawn); err != nil {
		h.acp.Abandon(ctx, ad, "spawn_command_changed")
		return fail(err)
	}
	cfg, err := h.spawn.svc.PrepareReadopt(service.SpawnConfig{Path: ad.Spawn.Path, Circle: ad.Spawn.Circle, Backend: ad.Spawn.Backend, Command: ad.Spawn.Command, Role: ad.Spawn.Role})
	if err != nil {
		h.acp.Abandon(ctx, ad, "spawn_refused")
		return fail(err)
	}
	ad.Spawn.Path, ad.Spawn.Env = cfg.Path, cfg.Env
	spawned, err := h.acp.Adopt(ctx, ad)
	if err != nil {
		return fail(err)
	}
	h.reg.AddEvent(ctx, "acp_peer_adopted", map[string]any{"peer_id": string(spawned.PeerID), "runtime_session_id": spawned.SessionID})
	h.replayToACP(ctx, spawned.PeerID, spawned.DisplayName)
	return spawned, nil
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

// replayToACP hands an ACP peer that is back the mail queued for it while it
// was away, as a WebSocket connect does (flushQueuedDeliveries). The plug
// takes a frame by queueing it as a prompt, so a row is deleted once taken;
// one refused (a full prompt queue) stays, with the rest, for the next time.
func (h *Hub) replayToACP(ctx context.Context, id proto.PeerID, name proto.DisplayName) {
	h.replayVia(ctx, h.acp.Transport(), id, name)
}

// replayVia is replayToACP through a given plug's transport: a plug's own
// drain callback names itself, never reading h.acp.
func (h *Hub) replayVia(ctx context.Context, transport service.PeerTransport, id proto.PeerID, name proto.DisplayName) {
	if h.store == nil {
		return
	}
	unlock := h.lockQueue(id)
	defer unlock()
	if h.replayGate(ctx, id, "acp_replay") {
		return
	}
	// A page at a time; a full prompt queue stops it. Each time the agent's
	// prompt queue empties, the plug calls back (OnDrained) and the next
	// page goes, so a backlog larger than a page or the prompt queue drains
	// in turn. A page that handed the agent nothing (every row settled and
	// dropped) is followed by the next one at once: no turn will call back.
	// A row passed over and left in place (a kind with no frame) is not
	// looked at again, so the loop ends.
	seen := map[string]bool{}
	for {
		pending, err := h.store.ListDeliveries(ctx, string(id), defaultQueueMax, time.Time{})
		if err != nil {
			log.Printf("acp: replay list for %s: %v", id, err)
			return
		}
		sent, fresh := 0, 0
		for _, d := range pending {
			if seen[d.DeliveryID] {
				continue
			}
			seen[d.DeliveryID] = true
			fresh++
			frame, ok := h.queuedFrame(ctx, id, name, d)
			if !ok {
				continue
			}
			if h.replayGate(ctx, id, "acp_replay") {
				return
			}
			ack, err := transport.SendAndWaitDeliveryAck(ctx, id, frame, 0)
			if err != nil || service.ReceiptFailed(ack) {
				log.Printf("acp: replay of %s %s to %s stopped: %v %v", d.Kind, d.DeliveryID, id, err, ack)
				return
			}
			recordDeliveryOutcome(ctx, h.deliveryTraces, d.DeliveryID, string(d.Kind), string(id), derefString(d.FromPeerID), "acp_replay", ack)
			if _, err := h.store.DeleteDelivery(ctx, d.DeliveryID); err != nil {
				log.Printf("acp: delete replayed %s for %s: %v", d.DeliveryID, id, err)
			}
			h.queuedDelivered(ctx, d)
			sent++
		}
		if sent > 0 || fresh == 0 {
			return
		}
	}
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
	result.Outcome, result.Stage, result.NewPeerID = restartOutcomeRestarted, restartStageRegister, string(spawned.PeerID)
	run := &restartRun{result: result, cancel: func() {}, done: make(chan struct{})}
	close(run.done)
	h.spawn.restarts.start(p.PeerID, run) // what lastRestart shows
	h.restartEvent(ctx, "peer_restart_restarted", result, nil)
	h.replayToACP(ctx, spawned.PeerID, spawned.DisplayName)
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
