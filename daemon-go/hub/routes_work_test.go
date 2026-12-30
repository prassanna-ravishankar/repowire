package hub

// Tests for the jobs-work-runner area: the /work create+list+status+run HTTP
// path, plus the JobRunner → SessionControl → delivery dispatch path against
// fake spawn/registry/delivery seams. No tmux, no live transport — the seams are
// faked so the test is hermetic.

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"

	_ "modernc.org/sqlite"
)

// workSchemaDDL seeds the three tables this area reads: tracked_work,
// calendar_entries, operations. Stamped user_version=12 so NewStore opens.
const workSchemaDDL = `
CREATE TABLE IF NOT EXISTS tracked_work (
    work_id TEXT PRIMARY KEY,
    title TEXT NOT NULL DEFAULT '',
    kind TEXT NOT NULL DEFAULT 'general',
    state TEXT NOT NULL,
    state_reason TEXT,
    phase TEXT,
    progress_json TEXT NOT NULL DEFAULT '{}',
    progress_events_json TEXT NOT NULL DEFAULT '[]',
    owner_peer_id TEXT,
    assigned_peer_id TEXT,
    repowire_session_id TEXT,
    correlation_id TEXT,
    circle TEXT,
    created_by_peer_id TEXT,
    source_kind TEXT,
    source_id TEXT,
    scope TEXT,
    visibility TEXT NOT NULL DEFAULT 'circle',
    request_json TEXT NOT NULL DEFAULT '{}',
    deadline_at TEXT,
    expires_at TEXT,
    result_summary TEXT,
    result_data_json TEXT NOT NULL DEFAULT '{}',
    error_json TEXT NOT NULL DEFAULT '{}',
    artifacts_json TEXT NOT NULL DEFAULT '[]',
    provenance_json TEXT NOT NULL DEFAULT '{}',
    cancel_requested INTEGER NOT NULL DEFAULT 0,
    cancel_requested_at TEXT,
    cancel_requested_by_peer_id TEXT,
    cancellation_reason TEXT,
    completed_at TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS calendar_entries (
    calendar_id TEXT PRIMARY KEY,
    title TEXT NOT NULL,
    kind TEXT NOT NULL,
    state TEXT NOT NULL,
    cron TEXT NOT NULL,
    next_due_at TEXT NOT NULL,
    owner_peer_id TEXT,
    assigned_peer_id TEXT,
    circle TEXT,
    created_by_peer_id TEXT,
    source_kind TEXT,
    source_id TEXT,
    scope TEXT,
    visibility TEXT NOT NULL,
    request_json TEXT NOT NULL,
    provenance_json TEXT NOT NULL,
    last_occurrence_work_id TEXT,
    last_materialized_at TEXT,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS operations (
    operation_id TEXT PRIMARY KEY,
    kind TEXT NOT NULL,
    state TEXT NOT NULL,
    target_json TEXT NOT NULL DEFAULT '{}',
    strategy TEXT,
    attempts_json TEXT NOT NULL DEFAULT '[]',
    result_json TEXT NOT NULL DEFAULT '{}',
    error_json TEXT NOT NULL DEFAULT '{}',
    provenance_json TEXT NOT NULL DEFAULT '{}',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    completed_at TEXT
);
PRAGMA user_version=12;
`

func newWorkTestStore(t *testing.T) *state.Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	seed, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatalf("open seed db: %v", err)
	}
	if _, err := seed.Exec(workSchemaDDL); err != nil {
		t.Fatalf("apply DDL: %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("close seed db: %v", err)
	}
	s, err := state.NewStore(dbPath)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestMergeExecutionRequestReadsPromptFileBeforeInlinePrompt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(home, "prompt.txt"), []byte("from file"), 0o600); err != nil {
		t.Fatal(err)
	}
	promptFile, inline := "~/prompt.txt", "inline"
	merged, code, detail := mergeExecutionRequest(&workCreateRequest{
		Title: "title", Prompt: &inline, PromptFile: &promptFile,
	}, nil)
	if code != 0 {
		t.Fatalf("merge failed: code=%d detail=%v", code, detail)
	}
	prompt := mapAtAny(mapAtAny(merged, "execution"), "prompt")
	if prompt["body"] != "from file" || prompt["source"] != "file" || prompt["source_path"] != promptFile {
		t.Fatalf("prompt = %#v", prompt)
	}
}

func TestMergeExecutionRequestRejectsUnreadablePromptFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.txt")
	_, code, detail := mergeExecutionRequest(&workCreateRequest{Title: "title", PromptFile: &missing}, nil)
	if code != http.StatusBadRequest || !strings.Contains(detail.(string), "prompt_file") {
		t.Fatalf("code=%d detail=%v", code, detail)
	}
}

// --- fakes for the cross-area seams ---

type fakeControlRegistry struct {
	peers   []*proto.Peer
	byPane  map[string]*proto.Peer
	resolve map[string][]*proto.Peer
}

func (f *fakeControlRegistry) ResolvePeerStrict(identifier string, circle *string) []*proto.Peer {
	if f.resolve != nil {
		return f.resolve[identifier]
	}
	return nil
}
func (f *fakeControlRegistry) GetAllPeers() []*proto.Peer { return f.peers }
func (f *fakeControlRegistry) GetPeer(id proto.PeerID) (*proto.Peer, bool) {
	for _, p := range f.peers {
		if p.PeerID == id {
			return p, true
		}
	}
	return nil, false
}
func (f *fakeControlRegistry) GetPeerByPane(pane proto.Pane) (*proto.Peer, bool) {
	p, ok := f.byPane[pane.ID]
	return p, ok
}
func (f *fakeControlRegistry) UnregisterPeer(ctx context.Context, identifier string, circle *string) (bool, error) {
	return true, nil
}

// fakeSpawner records the spawn call and returns a fixed pane; the registry is
// pre-seeded so awaitSpawnedPeer resolves immediately by pane id.
type fakeSpawner struct {
	calls   int
	stops   int
	pane    string
	display string
	session string
}

func (f *fakeSpawner) StopProven(_ service.ProcessControl, p *proto.Peer, _ string) service.StopOutcome {
	f.stops++
	return service.StopOutcome{Proof: service.DestructiveProof{OK: true, PaneID: *p.PaneID}, Stopped: true}
}

func (f *fakeSpawner) ResolveCommand(b proto.AgentType, profile *string) (string, error) {
	return "echo launch", nil
}
func (f *fakeSpawner) Spawn(cfg service.SpawnConfig) (service.SpawnResult, error) {
	f.calls++
	return service.SpawnResult{DisplayName: f.display, TmuxSession: f.session, PaneID: f.pane}, nil
}

// fakeAskOpener records the dispatch ask and returns a fixed correlation id.
type fakeAskOpener struct {
	from, to, text string
	circle         string
	replyDelivery  string
	calls          int
	deferred       bool // the ask waits in the executor's queue or inbox
}

func (f *fakeAskOpener) OpenScheduledAsk(ctx context.Context, fromPeer, toPeer, text string, circle *string, replyDelivery string) (string, bool, error) {
	f.calls++
	f.from, f.to, f.text, f.replyDelivery = fromPeer, toPeer, text, replyDelivery
	if circle != nil {
		f.circle = *circle
	}
	return "ask-cid-123", f.deferred, nil
}

// TestWorkRoutesCreateListStatus drives the primary HTTP path: POST /work
// (per_fire defaulting), GET /work (list shows it), GET /work/{id}/status.
func TestWorkRoutesCreateListStatus(t *testing.T) {
	store := newWorkTestStore(t)
	h := &Hub{work: &workRoutes{store: store}}
	mux := http.NewServeMux()
	h.registerWorkRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	body := `{"title":"nightly build","prompt":"build it","path":"/tmp/proj","backend":"claude-code"}`
	resp, err := http.Post(srv.URL+"/work", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST /work: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /work status = %d, want 200", resp.StatusCode)
	}
	var created map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	resp.Body.Close()
	workID, _ := created["work_id"].(string)
	if workID == "" || created["job_id"] != workID {
		t.Fatalf("create response missing matching job_id/work_id: %#v", created)
	}
	statusMap, _ := created["status"].(map[string]any)
	if statusMap["state"] != "queued" {
		t.Fatalf("new work state = %v, want queued", statusMap["state"])
	}
	// per_fire defaulting: no assigned peer + path + backend → process_scope=per_fire.
	execution, _ := statusMap["execution"].(map[string]any)
	if execution["process_scope"] != "per_fire" {
		t.Fatalf("process_scope = %v, want per_fire", execution["process_scope"])
	}

	// GET /work lists it.
	listResp, err := http.Get(srv.URL + "/work")
	if err != nil {
		t.Fatalf("GET /work: %v", err)
	}
	var list map[string]any
	_ = json.NewDecoder(listResp.Body).Decode(&list)
	listResp.Body.Close()
	work, _ := list["work"].([]any)
	if len(work) != 1 {
		t.Fatalf("list returned %d work items, want 1", len(work))
	}

	// GET /jobs/{id} aliases status.
	stResp, err := http.Get(srv.URL + "/jobs/" + workID)
	if err != nil {
		t.Fatalf("GET /jobs/{id}: %v", err)
	}
	if stResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /jobs/{id} status = %d, want 200", stResp.StatusCode)
	}
	var st map[string]any
	_ = json.NewDecoder(stResp.Body).Decode(&st)
	stResp.Body.Close()
	got, _ := st["status"].(map[string]any)
	if got["work_id"] != workID {
		t.Fatalf("status work_id = %v, want %s", got["work_id"], workID)
	}

	// The legacy subtree dispatcher accepted a trailing slash on item routes.
	trailing, _ := http.Get(srv.URL + "/work/" + workID + "/")
	if trailing.StatusCode != http.StatusOK {
		t.Fatalf("trailing-slash status = %d, want 200", trailing.StatusCode)
	}
	trailing.Body.Close()

	// Unknown id → 404.
	missing, _ := http.Get(srv.URL + "/work/work-nope/status")
	if missing.StatusCode != http.StatusNotFound {
		t.Fatalf("missing status = %d, want 404", missing.StatusCode)
	}
	missing.Body.Close()
}

func TestWorkRunAndRetryReturn503WithoutStore(t *testing.T) {
	h := &Hub{work: &workRoutes{}}
	mux := http.NewServeMux()
	h.registerWorkRoutes(mux)

	for _, path := range []string{"/work/work-1/run", "/jobs/work-1/retry"} {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		if res.Code != http.StatusServiceUnavailable {
			t.Errorf("POST %s status = %d, want 503", path, res.Code)
		}
	}
}

// TestJobRunnerDispatchSpawnsAndDelivers exercises the full dispatch path: a
// queued per_fire job acquires an executor via SessionControl (spawn strategy,
// resolved by pane id), records the attempt, and delivers through the scheduled
// ask opener with reply_delivery="pull".
func TestJobRunnerDispatchSpawnsAndDelivers(t *testing.T) {
	store := newWorkTestStore(t)
	ctx := context.Background()

	pane := "%42"
	spawnedPeer := &proto.Peer{
		PeerID:      "repow-default-abc12345",
		DisplayName: "claude-1",
		Path:        "/tmp/proj",
		Backend:     proto.AgentClaudeCode,
		Circle:      "default",
		Status:      proto.StatusOnline,
		PaneID:      &pane,
	}
	reg := &fakeControlRegistry{
		peers:  []*proto.Peer{spawnedPeer},
		byPane: map[string]*proto.Peer{pane: spawnedPeer},
	}
	spawner := &fakeSpawner{pane: pane, display: "claude-1", session: "default:0"}
	opener := &fakeAskOpener{}

	control := service.NewSessionControl(reg, spawner, store)
	runner := service.NewJobRunner(store, opener, control)
	runner.SetSenderPeerID("repow-jobs-svc")

	// Create a per_fire job (no assigned peer, path+backend set).
	merged := map[string]any{
		"execution": map[string]any{
			"prompt":        map[string]any{"body": "do the thing", "source": "inline"},
			"target":        map[string]any{"path": "/tmp/proj", "backend": "claude-code"},
			"process_scope": "per_fire",
			"continuity":    "fresh",
		},
	}
	work, err := store.CreateWork(ctx, state.WorkCreate{Title: "job", Request: merged, Circle: strp("default")})
	if err != nil {
		t.Fatalf("CreateWork: %v", err)
	}

	out, err := runner.RunJob(ctx, work.WorkID, true, false, nil)
	if err != nil {
		t.Fatalf("RunJob: %v", err)
	}
	if out == nil {
		t.Fatal("RunJob returned nil work")
	}
	if out.State != "delivered" {
		t.Fatalf("work state = %q, want delivered", out.State)
	}
	if spawner.calls != 1 {
		t.Fatalf("spawner called %d times, want 1", spawner.calls)
	}
	if opener.calls != 1 {
		t.Fatalf("ask opener called %d times, want 1", opener.calls)
	}
	if opener.to != string(spawnedPeer.PeerID) {
		t.Fatalf("ask delivered to %q, want %q", opener.to, spawnedPeer.PeerID)
	}
	if opener.from != "repow-jobs-svc" {
		t.Fatalf("ask sender = %q, want repow-jobs-svc", opener.from)
	}
	if opener.replyDelivery != "pull" {
		t.Fatalf("reply_delivery = %q, want pull", opener.replyDelivery)
	}
	if !strings.Contains(opener.text, "do the thing") {
		t.Fatalf("dispatch prompt missing job body: %q", opener.text)
	}
	if out.CorrelationID == nil || *out.CorrelationID != "ask-cid-123" {
		t.Fatalf("correlation_id = %v, want ask-cid-123", out.CorrelationID)
	}

	// A durable acquire operation was recorded (audit trail).
	ops, err := store.ListOperations(ctx, "session.acquire_executor", "")
	if err != nil {
		t.Fatalf("ListOperations: %v", err)
	}
	if len(ops) != 1 || ops[0].State != "completed" {
		t.Fatalf("acquire operation = %#v, want one completed", ops)
	}

	// The current attempt carries a per-fire release handle pointing at the pane.
	if !hasReleaseHandle(out) {
		t.Fatal("expected a per-fire release handle on the delivered attempt")
	}
}

// TestRunJobRejectsTerminalState confirms RunJob is a no-op for work not in a
// runnable state (the route layer gates this with a 409; the store gates the
// acquire as a defense-in-depth no-op).
func TestRunJobRejectsTerminalState(t *testing.T) {
	store := newWorkTestStore(t)
	ctx := context.Background()
	work, err := store.CreateWork(ctx, state.WorkCreate{Title: "done"})
	if err != nil {
		t.Fatalf("CreateWork: %v", err)
	}
	if _, err := store.UpdateWorkState(ctx, work.WorkID, state.WorkUpdate{State: "completed"}); err != nil {
		t.Fatalf("UpdateWorkState: %v", err)
	}
	runner := service.NewJobRunner(store, &fakeAskOpener{}, nil)
	out, err := runner.RunJob(ctx, work.WorkID, true, false, nil)
	if err != nil {
		t.Fatalf("RunJob: %v", err)
	}
	if out != nil {
		t.Fatalf("RunJob on completed work returned %#v, want nil", out)
	}
}

// A job whose ask waits in the executor's queue or inbox (it is busy, or an
// ACP agent's turn is running) is recorded deferred, not delivered; the turn
// that starts with its prompt moves it to running (#1447).
func TestADeferredJobAskIsNotDeliveredUntilItsTurnStarts(t *testing.T) {
	store := newWorkTestStore(t)
	ctx := context.Background()
	pane := "%42"
	executor := &proto.Peer{PeerID: "repow-default-abc12345", DisplayName: "claude-1", Path: "/tmp/proj",
		Backend: proto.AgentClaudeCode, Circle: "default", Status: proto.StatusOnline, PaneID: &pane}
	reg := &fakeControlRegistry{peers: []*proto.Peer{executor}, byPane: map[string]*proto.Peer{pane: executor}}
	opener := &fakeAskOpener{deferred: true}
	runner := service.NewJobRunner(store, opener, service.NewSessionControl(reg, &fakeSpawner{pane: pane, display: "claude-1", session: "default:0"}, store))
	runner.SetSenderPeerID("repow-jobs-svc")
	work, err := store.CreateWork(ctx, state.WorkCreate{Title: "job", Circle: strp("default"), Request: map[string]any{"execution": map[string]any{
		"prompt": map[string]any{"body": "do the thing", "source": "inline"},
		"target": map[string]any{"path": "/tmp/proj", "backend": "claude-code"}, "process_scope": "per_fire", "continuity": "fresh",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := runner.RunJob(ctx, work.WorkID, true, false, nil)
	if err != nil || out == nil {
		t.Fatalf("RunJob: %v %v", out, err)
	}
	if out.State != "deferred" || out.CorrelationID == nil || *out.CorrelationID != "ask-cid-123" {
		t.Fatalf("work = %q (cid %v), want deferred with its ask", out.State, out.CorrelationID)
	}
	attempts, _ := out.Provenance["runner"].(map[string]any)["attempts"].([]any)
	if len(attempts) != 1 || attempts[0].(map[string]any)["delivery_state"] != "deferred" {
		t.Fatalf("attempts = %+v, want one deferred", attempts)
	}

	// The executor's turn starts with the prompt: it has the job.
	service.NewJobCompletion(store, nil, nil, nil, nil).OnChatTurn(ctx, executor.PeerID, "user", opener.text)
	running, err := store.GetWork(ctx, work.WorkID)
	if err != nil || running == nil || running.State != "running" {
		t.Fatalf("after its turn started: %+v %v, want running", running, err)
	}
	// The turn is the handoff: the attempt reads delivered.
	attempts, _ = running.Provenance["runner"].(map[string]any)["attempts"].([]any)
	if a := attempts[0].(map[string]any); a["delivery_state"] != "delivered" || a["status"] != "delivered" {
		t.Fatalf("attempt after its turn started = %+v, want delivered", a)
	}
}

// A deferred fire whose executor's queued copy expired says so in its status,
// read from the ask's trace by the undelivered-ask reducer (#1447, #1502), and
// can be retried; one still waiting keeps ask_deferred and cannot, as a retry
// would send its executor a second prompt.
func TestADeferredJobShowsWhyItsPromptWasNotTaken(t *testing.T) {
	ctx := context.Background()
	store, err := state.NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	h := &Hub{store: store, work: &workRoutes{store: store}}
	work, err := store.CreateWork(ctx, state.WorkCreate{Title: "job"})
	if err != nil {
		t.Fatal(err)
	}
	attemptID := "attempt-0123456789ab"
	if _, err := store.AcquireForDispatch(ctx, work.WorkID, state.AcquireOptions{RunnerOwnerID: "test", AttemptID: attemptID, IgnoreDueAt: true}); err != nil {
		t.Fatal(err)
	}
	cid, executor, deferred := "ask-0123456789abcdef0123456789abcdef", "repow-1-executor", "deferred"
	if _, err := store.UpdateAttempt(ctx, work.WorkID, attemptID, state.AttemptUpdate{Status: &deferred, Phase: &deferred, AssignedPeerID: &executor, CorrelationID: &cid}); err != nil {
		t.Fatal(err)
	}
	reason := func() any {
		out, err := h.jobStatus(ctx, work.WorkID)
		if err != nil {
			t.Fatal(err)
		}
		return out["status"].(map[string]any)["state_reason"]
	}
	if err := store.RecordTrace(ctx, cid, "ask", "created", "", cid, executor, "repow-jobs-svc", nil); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h.registerWorkRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	retry := func() int {
		code, _ := workCall(t, http.MethodPost, srv.URL+"/work/"+work.WorkID+"/retry", "{}")
		return code
	}
	if got := reason(); got != "ask_deferred" {
		t.Fatalf("waiting: state_reason = %v, want ask_deferred", got)
	}
	if code := retry(); code != http.StatusConflict {
		t.Fatalf("waiting: retry = %d, want 409", code)
	}
	if err := store.RecordTrace(ctx, cid, "ask", state.QueueExpired, "fail", cid, executor, "", nil); err != nil {
		t.Fatal(err)
	}
	if got := reason(); got != "ask_copy_expired" {
		t.Fatalf("expired: state_reason = %v, want ask_copy_expired", got)
	}
	// Past the gate: this hub has no runner to run it.
	if code := retry(); code != http.StatusServiceUnavailable {
		t.Fatalf("expired: retry = %d, want past the 409 gate", code)
	}
	again, err := store.AcquireForDispatch(ctx, work.WorkID, state.AcquireOptions{RunnerOwnerID: "test", Retry: true, IgnoreDueAt: true})
	if err != nil || again == nil || again.State != "dispatching" {
		t.Fatalf("expired: retry acquire = %+v %v, want dispatching", again, err)
	}

	// A copy the executor took is not lost, even though its turn has not
	// been seen yet: no reason, no retry.
	taken, err := store.CreateWork(ctx, state.WorkCreate{Title: "taken"})
	if err != nil {
		t.Fatal(err)
	}
	takenAttempt, takenCid := "attempt-ba9876543210", "ask-fedcba9876543210fedcba9876543210"
	if _, err := store.AcquireForDispatch(ctx, taken.WorkID, state.AcquireOptions{RunnerOwnerID: "test", AttemptID: takenAttempt, IgnoreDueAt: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateAttempt(ctx, taken.WorkID, takenAttempt, state.AttemptUpdate{Status: &deferred, Phase: &deferred, AssignedPeerID: &executor, CorrelationID: &takenCid}); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"created", state.QueueDequeued, state.QueueExpired} {
		if err := store.RecordTrace(ctx, takenCid, "ask", stage, "", takenCid, executor, "", nil); err != nil {
			t.Fatal(err)
		}
	}
	out, err := h.jobStatus(ctx, taken.WorkID)
	if err != nil || out["status"].(map[string]any)["state_reason"] != "ask_deferred" {
		t.Fatalf("taken: status = %+v %v, want ask_deferred", out, err)
	}
	if code, _ := workCall(t, http.MethodPost, srv.URL+"/work/"+taken.WorkID+"/retry", "{}"); code != http.StatusConflict {
		t.Fatalf("taken: retry = %d, want 409", code)
	}
}

// A retry of an attempt the job has moved on from answers 409, dispatching
// nothing: another retry got there first (#1523).
func TestARetryOfAnAttemptAlreadyRetriedIsAConflict(t *testing.T) {
	store := newWorkTestStore(t)
	ctx := context.Background()
	runner := service.NewJobRunner(store, &fakeAskOpener{}, nil)
	h := &Hub{store: store, work: &workRoutes{store: store, runner: runner}}
	work, err := store.CreateWork(ctx, state.WorkCreate{Title: "job"})
	if err != nil {
		t.Fatal(err)
	}
	acquired, err := store.AcquireForDispatch(ctx, work.WorkID, state.AcquireOptions{RunnerOwnerID: "test", IgnoreDueAt: true})
	if err != nil || acquired == nil {
		t.Fatal(err)
	}
	checked := h.currentAttemptID(acquired)
	failed := "failed"
	if _, err := store.UpdateAttempt(ctx, work.WorkID, checked, state.AttemptUpdate{Status: &failed}); err != nil {
		t.Fatal(err)
	}
	// Another retry moved it on to a new attempt, which failed too.
	if _, err := store.AcquireForDispatch(ctx, work.WorkID, state.AcquireOptions{RunnerOwnerID: "test", IgnoreDueAt: true, Retry: true}); err != nil {
		t.Fatal(err)
	}
	moved, _ := store.GetWork(ctx, work.WorkID)
	if _, err := store.UpdateAttempt(ctx, work.WorkID, h.currentAttemptID(moved), state.AttemptUpdate{Status: &failed}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.runAndRespond(rec, ctx, work.WorkID, true, &checked)
	if rec.Code != http.StatusConflict {
		t.Fatalf("retry of the checked attempt = %d %s, want 409", rec.Code, rec.Body.String())
	}
	if after, _ := store.GetWork(ctx, work.WorkID); h.currentAttemptID(after) != h.currentAttemptID(moved) || after.State != "failed" {
		t.Fatalf("after = %s on %s, want failed on %s", after.State, h.currentAttemptID(after), h.currentAttemptID(moved))
	}
}
