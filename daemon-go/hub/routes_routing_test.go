package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/routing"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

type traceRow struct {
	traceID, stage, status, peerID, fromPeerID string
	detail                                     map[string]any
}

// rowTracer keeps every trace row with its detail.
type rowTracer struct {
	mu   sync.Mutex
	rows []traceRow
}

func (r *rowTracer) RecordTrace(_ context.Context, traceID, _, stage, status, _, peerID, fromPeerID string, detail map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rows = append(r.rows, traceRow{traceID, stage, status, peerID, fromPeerID, detail})
	return nil
}

func (r *rowTracer) stages(traceID string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, row := range r.rows {
		if traceID == "" || row.traceID == traceID {
			out = append(out, row.stage)
		}
	}
	return out
}

func (r *rowTracer) find(traceID, stage string) []traceRow {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []traceRow
	for _, row := range r.rows {
		if (traceID == "" || row.traceID == traceID) && row.stage == stage {
			out = append(out, row)
		}
	}
	return out
}

func (r *rowTracer) decision(t *testing.T, traceID string) routing.Decision {
	t.Helper()
	rows := r.find(traceID, routing.Stage)
	if len(rows) != 1 {
		t.Fatalf("route_decision rows for %s = %d, want 1 (stages %v)", traceID, len(rows), r.stages(traceID))
	}
	d, err := routing.ParseDecision(rows[0].detail)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// stubArm returns a fixed ranking or error.
type stubArm struct {
	name   string
	scores []routing.Score
	err    error
	calls  int
	mu     sync.Mutex
}

func (s *stubArm) Name() string { return s.name }
func (s *stubArm) Rank(context.Context, routing.Input) (routing.RouterResult, error) {
	s.mu.Lock()
	s.calls++
	s.mu.Unlock()
	if s.err != nil {
		return routing.RouterResult{}, s.err
	}
	return routing.RouterResult{Scores: append([]routing.Score(nil), s.scores...)}, nil
}

type routingRig struct {
	srv    *httptest.Server
	hub    *Hub
	asks   *service.AskTracker
	tr     *rowTracer
	f      *fakeTransport
	alpha  *proto.Peer
	beta   *proto.Peer
	gamma  *proto.Peer
	other  *proto.Peer
	sub    *proto.Peer
	reg    *trickyRegistry
	router *routing.Router
}

// trickyRegistry wraps the ask fake to count snapshot reads, make a name
// ambiguous when looked up unscoped, and deny access to chosen peers (a
// snapshot gone stale between routing and authorization).
type trickyRegistry struct {
	*askFakeRegistry
	mu            sync.Mutex
	allPeersCalls int
	ambiguous     map[string]bool
	deny          map[string]bool
}

func (r *trickyRegistry) GetAllPeers() []*proto.Peer {
	r.mu.Lock()
	r.allPeersCalls++
	r.mu.Unlock()
	return r.askFakeRegistry.GetAllPeers()
}

func (r *trickyRegistry) GetPeerByName(name string, circle *string) (*proto.Peer, error) {
	if circle == nil && r.ambiguous[name] {
		return nil, errors.New("ambiguous peer name: " + name)
	}
	return r.askFakeRegistry.GetPeerByName(name, circle)
}

func (r *trickyRegistry) CheckAccess(ctx context.Context, fromPeer, toPeer string, bypass bool, circle *string) (*proto.Peer, *proto.Peer, error) {
	if r.deny[toPeer] {
		return r.lookup(fromPeer), nil, errors.New("access denied: " + toPeer)
	}
	return r.askFakeRegistry.CheckAccess(ctx, fromPeer, toPeer, bypass, circle)
}

// newRoutingRig wires a hub over five peers: alpha (sender), beta and gamma in
// alpha's circle, other in another circle, and sub, a non-addressable thread.
func newRoutingRig(t *testing.T, cfg *config.RouterConfig, arms map[string]routing.Arm) *routingRig {
	t.Helper()
	return newRoutingRigWith(t, cfg, arms, nil)
}

// newRoutingRigWith records into store (a real state db) when it is non-nil.
func newRoutingRigWith(t *testing.T, cfg *config.RouterConfig, arms map[string]routing.Arm, store *state.Store) *routingRig {
	t.Helper()
	alpha := peerWith("repow-a", "alpha", "default", proto.StatusOnline)
	beta := peerWith("repow-b", "beta", "default", proto.StatusOnline)
	gamma := peerWith("repow-c", "gamma", "default", proto.StatusOnline)
	other := peerWith("repow-o", "other", "elsewhere", proto.StatusOnline)
	sub := peerWith("repow-s", "sub", "default", proto.StatusOnline)
	alpha.Path, alpha.Backend, alpha.Description = "/src/alpha", proto.AgentType("claude-code"), "writing the parser"
	beta.Path, beta.Backend, beta.TurnState, beta.Description = "/src/beta", proto.AgentType("codex"), proto.TurnIdle, "reviewing PR 12"
	sub.Provenance = proto.Provenance{Addressable: false, AddressableReason: "sub-agent thread"}
	for _, p := range []*proto.Peer{alpha, beta, gamma, other} {
		p.Provenance = proto.DefaultProvenance()
	}
	reg := &trickyRegistry{askFakeRegistry: newAskFakeRegistry(alpha, beta, gamma, other, sub), ambiguous: map[string]bool{}, deny: map[string]bool{}}
	f := &fakeTransport{ackFrame: map[string]any{"status": "accepted"}}
	asks := service.NewAskTracker(0)
	tr := &rowTracer{}
	h := &Hub{deliveryTraces: tr}
	if store != nil {
		h.deliveryTraces = store
		h.WithReadDeps(asks, store)
		historyCtx, stopHistory := context.WithCancel(context.Background())
		h.StartRoutingHistory(historyCtx)
		t.Cleanup(func() {
			stopHistory()
			h.StopRoutingHistory(time.Second)
		})
	}
	h.WithAskLifecycle(asks, service.NewPeerDelivery(reg, newRouterWithFake(f), f, asks, nil), reg)
	var router *routing.Router
	if cfg != nil {
		var err error
		router, err = routing.NewRouter(*cfg, arms)
		if err != nil {
			t.Fatal(err)
		}
		h.WithRouting(router)
	}
	mux := http.NewServeMux()
	h.registerAskLifecycleRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &routingRig{srv, h, asks, tr, f, alpha, beta, gamma, other, sub, reg, router}
}

func (r *routingRig) ask(t *testing.T, req AskRequest) (int, AskResponse, string) {
	t.Helper()
	resp := postJSON(t, r.srv.URL+"/ask", req)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out AskResponse
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out, string(raw)
}

func (r *routingRig) deliveredText(t *testing.T) string {
	t.Helper()
	raw, _ := json.Marshal(r.f.lastFrame)
	return string(raw)
}

func recordCfg() *config.RouterConfig {
	cfg := config.Defaults().Routing
	cfg.Record = true
	return &cfg
}

// The flag-off contract: wiring the router with default config changes
// nothing a client or the trace ledger can see.
func TestRoutingDefaultsLeaveAskUnchanged(t *testing.T) {
	want := []string{"created", "resolved_peer", "routed", "thread_input_accepted", "acked", "closed"}
	for name, cfg := range map[string]*config.RouterConfig{"unwired": nil, "defaults": ptr(config.Defaults().Routing)} {
		t.Run(name, func(t *testing.T) {
			rig := newRoutingRig(t, cfg, nil)
			status, out, raw := rig.ask(t, AskRequest{FromPeer: "alpha", ToPeer: "beta", Text: "hi"})
			if status != http.StatusOK || strings.Contains(raw, "routing") {
				t.Fatalf("status %d body %s", status, raw)
			}
			reply := "ok"
			postJSON(t, rig.srv.URL+"/ack", AckRequest{CorrelationID: out.CorrelationID, Message: &reply}).Body.Close()
			if got := rig.tr.stages(""); !equalStrings(got, want) {
				t.Fatalf("stages = %v, want %v", got, want)
			}
			for _, row := range rig.tr.find("", "closed") {
				if _, ok := row.detail["time_to_close_ms"]; ok {
					t.Fatalf("closed detail gained outcome fields with recording off: %v", row.detail)
				}
			}
			if strings.Contains(rig.deliveredText(t), "routed by") {
				t.Fatal("explicit ask carried a routing note")
			}
			// The uninstrumented path must not snapshot the mesh at all, even
			// for an ask that fails resolution.
			rig.ask(t, AskRequest{FromPeer: "alpha", ToPeer: "nobody", Text: "x"})
			if rig.reg.allPeersCalls != 0 || len(rig.tr.find("", routing.Stage)) != 0 {
				t.Fatalf("flag off: %d snapshot reads, %d decision rows", rig.reg.allPeersCalls, len(rig.tr.find("", routing.Stage)))
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

func TestRecordedAskSnapshotsCandidatesAndOutcome(t *testing.T) {
	rig := newRoutingRig(t, recordCfg(), nil)
	status, out, _ := rig.ask(t, AskRequest{FromPeer: "alpha", ToPeer: "beta", Text: "can you review?"})
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	reply := "done"
	postJSON(t, rig.srv.URL+"/ack", AckRequest{CorrelationID: out.CorrelationID, Message: &reply}).Body.Close()

	stages := rig.tr.stages(out.CorrelationID)
	if stages[0] != routing.Stage {
		t.Fatalf("route_decision must be the first stage, got %v", stages)
	}
	d := rig.tr.decision(t, out.CorrelationID)
	if d.Schema != routing.SchemaV1 || d.Surface != routing.SurfaceAsk || d.Arm != routing.ArmExplicit || d.Mode != config.RouterModeOff {
		t.Fatalf("header = %+v", d)
	}
	if d.Declared.Resolution != routing.ResolutionResolved || *d.Declared.PeerID != "repow-b" || *d.Declared.Raw != "beta" {
		t.Fatalf("declared = %+v", d.Declared)
	}
	if d.Chosen == nil || d.Chosen.PeerID != "repow-b" {
		t.Fatalf("chosen = %+v", d.Chosen)
	}
	if d.Sender == nil || d.Sender.PeerID != "repow-a" || d.Sender.Description != "writing the parser" {
		t.Fatalf("sender = %+v", d.Sender)
	}
	if d.Request.Text != "can you review?" || !d.Request.TextRecorded || len(d.Request.TextSHA256) != 64 {
		t.Fatalf("request = %+v", d.Request)
	}
	access := map[string]string{}
	for _, c := range d.Candidates {
		access[c.PeerID] = c.Access
	}
	wantAccess := map[string]string{"repow-b": "ok", "repow-c": "ok", "repow-o": "circle_boundary", "repow-s": "not_addressable"}
	if len(access) != len(wantAccess) {
		t.Fatalf("candidates = %v (sender must be excluded)", access)
	}
	for id, want := range wantAccess {
		if access[id] != want {
			t.Fatalf("access[%s] = %q, want %q", id, access[id], want)
		}
	}
	beta := d.Candidates[0]
	if beta.PeerID != "repow-b" || beta.Backend != "codex" || beta.Project != "beta" || beta.TurnState != "idle" || beta.Description != "reviewing PR 12" {
		t.Fatalf("beta snapshot = %+v", beta)
	}
	closed := rig.tr.find(out.CorrelationID, "closed")
	if len(closed) != 1 || closed[0].detail["time_to_close_ms"] == nil {
		t.Fatalf("closed outcome = %+v", closed)
	}
}

func TestRecordTextOffKeepsOnlyHash(t *testing.T) {
	cfg := recordCfg()
	cfg.RecordText = false
	rig := newRoutingRig(t, cfg, nil)
	_, out, _ := rig.ask(t, AskRequest{FromPeer: "alpha", ToPeer: "beta", Text: "secret plan"})
	d := rig.tr.decision(t, out.CorrelationID)
	if d.Request.Text != "" || d.Request.TextRecorded || len(d.Request.TextSHA256) != 64 {
		t.Fatalf("request = %+v", d.Request)
	}
}

func TestRecordedFailedResolutionStillTraces(t *testing.T) {
	rig := newRoutingRig(t, recordCfg(), nil)
	for _, tc := range []struct {
		to, reason, resolution string
		status                 int
	}{
		{"nobody", "unknown", routing.ResolutionUnknown, http.StatusNotFound},
		{"sub", "not_addressable", routing.ResolutionResolved, http.StatusConflict},
	} {
		rig.tr.rows = nil
		status, _, _ := rig.ask(t, AskRequest{FromPeer: "alpha", ToPeer: tc.to, Text: "x"})
		if status != tc.status {
			t.Fatalf("%s: status %d, want %d", tc.to, status, tc.status)
		}
		if got := rig.tr.stages(""); !equalStrings(got, []string{routing.Stage, "route_failed"}) {
			t.Fatalf("%s: stages %v", tc.to, got)
		}
		failed := rig.tr.find("", "route_failed")[0]
		if failed.detail["reason"] != tc.reason {
			t.Fatalf("%s: reason %v", tc.to, failed.detail["reason"])
		}
		d := rig.tr.decision(t, failed.traceID)
		if d.Declared.Resolution != tc.resolution || d.Chosen != nil {
			t.Fatalf("%s: decision %+v", tc.to, d.Declared)
		}
	}
	if rig.asks.OpenCount() != 0 {
		t.Fatal("failed asks registered")
	}
}

func TestShadowArmsSampledAndRecordedAfterDelivery(t *testing.T) {
	cfg := recordCfg()
	cfg.ShadowArms = []string{"random", "paid"}
	cfg.SampleEvery = map[string]int{"paid": 2}
	paid := &stubArm{name: "paid", scores: []routing.Score{{PeerID: "repow-c", Score: 0.9}}}
	arms := map[string]routing.Arm{"random": routing.Random{}, "paid": paid}
	rig := newRoutingRig(t, cfg, arms)

	var cids []string
	for i := 0; i < 3; i++ {
		_, out, _ := rig.ask(t, AskRequest{FromPeer: "alpha", ToPeer: "beta", Text: "x"})
		cids = append(cids, out.CorrelationID)
		if rig.f.lastTarget != "repow-b" {
			t.Fatalf("shadow mode must deliver to the declared target, got %s", rig.f.lastTarget)
		}
	}
	rig.hub.waitShadow()
	wantPlans := [][]string{{"random", "paid"}, {"random"}, {"random", "paid"}}
	for i, cid := range cids {
		d := rig.tr.decision(t, cid)
		if !equalStrings(d.ShadowPlanned, wantPlans[i]) || d.Arm != routing.ArmExplicit {
			t.Fatalf("ask %d planned %v arm %s", i, d.ShadowPlanned, d.Arm)
		}
		if d.ShadowSampleEvery["paid"] != 2 && len(wantPlans[i]) == 2 {
			t.Fatalf("ask %d sample_every %v", i, d.ShadowSampleEvery)
		}
		shadows := rig.tr.find(cid, routing.ShadowStage)
		if len(shadows) != len(wantPlans[i]) {
			t.Fatalf("ask %d shadow rows %d", i, len(shadows))
		}
	}
	if paid.calls != 2 {
		t.Fatalf("paid arm ran %d times, want 2", paid.calls)
	}
	if strings.Contains(rig.deliveredText(t), "routed by") {
		t.Fatal("shadow decision leaked into delivery")
	}
}

func liveCfg(arm string) *config.RouterConfig {
	cfg := recordCfg()
	cfg.Strategy = arm
	return cfg
}

func TestLiveRouteDeliversArmPickVisibly(t *testing.T) {
	arm := &stubArm{name: "stub", scores: []routing.Score{{PeerID: "repow-c", Score: 0.81}, {PeerID: "repow-b", Score: 0.2}}}
	rig := newRoutingRig(t, liveCfg("stub"), map[string]routing.Arm{"stub": arm})
	status, out, _ := rig.ask(t, AskRequest{FromPeer: "alpha", ToPeerOmitted: true, Text: "who owns the lexer?"})
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	if rig.f.lastTarget != "repow-c" {
		t.Fatalf("delivered to %s, want arm pick repow-c", rig.f.lastTarget)
	}
	if out.Routing == nil || out.Routing.RoutedTo != "gamma" || out.Routing.Arm != "stub" || out.Routing.Fallback {
		t.Fatalf("routing = %+v", out.Routing)
	}
	text := rig.deliveredText(t)
	if !strings.Contains(text, "[routed by stub because you scored 0.81, the highest of 2 candidates (next 0.20)") {
		t.Fatalf("delivery note missing: %s", text)
	}
	d := rig.tr.decision(t, out.CorrelationID)
	if d.Mode != config.RouterModeLive || d.Arm != "stub" || d.Router == nil || d.Chosen.PeerID != "repow-c" || d.Declared.Resolution != routing.ResolutionAbsent {
		t.Fatalf("decision = %+v router %+v", d, d.Router)
	}
}

func TestLiveRouteFailsClosedToFallback(t *testing.T) {
	cases := map[string]*stubArm{
		"arm error":       {name: "stub", err: errors.New("boom")},
		"ineligible pick": {name: "stub", scores: []routing.Score{{PeerID: "repow-o", Score: 1}}},
	}
	for name, arm := range cases {
		t.Run(name, func(t *testing.T) {
			rig := newRoutingRig(t, liveCfg("stub"), map[string]routing.Arm{"stub": arm})
			status, out, _ := rig.ask(t, AskRequest{FromPeer: "alpha", ToPeerOmitted: true, FallbackTo: "beta", Text: "x"})
			if status != http.StatusOK || rig.f.lastTarget != "repow-b" {
				t.Fatalf("status %d delivered to %s", status, rig.f.lastTarget)
			}
			if out.Routing == nil || !out.Routing.Fallback || out.Routing.RoutedTo != "beta" {
				t.Fatalf("routing = %+v", out.Routing)
			}
			if !strings.Contains(rig.deliveredText(t), "[routing: stub failed (") {
				t.Fatalf("fallback not visible in delivery: %s", rig.deliveredText(t))
			}
			d := rig.tr.decision(t, out.CorrelationID)
			if !d.Router.Fallback || d.Router.FallbackReason == "" || *d.Declared.PeerID != "repow-b" {
				t.Fatalf("decision router %+v declared %+v", d.Router, d.Declared)
			}
		})
	}
}

func TestLiveRouteWithoutFallbackRefusesLoudly(t *testing.T) {
	arm := &stubArm{name: "stub", err: errors.New("down")}
	rig := newRoutingRig(t, liveCfg("stub"), map[string]routing.Arm{"stub": arm})
	status, _, raw := rig.ask(t, AskRequest{FromPeer: "alpha", ToPeerOmitted: true, Text: "x"})
	if status != http.StatusServiceUnavailable || !strings.Contains(raw, "router_unavailable") {
		t.Fatalf("status %d body %s", status, raw)
	}
	if rig.f.lastTarget != "" || rig.asks.OpenCount() != 0 {
		t.Fatal("a failed route must not deliver or register")
	}
	if got := rig.tr.stages(""); !equalStrings(got, []string{routing.Stage, "route_failed"}) {
		t.Fatalf("stages %v", got)
	}
}

// @route was the reserved address of the experiment's live mode. It is gone:
// under any strategy it is an ordinary name, and only an absent to_peer
// reaches the strategy.
func TestRouteTargetIsAnOrdinaryName(t *testing.T) {
	for _, to := range []string{"@route", " @Route ", "@ROUTE"} {
		arm := &stubArm{name: "stub", scores: []routing.Score{{PeerID: "repow-c", Score: 1}}}
		rig := newRoutingRig(t, liveCfg("stub"), map[string]routing.Arm{"stub": arm})
		status, _, raw := rig.ask(t, AskRequest{FromPeer: "alpha", ToPeer: to, Text: "x"})
		if status != http.StatusNotFound || arm.calls != 0 || !strings.Contains(raw, "Unknown peer: "+to) {
			t.Fatalf("%q: status %d calls %d body %s", to, status, arm.calls, raw)
		}
	}
}

// The static track end to end: asks recorded into a real state db in shadow
// mode replay offline, both by re-running an arm and from the shadow rows.
func TestRecordedAsksReplayFromStateDB(t *testing.T) {
	store, err := state.NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg := recordCfg()
	cfg.ShadowArms = []string{"oracle-ish"}
	cfg.SampleEvery = map[string]int{"oracle-ish": 2}
	arm := &stubArm{name: "oracle-ish", scores: []routing.Score{{PeerID: "repow-b", Score: 0.9}, {PeerID: "repow-c", Score: 0.1}}}
	rig := newRoutingRigWith(t, cfg, map[string]routing.Arm{"oracle-ish": arm}, store)

	for _, to := range []string{"beta", "gamma", "beta", "nobody"} {
		rig.ask(t, AskRequest{FromPeer: "alpha", ToPeer: to, Text: "x"})
	}
	rig.hub.waitShadow()

	ctx := context.Background()
	examples, err := routing.LoadExamples(ctx, store, time.Time{})
	if err != nil || len(examples) != 4 {
		t.Fatalf("examples = %d, %v", len(examples), err)
	}
	recorded, _ := routing.Replay(ctx, examples, "oracle-ish", nil, routing.Options{Recorded: true})
	// Sampled on asks 1 and 3 (both to beta, both hits); ask 2 unsampled; ask 4 unresolved.
	if recorded.Scored != 2 || recorded.Hit1 != 2 || recorded.Skipped[routing.SkipNotSampled] != 1 || recorded.Skipped[routing.SkipNoDeclaredTarget] != 1 {
		t.Fatalf("recorded replay = %+v", recorded)
	}
	router, err := routing.NewRouter(*cfg, map[string]routing.Arm{"oracle-ish": arm})
	if err != nil {
		t.Fatal(err)
	}
	rerun, _ := routing.Replay(ctx, examples, "oracle-ish", func(ctx context.Context, in routing.Input) routing.RouterResult {
		return router.Run(ctx, "oracle-ish", in)
	}, routing.Options{})
	// Re-run scores every labelled ask: beta, gamma, beta → 2 hits of 3.
	if rerun.Scored != 3 || rerun.Hit1 != 2 || rerun.Hit3 != 3 {
		t.Fatalf("rerun replay = %+v", rerun)
	}
}

type panicky struct{ name string }

func (p panicky) Name() string { return p.name }
func (p panicky) Rank(context.Context, routing.Input) (routing.RouterResult, error) {
	panic("provider sdk bug")
}

func shadowCfg(arms ...string) *config.RouterConfig {
	cfg := recordCfg()
	cfg.ShadowArms = arms
	return cfg
}

func TestShadowPanicIsContainedAndLaterArmsRun(t *testing.T) {
	rig := newRoutingRig(t, shadowCfg("boom", "random"), map[string]routing.Arm{"boom": panicky{"boom"}, "random": routing.Random{}})
	status, out, _ := rig.ask(t, AskRequest{FromPeer: "alpha", ToPeer: "beta", Text: "x"})
	rig.hub.waitShadow()
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	byArm := map[string]routing.RouterResult{}
	for _, row := range rig.tr.find(out.CorrelationID, routing.ShadowStage) {
		var res routing.RouterResult
		raw, _ := json.Marshal(row.detail)
		_ = json.Unmarshal(raw, &res)
		byArm[res.Arm] = res
	}
	if byArm["boom"].FallbackReason != routing.FallbackPanic || byArm["random"].Fallback {
		t.Fatalf("shadow rows = %+v", byArm)
	}
}

func TestShadowPoolSaturationIsRecordedNotQueued(t *testing.T) {
	cfg := shadowCfg("jev-both")
	cfg.Jev.Model = "jev-1.13.0"
	rig := newRoutingRig(t, cfg, nil)
	for rig.router.TryAcquireShadow() {
	}
	_, out, _ := rig.ask(t, AskRequest{FromPeer: "alpha", ToPeer: "beta", Text: "x"})
	rig.hub.waitShadow()
	if rows := rig.tr.find(out.CorrelationID, routing.ShadowStage); len(rows) != 0 {
		t.Fatalf("saturation must not write rows on the request path: %+v", rows)
	}
	d := rig.tr.decision(t, out.CorrelationID)
	if len(d.ShadowSkipped) != 1 || d.ShadowSkipped[0].FallbackReason != routing.FallbackSaturated || d.ShadowSkipped[0].Model != "jev-1.13.0" {
		t.Fatalf("skipped = %+v", d.ShadowSkipped)
	}
}

func TestPlannedShadowsRunWhenDeliveryFails(t *testing.T) {
	rig := newRoutingRig(t, shadowCfg("random"), map[string]routing.Arm{"random": routing.Random{}})
	rig.f.ackFrame = map[string]any{"status": "rejected", "detail": "pane gone"}
	status, _, _ := rig.ask(t, AskRequest{FromPeer: "alpha", ToPeer: "beta", Text: "x"})
	rig.hub.waitShadow()
	if status != http.StatusServiceUnavailable {
		t.Fatalf("status %d", status)
	}
	d := rig.tr.find("", routing.Stage)
	if len(d) != 1 {
		t.Fatalf("decisions %d", len(d))
	}
	cid := d[0].traceID
	if rows := rig.tr.find(cid, routing.ShadowStage); len(rows) != 1 || rows[0].detail["fallback"] == true {
		t.Fatalf("shadow must run for a failed delivery: %+v", rows)
	}
	closed := rig.tr.find(cid, "closed")
	if len(closed) != 1 || closed[0].detail["close_reason"] != "send_failed" || closed[0].detail["time_to_close_ms"] == nil {
		t.Fatalf("send_failed close must carry outcome fields: %+v", closed)
	}
}

// failingTracer rejects writes under a cancelled context, as SQLite would.
type failingTracer struct{ rowTracer }

func (f *failingTracer) RecordTrace(ctx context.Context, traceID, kind, stage, status, deliveryID, peerID, fromPeerID string, detail map[string]any) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return f.rowTracer.RecordTrace(ctx, traceID, kind, stage, status, deliveryID, peerID, fromPeerID, detail)
}

func TestAuditRowsSurviveCallerCancellation(t *testing.T) {
	rig := newRoutingRig(t, recordCfg(), nil)
	ft := &failingTracer{}
	rig.hub.deliveryTraces = ft
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cid, d := rig.hub.beginDecision(ctx, askAttempt{surface: routing.SurfaceAsk, fromPeer: "alpha", text: "x"}, false)
	rig.hub.recordRouteFailure(ctx, cid, d, "repow-a", "unknown", errors.New("Unknown peer"))
	if got := ft.stages(cid); !equalStrings(got, []string{routing.Stage, "route_failed"}) {
		t.Fatalf("a cancelled caller lost ledger rows: %v", got)
	}
}

func TestAmbiguousSenderNeverListsItself(t *testing.T) {
	rig := newRoutingRig(t, recordCfg(), nil)
	rig.reg.ambiguous["alpha"] = true
	_, out, _ := rig.ask(t, AskRequest{FromPeer: "alpha", ToPeer: "beta", Text: "x"})
	d := rig.tr.decision(t, out.CorrelationID)
	if d.Sender == nil || d.Sender.PeerID != "repow-a" {
		t.Fatalf("sender should be the peer CheckAccess resolved: %+v", d.Sender)
	}
	for _, c := range d.Candidates {
		if c.PeerID == "repow-a" {
			t.Fatal("sender listed as its own candidate")
		}
	}

	// A failure before CheckAccess has no resolved sender: exclude by name.
	rig.tr.rows = nil
	rig.ask(t, AskRequest{FromPeer: "alpha", ToPeer: "nobody", Text: "x"})
	failed := rig.tr.find("", routing.Stage)
	d, _ = routing.ParseDecision(failed[0].detail)
	for _, c := range d.Candidates {
		if c.PeerID == "repow-a" {
			t.Fatal("unresolved sender listed as a candidate")
		}
	}
}

func TestLiveStalePickWithoutFallbackIsRecordedAsFallback(t *testing.T) {
	arm := &stubArm{name: "stub", scores: []routing.Score{{PeerID: "repow-c", Score: 0.9}}}
	rig := newRoutingRig(t, liveCfg("stub"), map[string]routing.Arm{"stub": arm})
	rig.reg.deny["repow-c"] = true
	status, _, _ := rig.ask(t, AskRequest{FromPeer: "alpha", ToPeerOmitted: true, Text: "x"})
	if status != http.StatusForbidden || rig.f.lastTarget != "" {
		t.Fatalf("status %d delivered to %q", status, rig.f.lastTarget)
	}
	d, _ := routing.ParseDecision(rig.tr.find("", routing.Stage)[0].detail)
	if d.Router == nil || !d.Router.Fallback || !strings.HasPrefix(d.Router.FallbackReason, "stale_pick:") {
		t.Fatalf("router = %+v", d.Router)
	}
}

// Codex's reproductions: a provider whose 422 body echoes the ask and our
// key, raw and in encodings no redactor would catch. The ledger keeps no body
// at all, so no variant can reach the persisted route_shadow row or replay's
// export, whatever record_text says; the structured attribution survives.
func TestProviderErrorBodiesNeverReachTheLedger(t *testing.T) {
	const askSentinel, keySentinel = "ASK_SENTINEL_7c1e", "KEY_SENTINEL_44ab"
	percent := func(s string) string {
		var b strings.Builder
		for _, c := range []byte(s) {
			fmt.Fprintf(&b, "%%%02X", c)
		}
		return b.String()
	}
	bodies := map[string]func(r *http.Request, req []byte) string{
		"echo": func(r *http.Request, req []byte) string {
			return fmt.Sprintf(`{"echo":"Authorization: %s","ask":%q}`, r.Header.Get("Authorization"), req)
		},
		"url-encoded": func(*http.Request, []byte) string {
			return fmt.Sprintf(`{"invalid_key":"%s","ask":"%s"}`, percent(keySentinel), percent(askSentinel))
		},
		"json-escaped": func(*http.Request, []byte) string {
			return `{"invalid_key":"\u004bEY_SENTINEL_44ab","ask":"\u0041SK_SENTINEL_7c1e"}`
		},
		"padded": func(*http.Request, []byte) string {
			return fmt.Sprintf(`{"padding":"%s","key":"%s","ask":"%s"}`, strings.Repeat("x", 167), keySentinel, askSentinel)
		},
		"lowercase bearer": func(*http.Request, []byte) string {
			return `{"echo":"authorization: bearer ` + keySentinel + `"}`
		},
	}
	for name, body := range bodies {
		for _, recordText := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/record_text=%v", name, recordText), func(t *testing.T) {
				provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					raw, _ := io.ReadAll(r.Body)
					w.WriteHeader(http.StatusUnprocessableEntity)
					_, _ = io.WriteString(w, body(r, raw))
				}))
				defer provider.Close()
				store, err := state.NewStore(filepath.Join(t.TempDir(), "state.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close()
				cfg := recordCfg()
				cfg.RecordText = recordText
				cfg.ShadowArms = []string{"jev-attested"}
				cfg.Jev = config.RouterModel{APIKey: keySentinel, Model: "jev-1.13.0", BaseURL: provider.URL}
				rig := newRoutingRigWith(t, cfg, nil, store)
				_, out, _ := rig.ask(t, AskRequest{FromPeer: "alpha", ToPeer: "beta", Text: "please route " + askSentinel})
				rig.hub.waitShadow()

				ctx := context.Background()
				stages, err := store.StagesFor(ctx, out.CorrelationID)
				if err != nil {
					t.Fatal(err)
				}
				var shadow map[string]any
				for _, st := range stages {
					if st.Stage == routing.ShadowStage {
						shadow = st.Detail
					}
				}
				persisted, _ := json.Marshal(shadow)
				if _, has := shadow["error"]; has || shadow == nil {
					t.Fatalf("route_shadow row must carry no error body field: %s", persisted)
				}
				if shadow["http_status"] != float64(422) || shadow["provider"] != "jev" ||
					shadow["fallback_reason"] != routing.FallbackRequestError || shadow["error_code"] != "other" {
					t.Fatalf("structured attribution lost: %s", persisted)
				}
				examples, err := routing.LoadExamples(ctx, store, time.Time{})
				if err != nil {
					t.Fatal(err)
				}
				rep, rows := routing.Replay(ctx, examples, "jev-attested", nil, routing.Options{Recorded: true})
				exported, _ := json.Marshal(struct {
					Rows   []routing.Result
					Report routing.Report
				}{rows, rep})
				for where, text := range map[string]string{"state.db route_shadow": string(persisted), "replay export": string(exported)} {
					for _, sentinel := range []string{askSentinel, keySentinel, "KEY_SENTINEL", "SK_SENTINEL", percent("KEY")} {
						if strings.Contains(text, sentinel) {
							t.Fatalf("%s leaked %s: %s", where, sentinel, text)
						}
					}
				}
				if r := rows[0]; r.FallbackStatus != 422 || r.FallbackProvider != "jev" || r.FallbackCode != "other" || r.FallbackReason != routing.FallbackRequestError {
					t.Fatalf("exported attribution = %+v", r)
				}
			})
		}
	}
}

// Explicit-first is the coordinator's, not the strategy's: under a non-static
// strategy whose arm always picks gamma, a named target is resolved as named
// and a named target that fails (unknown, ambiguous, denied, not
// addressable) fails as named. The strategy is never consulted.
func TestStrategyNeverOverridesANamedTarget(t *testing.T) {
	cases := []struct {
		name   string
		to     string
		setup  func(*routingRig)
		status int
	}{
		{"resolves", "beta", nil, http.StatusOK},
		{"unknown", "nobody", nil, http.StatusNotFound},
		{"ambiguous", "beta", func(r *routingRig) { r.reg.ambiguous["beta"] = true }, http.StatusConflict},
		{"denied", "beta", func(r *routingRig) { r.reg.deny["repow-b"] = true }, http.StatusForbidden},
		{"not addressable", "sub", nil, http.StatusConflict},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			arm := &stubArm{name: "stub", scores: []routing.Score{{PeerID: "repow-c", Score: 1}}}
			rig := newRoutingRig(t, liveCfg("stub"), map[string]routing.Arm{"stub": arm})
			if c.setup != nil {
				c.setup(rig)
			}
			status, out, _ := rig.ask(t, AskRequest{FromPeer: "alpha", ToPeer: c.to, FallbackTo: "gamma", Text: "x"})
			if status != c.status || arm.calls != 0 || out.Routing != nil {
				t.Fatalf("status %d (want %d), strategy calls %d, routing %+v", status, c.status, arm.calls, out.Routing)
			}
			if c.status == http.StatusOK && rig.f.lastTarget != "repow-b" {
				t.Fatalf("delivered to %s, want the named repow-b", rig.f.lastTarget)
			}
			if c.status != http.StatusOK && rig.f.lastTarget != "" {
				t.Fatalf("failed named ask delivered to %s", rig.f.lastTarget)
			}
		})
	}
}

func TestStrategyAndRecordedMode(t *testing.T) {
	var unwired *routing.Router
	if unwired.Strategy() != routing.StrategyStatic || unwired.Mode() != config.RouterModeOff {
		t.Fatalf("unwired: strategy %q mode %q", unwired.Strategy(), unwired.Mode())
	}
	for _, c := range []struct {
		strategy    string
		shadows     []string
		strat, mode string
	}{
		{"", nil, routing.StrategyStatic, config.RouterModeOff},
		{routing.StrategyStatic, nil, routing.StrategyStatic, config.RouterModeOff},
		{routing.StrategyStatic, []string{"stub"}, routing.StrategyStatic, config.RouterModeShadow},
		{"stub", nil, "stub", config.RouterModeLive},
		{"stub", []string{"stub"}, "stub", config.RouterModeLive},
	} {
		cfg := recordCfg()
		cfg.Strategy, cfg.ShadowArms = c.strategy, c.shadows
		r, err := routing.NewRouter(*cfg, map[string]routing.Arm{"stub": &stubArm{name: "stub"}})
		if err != nil {
			t.Fatal(err)
		}
		if r.Strategy() != c.strat || r.Mode() != c.mode {
			t.Fatalf("%+v: strategy %q mode %q", c, r.Strategy(), r.Mode())
		}
	}
	if _, err := routing.NewRouter(config.RouterConfig{Strategy: "jev-atested"}, map[string]routing.Arm{}); err == nil {
		t.Fatal("unknown strategy accepted")
	}
}

// roleFlipArm picks gamma and, while ranking, turns it into a service peer:
// the snapshot said agent, the registry now says service.
type roleFlipArm struct{ rig **routingRig }

func (roleFlipArm) Name() string { return "flip" }
func (a roleFlipArm) Rank(context.Context, routing.Input) (routing.RouterResult, error) {
	(*a.rig).gamma.Role = proto.RoleService
	return routing.RouterResult{Scores: []routing.Score{{PeerID: "repow-c", Score: 1}}}, nil
}

// The selection policy is enforced at authorization, on the peer as it is
// now, not only through the snapshot the arm saw: a pick that became a
// service peer is a stale pick, and falls back.
func TestRoutedPickIsCheckedAgainstPolicyAtAuthorization(t *testing.T) {
	var rig *routingRig
	rig = newRoutingRig(t, liveCfg("flip"), map[string]routing.Arm{"flip": roleFlipArm{&rig}})
	status, out, raw := rig.ask(t, AskRequest{FromPeer: "alpha", ToPeerOmitted: true, FallbackTo: "beta", Text: "x"})
	if status != http.StatusOK || rig.f.lastTarget != "repow-b" {
		t.Fatalf("status %d delivered to %s body %s", status, rig.f.lastTarget, raw)
	}
	if out.Routing == nil || !out.Routing.Fallback || out.Routing.FallbackReason != "stale_pick:"+routing.AccessServiceExcluded {
		t.Fatalf("routing = %+v", out.Routing)
	}
	if d := rig.tr.decision(t, out.CorrelationID); d.SelectionPolicy != routing.PolicyExcludeServiceTargets {
		t.Fatalf("selection policy %q", d.SelectionPolicy)
	}
}

// Named asks carry no selection policy and never mark a peer
// service_excluded: explicit rows read exactly as before the policy.
func TestNamedAskSnapshotsCarryNoSelectionPolicy(t *testing.T) {
	rig := newRoutingRig(t, liveCfg("stub"), map[string]routing.Arm{"stub": &stubArm{name: "stub"}})
	rig.gamma.Role = proto.RoleService
	_, out, _ := rig.ask(t, AskRequest{FromPeer: "alpha", ToPeer: "gamma", Text: "x"})
	d := rig.tr.decision(t, out.CorrelationID)
	if d.SelectionPolicy != "" || d.Arm != routing.ArmExplicit {
		t.Fatalf("named decision policy %q arm %q", d.SelectionPolicy, d.Arm)
	}
	for _, c := range d.Candidates {
		if c.Access == routing.AccessServiceExcluded {
			t.Fatalf("named ask snapshot excluded %s", c.PeerID)
		}
	}
}

// The wire invariant: a request that decodes a non-empty to_peer can never
// be targetless, whatever spelling the decoder accepted.
func TestDecodedTargetIsNeverTargetless(t *testing.T) {
	for _, body := range []string{
		`{"to_peer":"beta"}`, `{"TO_PEER":"beta"}`, `{"To_Peer":"beta"}`, `{"to_PEER":"beta"}`,
		`{"to_peer":null,"TO_PEER":"beta"}`, `{"TO_PEER":"beta","to_peer":""}`,
	} {
		var req AskRequest
		if err := json.Unmarshal([]byte(body), &req); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if req.ToPeerOmitted || (req.ToPeer != "" && req.ToPeerOmitted) {
			t.Fatalf("%s decoded to_peer %q but is targetless", body, req.ToPeer)
		}
	}
	for _, body := range []string{`{"toPeer":"beta"}`, `{"to-peer":"beta"}`, `{"TOPEER":"beta"}`} {
		var req AskRequest
		if err := json.Unmarshal([]byte(body), &req); err == nil {
			t.Fatalf("%s accepted as %+v", body, req)
		}
	}
	var req AskRequest
	if err := json.Unmarshal([]byte(`{"from_peer":"alpha","text":"x"}`), &req); err != nil || !req.ToPeerOmitted {
		t.Fatalf("absent to_peer: omitted %t err %v", req.ToPeerOmitted, err)
	}
}

// Each candidate carries how many asks were ever addressed to it, read from
// the durable stores (journal and trace ledger, once per correlation id) and
// kept current as asks are registered; the scored ask never counts itself.
func TestRecordedDecisionCarriesPriorAskCounts(t *testing.T) {
	store, err := state.NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	old := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	for _, e := range []struct{ cid, from, to string }{{"ask-j1", "repow-a", "repow-b"}, {"ask-j2", "repow-x", "repow-b"}, {"ask-both", "repow-a", "repow-c"}, {"ask-j3", "repow-b", "repow-c"}} {
		if err := store.AppendEvent(ctx, peer.Event{Type: "ask", Timestamp: old, Payload: map[string]any{"correlation_id": e.cid, "from_peer_id": e.from, "to_peer_id": e.to}}); err != nil {
			t.Fatal(err)
		}
	}
	// ask-both is in the ledger too (the overlap), ask-t1 only there.
	for _, tr := range [][4]string{{"ask-both", "repow-a", "repow-c", "created"}, {"ask-t1", "repow-a", "repow-b", "created"}} {
		if err := store.RecordTrace(ctx, tr[0], "ask", tr[3], "ok", tr[0], tr[2], tr[1], nil); err != nil {
			t.Fatal(err)
		}
	}
	rig := newRoutingRigWith(t, recordCfg(), nil, store)
	rig.hub.history.waitLoaded(t) // the load runs in the background; decisions never wait for it
	prior := func(d routing.Decision, id string) (total, fromSender int) {
		t.Helper()
		for _, c := range d.Candidates {
			if c.PeerID == id {
				if c.PriorAsksTotal == nil || c.PriorAsksFromSender == nil {
					t.Fatalf("%s carries no prior-ask counts: %+v", id, c)
				}
				return *c.PriorAsksTotal, *c.PriorAsksFromSender
			}
		}
		t.Fatalf("%s not a candidate", id)
		return 0, 0
	}
	_, first, _ := rig.ask(t, AskRequest{FromPeer: "alpha", ToPeer: "beta", Text: "one"})
	d := storedDecision(t, store, first.CorrelationID)
	if total, fs := prior(d, "repow-b"); total != 3 || fs != 2 {
		t.Fatalf("beta before the first ask: total %d from sender %d, want 3 and 2", total, fs)
	}
	if total, fs := prior(d, "repow-c"); total != 2 || fs != 1 {
		t.Fatalf("gamma (journal and ledger overlap): total %d from sender %d, want 2 and 1", total, fs)
	}
	sent := func(d routing.Decision, id string) int {
		t.Helper()
		for _, c := range append([]routing.Candidate{*d.Sender}, d.Candidates...) {
			if c.PeerID == id && c.PriorAsksSent != nil {
				return *c.PriorAsksSent
			}
		}
		t.Fatalf("%s carries no prior_asks_sent", id)
		return 0
	}
	if sent(d, "repow-b") != 1 || sent(d, "repow-c") != 0 || sent(d, "repow-a") != 3 {
		t.Fatalf("sent counts: beta %d (want 1), gamma %d (want 0), alpha %d (want 3)", sent(d, "repow-b"), sent(d, "repow-c"), sent(d, "repow-a"))
	}
	if total, _ := prior(d, "repow-o"); total != 0 {
		t.Fatalf("other was never asked, got %d", total)
	}
	if d.Sender == nil || d.Sender.PriorAsksTotal == nil || d.Sender.PriorAsksFromSender == nil {
		t.Fatalf("sender block = %+v", d.Sender)
	}
	// The first ask is now history for the second; its own retry does not double count.
	_, second, _ := rig.ask(t, AskRequest{FromPeer: "alpha", ToPeer: "beta", Text: "two"})
	if total, fs := prior(storedDecision(t, store, second.CorrelationID), "repow-b"); total != 4 || fs != 3 {
		t.Fatalf("beta before the second ask: total %d from sender %d, want 4 and 3", total, fs)
	}
}

func storedDecision(t *testing.T, store *state.Store, cid string) routing.Decision {
	t.Helper()
	stages, err := store.StagesFor(context.Background(), cid)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range stages {
		if st.Stage == routing.Stage {
			d, err := routing.ParseDecision(st.Detail)
			if err != nil {
				t.Fatal(err)
			}
			return d
		}
	}
	t.Fatalf("no route_decision for %s", cid)
	return routing.Decision{}
}

// waitLoaded blocks until the background history load has finished. Tests only:
// decisions never wait.
func (a *askHistory) waitLoaded(t *testing.T) {
	t.Helper()
	select {
	case <-a.done:
	case <-time.After(5 * time.Second):
		t.Fatal("prior-ask history never loaded")
	}
}

// A decision made while the history load is still running returns at once
// without the fields; once it finishes, the next decision carries them.
func TestDecisionNeverWaitsForThePriorAskLoad(t *testing.T) {
	store, err := state.NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	rig := newRoutingRigWith(t, recordCfg(), nil, store)
	rig.hub.history.waitLoaded(t) // let the rig's own load finish, then swap in a blocked one
	release := make(chan struct{})
	slow := newAskHistory(func(context.Context) ([]state.AskRef, error) {
		<-release
		return []state.AskRef{{CorrelationID: "ask-old", From: "repow-a", To: "repow-b"}}, nil
	})
	rig.hub.history = slow
	rig.hub.asks.SetOnRegister(slow.note)
	slowCtx, stopSlow := context.WithCancel(context.Background())
	defer stopSlow()
	slow.start(slowCtx)

	began := time.Now()
	_, first, _ := rig.ask(t, AskRequest{FromPeer: "alpha", ToPeer: "beta", Text: "while loading"})
	if elapsed := time.Since(began); elapsed > 2*time.Second {
		t.Fatalf("decision waited %s for the load", elapsed)
	}
	for _, c := range storedDecision(t, store, first.CorrelationID).Candidates {
		if c.PriorAsksTotal != nil || c.PriorAsksSent != nil || c.PriorAsksFromSender != nil {
			t.Fatalf("%s carries prior-ask counts before the load finished: %+v", c.PeerID, c)
		}
	}
	close(release)
	slow.waitLoaded(t)
	_, second, _ := rig.ask(t, AskRequest{FromPeer: "alpha", ToPeer: "beta", Text: "after loading"})
	for _, c := range storedDecision(t, store, second.CorrelationID).Candidates {
		if c.PeerID == "repow-b" && (c.PriorAsksTotal == nil || *c.PriorAsksTotal != 2) { // the journal ask plus the first live ask
			t.Fatalf("beta after the load = %+v, want total 2", c)
		}
	}
}

// The loader merges off the lock: a Register (which calls note under the
// tracker's lock) issued while a slow merge runs returns at once, and the ask
// is counted exactly once when the index lands.
func TestRegisterDuringSlowHistoryMergeDoesNotWait(t *testing.T) {
	merging, release := make(chan struct{}), make(chan struct{})
	h := newAskHistory(func(context.Context) ([]state.AskRef, error) {
		return []state.AskRef{{CorrelationID: "ask-old", From: "a", To: "b"}, {CorrelationID: "ask-dup", From: "a", To: "b"}}, nil
	})
	h.beforeMerge = func() {
		close(merging)
		<-release
	}
	asks := service.NewAskTracker(0)
	asks.SetOnRegister(h.note)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.start(ctx)
	<-merging
	registered := make(chan time.Duration, 1)
	go func() {
		began := time.Now()
		_, _ = asks.Register(context.Background(), service.RegisterAskParams{CorrelationID: "ask-dup", FromPeerID: "a", ToPeerID: "b"})
		_, _ = asks.Register(context.Background(), service.RegisterAskParams{CorrelationID: "ask-live", FromPeerID: "a", ToPeerID: "b"})
		registered <- time.Since(began)
	}()
	select {
	case d := <-registered:
		if d > time.Second {
			t.Fatalf("Register took %s during the merge", d)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Register waited on the history merge")
	}
	if _, _, _, ok := h.counts("a", "b"); ok {
		t.Fatal("counts reported before the load finished")
	}
	close(release)
	h.waitLoaded(t)
	// ask-old, ask-dup (also registered live: once) and ask-live.
	if total, sent, fromSender, ok := h.counts("a", "b"); !ok || total != 3 || sent != 0 || fromSender != 3 {
		t.Fatalf("counts = %d, %d, %d, %v; want 3 addressed, 0 sent, 3 from a", total, sent, fromSender, ok)
	}
}

// Shutdown never waits on the loader: cancelling during a backoff returns
// within the bound instead of sleeping the backoff out.
func TestHistoryLoaderStopsPromptlyDuringBackoff(t *testing.T) {
	failed := make(chan struct{}, 1)
	h := newAskHistory(func(context.Context) ([]state.AskRef, error) {
		select {
		case failed <- struct{}{}:
		default:
		}
		return nil, errors.New("disk on fire")
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.start(ctx)
	<-failed // the first attempt failed; the loader is now in its backoff
	began := time.Now()
	h.stop(2 * time.Second)
	select {
	case <-h.exited:
	default:
		t.Fatal("loader still running after stop")
	}
	if d := time.Since(began); d > 500*time.Millisecond {
		t.Fatalf("stop took %s; the backoff was not cancellable", d)
	}
	if _, _, _, ok := h.counts("a", "b"); ok {
		t.Fatal("a failed load must report counts unavailable")
	}
}

func (r *trickyRegistry) ResolvePeer(identifier string, circle *string) (*proto.Peer, error) {
	return r.GetPeerByName(identifier, circle)
}
