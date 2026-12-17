package service

import (
	"context"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

var workMarker = regexp.MustCompile(`\bwork-[0-9a-f]{12}`)
var attemptMarker = regexp.MustCompile(`\battempt-[0-9a-f]{12}`)

// dispatchHeader is a job_id or attempt_id line of a dispatch prompt.
var dispatchHeader = regexp.MustCompile(`(?m)^[ \t]*(?:job_id: work|attempt_id: attempt)-[0-9a-f]{12}[ \t]*$`)

// AskPreview is an ask's text as a reminder quotes it: one line, at most 150
// characters, without a dispatch prompt's job_id and attempt_id lines. Only
// the prompt's own delivery may start its fire: a reminder that quoted those
// lines could arm a fire whose prompt was never taken (#1523). An ID an ask
// names in its prose stays.
func AskPreview(text string) string {
	text = dispatchHeader.ReplaceAllString(text, "")
	body := strings.Join(strings.Fields(text), " ")
	if r := []rune(body); len(r) > 150 {
		body = string(r[:149]) + "…"
	}
	return body
}

type JobCompletion struct {
	store    *state.Store
	asks     *AskTracker
	control  *SessionControl
	reg      accessRegistry
	delivery *PeerDelivery
}

func NewJobCompletion(store *state.Store, asks *AskTracker, control *SessionControl, reg accessRegistry, delivery *PeerDelivery) *JobCompletion {
	return &JobCompletion{store: store, asks: asks, control: control, reg: reg, delivery: delivery}
}

func (c *JobCompletion) OnChatTurn(ctx context.Context, peerID proto.PeerID, role, text string) {
	if c == nil || c.store == nil || peerID == "" || text == "" {
		return
	}
	if role == "user" {
		c.arm(ctx, peerID, text)
	}
	if role == "assistant" {
		c.complete(ctx, peerID, text)
	}
}

func (c *JobCompletion) arm(ctx context.Context, peerID proto.PeerID, text string) {
	workIDs, attemptIDs := workMarker.FindAllString(text, -1), attemptMarker.FindAllString(text, -1)
	for index, workID := range workIDs {
		if index >= len(attemptIDs) {
			break
		}
		attemptID := attemptIDs[index]
		work, err := c.store.GetWork(ctx, workID)
		if err != nil || work == nil || currentWorkAttempt(work) != attemptID {
			continue
		}
		if work.AssignedPeerID != nil && *work.AssignedPeerID != string(peerID) {
			continue
		}
		if state.InterruptedByRunner(work) {
			// The daemon stopped before recording the send, but this run
			// shows the executor has the job: it resumes the attempt.
			if work.AssignedPeerID == nil {
				continue
			}
			if updated, err := c.store.ResumeInterruptedAttempt(ctx, workID, attemptID); err != nil {
				log.Printf("job completion: resume interrupted %s: %v", workID, err)
			} else if updated != nil {
				c.emit(updated, work.State)
			}
			continue
		}
		// Delivered, or deferred in its queue or inbox until this turn
		// handed the prompt over (#1447). The store arms it only if it still
		// is, on this attempt: a fire ended meanwhile stays ended (#1523).
		if updated, err := c.store.ArmAttempt(ctx, workID, attemptID); err != nil {
			log.Printf("job completion: arm %s: %v", workID, err)
		} else if updated != nil {
			c.emit(updated, work.State)
		}
	}
}

func (c *JobCompletion) complete(ctx context.Context, peerID proto.PeerID, text string) {
	running := "running"
	works, err := c.store.ListWork(ctx, state.WorkFilter{State: &running})
	if err != nil {
		log.Printf("job completion: list running: %v", err)
		return
	}
	for _, work := range works {
		if work.AssignedPeerID == nil || *work.AssignedPeerID != string(peerID) || work.Phase == nil || *work.Phase != "turn_started" {
			continue
		}
		attemptID := currentWorkAttempt(work)
		if attemptID == "" {
			continue
		}
		status, phase := "completed", "completed"
		if _, err := c.store.UpdateAttempt(ctx, work.WorkID, attemptID, state.AttemptUpdate{Status: &status, Phase: &phase}); err != nil {
			continue
		}
		reason := "turn_complete"
		summary := text
		if len(summary) > 2000 {
			summary = summary[:2000]
		}
		message := text
		if len(message) > 65536 {
			message = message[:65536]
		}
		updated, err := c.store.UpdateWorkState(ctx, work.WorkID, state.WorkUpdate{State: "completed", StateReason: &reason, Phase: &phase, ResultSummary: &summary, ResultData: map[string]any{"final_message": message}, AttemptID: &attemptID})
		if err != nil || updated == nil {
			continue
		}
		if c.asks != nil && updated.CorrelationID != nil {
			_, _ = c.asks.Close(ctx, *updated.CorrelationID, "fire_completed")
		}
		c.emit(updated, "running")
		if c.control != nil {
			if _, err := c.control.ReleaseExecutorForWork(ctx, updated, "completed"); err != nil {
				log.Printf("job completion: release %s: %v", updated.WorkID, err)
			}
		}
		c.notifyOwner(ctx, updated)
	}
}

// OnPeerTerminalOffline fails active work whose assigned executor is
// conclusively gone. A transport-only disconnect is intentionally excluded:
// the same peer identity may reconnect and finish the turn.
func (c *JobCompletion) OnPeerTerminalOffline(peerID proto.PeerID, detail string) {
	if c == nil || c.store == nil || peerID == "" {
		return
	}
	ctx := context.Background()
	for _, activeState := range []string{"deferred", "delivered", "running"} {
		works, err := c.store.ListWork(ctx, state.WorkFilter{State: &activeState})
		if err != nil {
			log.Printf("job completion: list %s after terminal offline: %v", activeState, err)
			continue
		}
		for _, work := range works {
			if work.AssignedPeerID == nil || *work.AssignedPeerID != string(peerID) {
				continue
			}
			attemptID := currentWorkAttempt(work)
			if attemptID == "" {
				continue
			}
			errorData := map[string]any{
				"reason":  "executor_died",
				"detail":  detail,
				"peer_id": peerID,
			}
			status, phase := "failed", "executor_died"
			if _, err := c.store.UpdateAttempt(ctx, work.WorkID, attemptID, state.AttemptUpdate{
				Status: &status,
				Phase:  &phase,
				Error:  errorData,
			}); err != nil {
				log.Printf("job completion: fail attempt %s/%s: %v", work.WorkID, attemptID, err)
				continue
			}
			reason := "executor_died"
			updated, err := c.store.UpdateWorkState(ctx, work.WorkID, state.WorkUpdate{
				State:       "failed",
				StateReason: &reason,
				Phase:       &phase,
				Error:       errorData,
				AttemptID:   &attemptID,
			})
			if err != nil || updated == nil {
				log.Printf("job completion: fail work %s after terminal offline: %v", work.WorkID, err)
				continue
			}
			if c.asks != nil && updated.CorrelationID != nil {
				_, _ = c.asks.Close(ctx, *updated.CorrelationID, "executor_died")
			}
			c.emit(updated, activeState)
			if c.control != nil {
				if _, err := c.control.ReleaseExecutorForWork(ctx, updated, "executor_died"); err != nil {
					log.Printf("job completion: release failed work %s: %v", updated.WorkID, err)
				}
			}
			c.notifyOwner(ctx, updated)
		}
	}
}

// ExpireOverdue ends every job whose deadline_at is at or before now and that
// is not yet terminal (#457): its current attempt and the work become
// expired with deadline_exceeded, its dispatch ask closes, its executor is
// released and its owner is told, as when an executor dies. Work still
// dispatching is left to its lease and expires on a later tick. The job
// runner calls this when its deadline wakes it; there is no timer of its own.
func (c *JobCompletion) ExpireOverdue(ctx context.Context, now time.Time) {
	if c == nil || c.store == nil {
		return
	}
	deadlines, err := c.store.WorkDeadlines(ctx)
	if err != nil {
		log.Printf("job completion: list deadlines: %v", err)
		return
	}
	for _, d := range deadlines {
		if d.At.After(now) || d.State == "dispatching" {
			continue
		}
		work, err := c.store.GetWork(ctx, d.WorkID)
		if err != nil || work == nil || work.Terminal() {
			continue
		}
		reason := "deadline_exceeded"
		errorData := map[string]any{"reason": reason, "deadline_at": d.At.Format(time.RFC3339)}
		update := state.WorkUpdate{State: "expired", StateReason: &reason, Phase: &reason, Error: errorData}
		if attemptID := currentWorkAttempt(work); attemptID != "" {
			// "expired", unlike "failed", does not move the work itself; the
			// work update below records the terminal state and its reason.
			status := "expired"
			if _, err := c.store.UpdateAttempt(ctx, work.WorkID, attemptID, state.AttemptUpdate{Status: &status, Phase: &reason, Error: errorData}); err != nil {
				log.Printf("job completion: expire attempt %s/%s: %v", work.WorkID, attemptID, err)
				continue
			}
			update.AttemptID = &attemptID
		}
		updated, err := c.store.UpdateWorkState(ctx, work.WorkID, update)
		if err != nil || updated == nil {
			log.Printf("job completion: expire work %s: %v", work.WorkID, err)
			continue
		}
		if c.asks != nil && updated.CorrelationID != nil {
			_, _ = c.asks.Close(ctx, *updated.CorrelationID, reason)
		}
		c.emit(updated, work.State)
		if c.control != nil && updated.AssignedPeerID != nil {
			if _, err := c.control.ReleaseExecutorForWork(ctx, updated, reason); err != nil {
				log.Printf("job completion: release expired work %s: %v", updated.WorkID, err)
			}
		}
		c.notifyOwner(ctx, updated)
	}
}

// ReconcileInflight performs a one-shot startup repair after live hooks have
// had a grace period to reconnect. It is request-independent and runs only
// once per daemon start, not as a polling loop.
func (c *JobCompletion) ReconcileInflight(ctx context.Context) {
	if c == nil || c.store == nil || c.reg == nil {
		return
	}
	dead := map[proto.PeerID]bool{}
	for _, activeState := range []string{"deferred", "delivered", "running"} {
		works, err := c.store.ListWork(ctx, state.WorkFilter{State: &activeState})
		if err != nil {
			log.Printf("job completion: reconcile list %s: %v", activeState, err)
			continue
		}
		for _, work := range works {
			if work.AssignedPeerID == nil || *work.AssignedPeerID == "" {
				continue
			}
			peerID := proto.PeerID(*work.AssignedPeerID)
			if dead[peerID] {
				continue
			}
			peer, ok := c.reg.GetPeer(peerID)
			if !ok || peer.Status == proto.StatusOffline {
				dead[peerID] = true
			}
		}
	}
	for peerID := range dead {
		c.OnPeerTerminalOffline(peerID, "daemon_restart_reconcile")
	}
}

func currentWorkAttempt(work *state.TrackedWork) string {
	runner := mapAtAny(work.Provenance, "runner")
	value, _ := runner["current_attempt_id"].(string)
	return value
}
func (c *JobCompletion) emit(work *state.TrackedWork, prior string) {
	if c.reg == nil {
		return
	}
	summary := ""
	if work.ResultSummary != nil {
		summary = *work.ResultSummary
	}
	if len(summary) > 300 {
		summary = summary[:300]
	}
	c.reg.AddEvent(context.Background(), "job_state_changed", map[string]any{"work_id": work.WorkID, "job_id": work.WorkID, "title": work.Title, "state": work.State, "prior_state": prior, "state_reason": work.StateReason, "phase": work.Phase, "attempt_id": currentWorkAttempt(work), "assigned_peer_id": work.AssignedPeerID, "owner_peer_id": work.OwnerPeerID, "created_by_peer_id": work.CreatedByPeerID, "circle": work.Circle, "correlation_id": work.CorrelationID, "result_summary": summary, "error": work.Error})
}
func (c *JobCompletion) notifyOwner(ctx context.Context, work *state.TrackedWork) {
	if c.delivery == nil {
		return
	}
	targets := []string{}
	for _, value := range []*string{work.OwnerPeerID, work.CreatedByPeerID} {
		if value != nil && *value != "" {
			targets = append(targets, *value)
		}
	}
	if c.reg != nil {
		for _, peer := range c.reg.GetAllPeers() {
			if peer.Role == proto.RoleOrchestrator && peer.Status != proto.StatusOffline && (work.Circle == nil || peer.Circle == *work.Circle) {
				targets = append(targets, string(peer.PeerID))
				break
			}
		}
	}
	summary := ""
	if work.ResultSummary != nil {
		summary = *work.ResultSummary
	}
	if len(summary) > 300 {
		summary = summary[:300]
	}
	text := "[job " + work.WorkID + "] " + work.Title + " → " + work.State
	if summary != "" {
		text += ": " + summary
	}
	for _, target := range targets {
		// Daemon-generated: no orchestrator recall (rfcs/orchestrator-recall.md).
		result, err := c.delivery.Notify(ctx, NotifyParams{FromPeer: "jobs", ToPeer: target, Text: text, BypassCircle: true, Scheduled: true})
		if err == nil && (result.Delivered() || result.Queued()) {
			return
		}
	}
}
