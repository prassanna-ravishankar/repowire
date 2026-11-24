package service

import (
	"context"
	"html"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/state"
)

func TestJobCompletionArmsAndCompletesFromChatTurns(t *testing.T) {
	ctx := context.Background()
	store, err := state.NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	work, err := store.CreateWork(ctx, state.WorkCreate{Title: "test job"})
	if err != nil {
		t.Fatal(err)
	}
	attemptID := "attempt-0123456789ab"
	if _, err := store.AcquireForDispatch(ctx, work.WorkID, state.AcquireOptions{RunnerOwnerID: "test", AttemptID: attemptID, IgnoreDueAt: true}); err != nil {
		t.Fatal(err)
	}
	status, phase, assigned := "delivered", "delivered", "repow-test-worker"
	if _, err := store.UpdateAttempt(ctx, work.WorkID, attemptID, state.AttemptUpdate{Status: &status, Phase: &phase, AssignedPeerID: &assigned}); err != nil {
		t.Fatal(err)
	}
	completion := NewJobCompletion(store, nil, nil, nil, nil)
	completion.OnChatTurn(ctx, proto.PeerID(assigned), "user", "job_id: "+work.WorkID+"\nattempt_id: "+attemptID)
	armed, _ := store.GetWork(ctx, work.WorkID)
	if armed.State != "running" || armed.Phase == nil || *armed.Phase != "turn_started" {
		t.Fatalf("job not armed: %#v", armed)
	}
	completion.OnChatTurn(ctx, proto.PeerID(assigned), "assistant", "finished successfully")
	completed, _ := store.GetWork(ctx, work.WorkID)
	if completed.State != "completed" || completed.ResultSummary == nil || *completed.ResultSummary != "finished successfully" {
		t.Fatalf("job not completed: %#v", completed)
	}
}

func TestJobCompletionFailsWorkWhenExecutorDies(t *testing.T) {
	ctx := context.Background()
	store, err := state.NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	work, err := store.CreateWork(ctx, state.WorkCreate{Title: "terminal executor"})
	if err != nil {
		t.Fatal(err)
	}
	attemptID := "attempt-abcdef012345"
	if _, err := store.AcquireForDispatch(ctx, work.WorkID, state.AcquireOptions{RunnerOwnerID: "test", AttemptID: attemptID, IgnoreDueAt: true}); err != nil {
		t.Fatal(err)
	}
	status, phase, assigned := "delivered", "delivered", "repow-dead-worker"
	if _, err := store.UpdateAttempt(ctx, work.WorkID, attemptID, state.AttemptUpdate{Status: &status, Phase: &phase, AssignedPeerID: &assigned}); err != nil {
		t.Fatal(err)
	}

	completion := NewJobCompletion(store, nil, nil, nil, nil)
	completion.OnPeerTerminalOffline(proto.PeerID(assigned), "agent process exited")

	failed, err := store.GetWork(ctx, work.WorkID)
	if err != nil {
		t.Fatal(err)
	}
	if failed.State != "failed" || failed.Phase == nil || *failed.Phase != "executor_died" {
		t.Fatalf("work not failed after executor death: %#v", failed)
	}
	if failed.Error["detail"] != "agent process exited" {
		t.Fatalf("terminal reason not preserved: %#v", failed.Error)
	}
}

// A hosted run reports its prompt and answer as the turns a hook runtime
// posts; a run that ends unanswered fails the job it carried.
func TestJobCompletionFromHostedRuns(t *testing.T) {
	ctx := context.Background()
	store, err := state.NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	completion := NewJobCompletion(store, nil, nil, nil, nil)
	deliver := func(title, attemptID, cid string) string {
		work, err := store.CreateWork(ctx, state.WorkCreate{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.AcquireForDispatch(ctx, work.WorkID, state.AcquireOptions{RunnerOwnerID: "test", AttemptID: attemptID, IgnoreDueAt: true}); err != nil {
			t.Fatal(err)
		}
		status, assigned := "delivered", "repow-default-h0st"
		if _, err := store.UpdateAttempt(ctx, work.WorkID, attemptID, state.AttemptUpdate{Status: &status, Phase: &status, AssignedPeerID: &assigned, CorrelationID: &cid}); err != nil {
			t.Fatal(err)
		}
		return work.WorkID
	}
	run := func(workID, attemptID, cid string) HostedDelivery {
		return HostedDelivery{Kind: "ask", CorrelationID: cid, ToPeerID: "repow-default-h0st", Text: "job_id: " + workID + "\nattempt_id: " + attemptID}
	}

	done := deliver("answered", "attempt-000000000001", "ask-done")
	completion.OnHostedRun(ctx, run(done, "attempt-000000000001", "ask-done"), HostedResult{Status: "done", Text: "all green"})
	if work, _ := store.GetWork(ctx, done); work.State != "completed" || work.ResultSummary == nil || *work.ResultSummary != "all green" {
		t.Fatalf("answered run did not complete the job: %#v", work)
	}

	lost := deliver("unanswered", "attempt-000000000002", "ask-lost")
	completion.OnHostedRun(ctx, run(lost, "attempt-000000000002", "ask-lost"), HostedResult{Status: "unanswered", Reason: "run_failed"})
	if work, _ := store.GetWork(ctx, lost); work.State != "failed" || work.Phase == nil || *work.Phase != "hosted_unanswered" || work.Error["detail"] != "run_failed" {
		t.Fatalf("unanswered run did not fail the job: %#v", work)
	}
}

// A replayed hosted run finishes the job wherever the last try stopped: after
// the attempt was written but not the work, and after the work was written
// but not what follows it.
func TestJobCompletionHostedRunIsReplaySafe(t *testing.T) {
	ctx := context.Background()
	store, err := state.NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	completion := NewJobCompletion(store, nil, nil, nil, nil)
	const attemptID, peerID = "attempt-000000000003", "repow-default-h0st"
	work, err := store.CreateWork(ctx, state.WorkCreate{Title: "replayed"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AcquireForDispatch(ctx, work.WorkID, state.AcquireOptions{RunnerOwnerID: "test", AttemptID: attemptID, IgnoreDueAt: true}); err != nil {
		t.Fatal(err)
	}
	delivered, assigned := "delivered", peerID
	if _, err := store.UpdateAttempt(ctx, work.WorkID, attemptID, state.AttemptUpdate{Status: &delivered, Phase: &delivered, AssignedPeerID: &assigned}); err != nil {
		t.Fatal(err)
	}
	// The last try armed the work and wrote the attempt, then stopped.
	running, started := "running", "turn_started"
	if _, err := store.UpdateWorkState(ctx, work.WorkID, state.WorkUpdate{State: running, Phase: &started, AttemptID: strPtr(attemptID)}); err != nil {
		t.Fatal(err)
	}
	completed := "completed"
	if _, err := store.UpdateAttempt(ctx, work.WorkID, attemptID, state.AttemptUpdate{Status: &completed, Phase: &completed}); err != nil {
		t.Fatal(err)
	}
	run := HostedDelivery{Kind: "ask", ToPeerID: peerID, Text: "job_id: " + work.WorkID + "\nattempt_id: " + attemptID}
	for try := 1; try <= 2; try++ {
		if err := completion.OnHostedRun(ctx, run, HostedResult{Status: "done", Text: "all green"}); err != nil {
			t.Fatalf("try %d: %v", try, err)
		}
		if got, _ := store.GetWork(ctx, work.WorkID); got.State != "completed" || got.ResultSummary == nil || *got.ResultSummary != "all green" {
			t.Fatalf("try %d did not leave the job completed: %#v", try, got)
		}
	}
}

// A run the runtime accepted before the daemon stopped, recovered as
// runner_interrupted, still completes its attempt; one a newer attempt
// replaced does not.
func TestJobCompletionHostedRunSettlesARecoveredAttempt(t *testing.T) {
	ctx := context.Background()
	store, err := state.NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	completion := NewJobCompletion(store, nil, nil, nil, nil)
	const attemptID, peerID = "attempt-000000000004", "repow-default-h0st"
	work, err := store.CreateWork(ctx, state.WorkCreate{Title: "interrupted"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AcquireForDispatch(ctx, work.WorkID, state.AcquireOptions{RunnerOwnerID: "test", AttemptID: attemptID, LeaseUntil: "2026-01-01T00:00:00+00:00", IgnoreDueAt: true}); err != nil {
		t.Fatal(err)
	}
	delivered, pending, assigned := "delivered", "pending", peerID
	if _, err := store.UpdateAttempt(ctx, work.WorkID, attemptID, state.AttemptUpdate{Status: &delivered, Phase: &delivered, DeliveryState: &pending, AssignedPeerID: &assigned}); err != nil {
		t.Fatal(err)
	}
	if recovered, err := store.RecoverStaleDispatching(ctx, "2026-06-01T00:00:00+00:00"); err != nil || len(recovered) != 1 {
		t.Fatalf("expected the unconfirmed send recovered: %v %v", recovered, err)
	}
	run := HostedDelivery{Kind: "ask", ToPeerID: peerID, Text: "job_id: " + work.WorkID + "\nattempt_id: " + attemptID}
	if err := completion.OnHostedRun(ctx, run, HostedResult{Status: "done", Text: "made it"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetWork(ctx, work.WorkID); got.State != "completed" || got.ResultSummary == nil || *got.ResultSummary != "made it" {
		t.Fatalf("a recovered attempt must take its run's result: %#v", got)
	}

	stale := HostedDelivery{Kind: "ask", ToPeerID: peerID, Text: "job_id: " + work.WorkID + "\nattempt_id: attempt-00000000dead"}
	if err := completion.OnHostedRun(ctx, stale, HostedResult{Status: "unanswered", Reason: "late"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetWork(ctx, work.WorkID); got.State != "completed" {
		t.Fatalf("a run for a replaced attempt must change nothing, got %q", got.State)
	}
}

// TestJobCompletionExpiresWorkPastItsDeadline (#457): deadline_at ends a job
// that is still going when it passes, whatever it is doing: a running attempt
// fails, the work becomes expired with deadline_exceeded, and its dispatch ask
// closes. Work not yet past its deadline, dispatching work (bounded by its
// lease) and terminal work are left alone.
func TestJobCompletionExpiresWorkPastItsDeadline(t *testing.T) {
	ctx := context.Background()
	store, err := state.NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now().UTC()
	past, future := now.Add(-time.Minute).Format(time.RFC3339Nano), now.Add(time.Hour).Format(time.RFC3339Nano)
	create := func(title string, deadline *string) *state.TrackedWork {
		w, err := store.CreateWork(ctx, state.WorkCreate{Title: title, DeadlineAt: deadline})
		if err != nil {
			t.Fatal(err)
		}
		return w
	}

	asks := NewAskTracker(0)
	cid, err := asks.Register(ctx, RegisterAskParams{FromPeerID: "repow-jobs", FromPeerName: "jobs", ToPeerID: "repow-worker", ToPeerName: "worker", ReplyDelivery: "pull"})
	if err != nil {
		t.Fatal(err)
	}
	running := create("running", &past)
	attemptID := "attempt-0000deadline"
	if _, err := store.AcquireForDispatch(ctx, running.WorkID, state.AcquireOptions{RunnerOwnerID: "test", AttemptID: attemptID, IgnoreDueAt: true}); err != nil {
		t.Fatal(err)
	}
	status, phase, assigned := "delivered", "delivered", "repow-worker"
	if _, err := store.UpdateAttempt(ctx, running.WorkID, attemptID, state.AttemptUpdate{Status: &status, Phase: &phase, AssignedPeerID: &assigned, CorrelationID: &cid}); err != nil {
		t.Fatal(err)
	}
	queued := create("queued", &past)
	later := create("later", &future)
	none := create("no deadline", nil)

	NewJobCompletion(store, asks, nil, nil, nil).ExpireOverdue(ctx, now)

	got, _ := store.GetWork(ctx, running.WorkID)
	if got.State != "expired" || got.StateReason == nil || *got.StateReason != "deadline_exceeded" {
		t.Fatalf("running work past its deadline = %s (%v)", got.State, got.StateReason)
	}
	if ask, _ := asks.Get(cid); !ask.Closed || ask.CloseReason != "deadline_exceeded" {
		t.Fatalf("dispatch ask = %+v; want closed deadline_exceeded", ask)
	}
	if got, _ := store.GetWork(ctx, queued.WorkID); got.State != "expired" {
		t.Fatalf("queued work past its deadline = %s", got.State)
	}
	for _, w := range []*state.TrackedWork{later, none} {
		if got, _ := store.GetWork(ctx, w.WorkID); got.State != "queued" {
			t.Fatalf("%s = %s; want untouched", w.Title, got.State)
		}
	}
}

// A daemon that stops between sending a job's prompt and recording it as
// delivered leaves the work dispatching; on restart it is recovered as
// unavailable with runner_interrupted. The agent still got the prompt, so its
// run arms and completes that attempt instead of being ignored.
func TestJobCompletionSettlesAnAttemptInterruptedByARestart(t *testing.T) {
	ctx := context.Background()
	store, err := state.NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	work, err := store.CreateWork(ctx, state.WorkCreate{Title: "interrupted job"})
	if err != nil {
		t.Fatal(err)
	}
	attemptID := "attempt-0a1b2c3d4e5f"
	if _, err := store.AcquireForDispatch(ctx, work.WorkID, state.AcquireOptions{RunnerOwnerID: "test", AttemptID: attemptID, IgnoreDueAt: true}); err != nil {
		t.Fatal(err)
	}
	phase, assigned := "delivery", "repow-test-worker"
	if _, err := store.UpdateAttempt(ctx, work.WorkID, attemptID, state.AttemptUpdate{Phase: &phase, AssignedPeerID: &assigned}); err != nil {
		t.Fatal(err)
	}
	// The send went out; the daemon stopped before recording it. On restart
	// the runner lease has lapsed.
	if _, err := store.RecoverStaleDispatching(ctx, time.Now().Add(24*time.Hour).UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	recovered, _ := store.GetWork(ctx, work.WorkID)
	if recovered.State != "unavailable" || recovered.StateReason == nil || *recovered.StateReason != "runner_interrupted" {
		t.Fatalf("work not recovered as runner_interrupted: %#v", recovered)
	}

	completion := NewJobCompletion(store, nil, nil, nil, nil)
	completion.OnChatTurn(ctx, proto.PeerID(assigned), "user", "job_id: "+work.WorkID+"\nattempt_id: "+attemptID)
	armed, _ := store.GetWork(ctx, work.WorkID)
	if armed.State != "running" || armed.Phase == nil || *armed.Phase != "turn_started" {
		t.Fatalf("interrupted attempt not armed by its run: %#v", armed)
	}
	completion.OnChatTurn(ctx, proto.PeerID(assigned), "assistant", "done after all")
	completed, _ := store.GetWork(ctx, work.WorkID)
	if completed.State != "completed" || completed.ResultSummary == nil || *completed.ResultSummary != "done after all" {
		t.Fatalf("interrupted attempt not completed by its run: %#v", completed)
	}
}

// Only the interrupted attempt's own executor can take it back, and only
// for that attempt: another peer's run, or a run naming another attempt,
// leaves it unavailable.
func TestJobCompletionLeavesAnInterruptedAttemptToItsOwnRun(t *testing.T) {
	ctx := context.Background()
	store, err := state.NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	work, err := store.CreateWork(ctx, state.WorkCreate{Title: "interrupted job"})
	if err != nil {
		t.Fatal(err)
	}
	attemptID := "attempt-5f4e3d2c1b0a"
	if _, err := store.AcquireForDispatch(ctx, work.WorkID, state.AcquireOptions{RunnerOwnerID: "test", AttemptID: attemptID, IgnoreDueAt: true}); err != nil {
		t.Fatal(err)
	}
	phase, assigned := "delivery", "repow-test-worker"
	if _, err := store.UpdateAttempt(ctx, work.WorkID, attemptID, state.AttemptUpdate{Phase: &phase, AssignedPeerID: &assigned}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecoverStaleDispatching(ctx, time.Now().Add(24*time.Hour).UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	completion := NewJobCompletion(store, nil, nil, nil, nil)
	completion.OnChatTurn(ctx, "repow-someone-else", "user", "job_id: "+work.WorkID+"\nattempt_id: "+attemptID)
	completion.OnChatTurn(ctx, proto.PeerID(assigned), "user", "job_id: "+work.WorkID+"\nattempt_id: attempt-ffffffffffff")
	if got, _ := store.GetWork(ctx, work.WorkID); got.State != "unavailable" {
		t.Fatalf("interrupted work taken by the wrong run: %#v", got)
	}
}

// TestAMaximalJobTurnIsNeverCut: a job's turn is its prompt (at most 64,000
// bytes by rule 1) plus the contract, delivered inside an escaped envelope.
// Even all '<' (9 bytes each once HTML- and JSON-escaped) it stays under the
// chat post limit, so job completion always sees its markers.
func TestAMaximalJobTurnIsNeverCut(t *testing.T) {
	ctx := context.Background()
	store, err := state.NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	title := "t"
	body := strings.Repeat("<", MessageTextLimit-len(title))
	work, err := store.CreateWork(ctx, state.WorkCreate{Title: title, Request: map[string]any{"execution": map[string]any{"prompt": map[string]any{"body": body}}}})
	if err != nil {
		t.Fatal(err)
	}
	attemptID := "attempt-0123456789ab"
	if _, err := store.AcquireForDispatch(ctx, work.WorkID, state.AcquireOptions{RunnerOwnerID: "test", AttemptID: attemptID, IgnoreDueAt: true}); err != nil {
		t.Fatal(err)
	}
	status, phase, assigned := "delivered", "delivered", "repow-test-worker"
	if _, err := store.UpdateAttempt(ctx, work.WorkID, attemptID, state.AttemptUpdate{Status: &status, Phase: &phase, AssignedPeerID: &assigned}); err != nil {
		t.Fatal(err)
	}
	work, _ = store.GetWork(ctx, work.WorkID)
	turn := `<peer-message from="@jobs" type="ask">` + "\n" + html.EscapeString(buildJobPrompt(work, attemptID)) + "\n</peer-message>"
	post := proto.BoundChatPost(map[string]any{"peer": "worker", "role": "user", "text": turn, "turn_id": "t1"}, proto.ChatPostLimit)
	if post["text_truncated"] != nil || post["text"] != turn {
		t.Fatalf("a maximal job turn was cut (%d bytes of text)", len(turn))
	}
	completion := NewJobCompletion(store, nil, nil, nil, nil)
	completion.OnChatTurn(ctx, proto.PeerID(assigned), "user", post["text"].(string))
	if armed, _ := store.GetWork(ctx, work.WorkID); armed.State != "running" {
		t.Fatalf("job not armed: %s", armed.State)
	}
	answer := proto.BoundChatPost(map[string]any{"peer": "worker", "role": "assistant", "text": "report: " + strings.Repeat("a", 2<<20)}, proto.ChatPostLimit)
	completion.OnChatTurn(ctx, proto.PeerID(assigned), "assistant", answer["text"].(string))
	if completed, _ := store.GetWork(ctx, work.WorkID); completed.State != "completed" {
		t.Fatalf("job not completed after a cut answer: %s", completed.State)
	}
}
