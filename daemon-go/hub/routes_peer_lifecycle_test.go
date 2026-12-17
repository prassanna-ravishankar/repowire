package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/repowire/repowire/daemon-go/internal/statetest"
	"github.com/repowire/repowire/daemon-go/peer"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
	"github.com/repowire/repowire/daemon-go/state"
)

// postJSON is a small helper: marshal body, POST it to the mux, return the
// recorder.
func postLifecycleJSON(t *testing.T, mux *http.ServeMux, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(http.MethodPost, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func deleteLifecycle(t *testing.T, mux *http.ServeMux, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodDelete, path, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// TestRegisterPeerEndpoint is the primary handler test: POST /peers registers a
// peer through the registry FSM and returns the canonical peer_id + assigned
// display_name in the Python wire shape. A follow-up offline + unregister
// exercises the rest of the lifecycle group, including the 404 path.
func TestRegisterPeerEndpoint(t *testing.T) {
	h := newTestHub(t)
	mux := http.NewServeMux()
	h.Routes(mux)

	path := "/work/myproj"
	rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{
		Name:    "myproj-claude-code",
		Path:    &path,
		Backend: proto.AgentClaudeCode,
		Circle:  strptr("default"),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /peers: want 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	var resp RegisterResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode RegisterResponse: %v", err)
	}
	if !resp.OK {
		t.Fatalf("RegisterResponse.ok must be true: %+v", resp)
	}
	if resp.PeerID == "" {
		t.Fatalf("a canonical peer_id must be minted, got empty")
	}
	if resp.DisplayName != "myproj-claude-code" {
		t.Fatalf("display_name: want myproj-claude-code, got %q", resp.DisplayName)
	}
	if resp.Circle != "default" || resp.Role != proto.RoleAgent {
		t.Fatalf("canonical placement: circle=%q role=%q", resp.Circle, resp.Role)
	}
	if !resp.PaneAssigned {
		t.Fatalf("pane_assigned must be true when no pane was requested")
	}

	// The peer must now resolve in the registry, ONLINE, keyed by its peer_id.
	p, ok := h.reg.GetPeer(proto.PeerID(resp.PeerID))
	if !ok {
		t.Fatalf("registered peer must resolve by peer_id %q", resp.PeerID)
	}
	if p.Status != proto.StatusOnline {
		t.Fatalf("freshly registered (no pane+runtime) peer must be ONLINE, got %s", p.Status)
	}

	// POST /peers/{name}/offline → 200 with the OfflineResponse shape.
	offRec := postLifecycleJSON(t, mux, "/peers/"+resp.DisplayName+"/offline", OfflineRequest{})
	if offRec.Code != http.StatusOK {
		t.Fatalf("offline: want 200, got %d (%s)", offRec.Code, offRec.Body.String())
	}
	var off OfflineResponse
	if err := json.Unmarshal(offRec.Body.Bytes(), &off); err != nil {
		t.Fatalf("decode OfflineResponse: %v", err)
	}
	if !off.OK {
		t.Fatalf("OfflineResponse.ok must be true")
	}
	if p2, _ := h.reg.GetPeer(proto.PeerID(resp.PeerID)); p2.Status != proto.StatusOffline {
		t.Fatalf("peer must be OFFLINE after /offline, got %s", p2.Status)
	}

	// POST /peer/unregister of a live name → 200; a second call → 404.
	unRec := postLifecycleJSON(t, mux, "/peer/unregister", UnregisterPeerRequest{Name: resp.DisplayName})
	if unRec.Code != http.StatusOK {
		t.Fatalf("unregister: want 200, got %d (%s)", unRec.Code, unRec.Body.String())
	}
	if _, ok := h.reg.GetPeer(proto.PeerID(resp.PeerID)); ok {
		t.Fatalf("peer must be gone from the registry after unregister")
	}
	gone := postLifecycleJSON(t, mux, "/peer/unregister", UnregisterPeerRequest{Name: resp.DisplayName})
	if gone.Code != http.StatusNotFound {
		t.Fatalf("unregister of an unknown peer: want 404, got %d (%s)", gone.Code, gone.Body.String())
	}
}

// TestUnregisterPeerClosesLiveSocket proves the self-healing contract for
// long-lived service clients: removing their registry identity must close the
// underlying socket so their read loop exits and reconnect backoff can run.
func TestUnregisterPeerClosesLiveSocket(t *testing.T) {
	h := newTestHub(t)
	mux := http.NewServeMux()
	h.Routes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	wsURL := "ws" + srv.URL[len("http"):] + "/ws"
	connectService := func(claimed *proto.PeerID) (*websocket.Conn, proto.PeerID) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn, _, err := websocket.Dial(ctx, wsURL, nil)
		if err != nil {
			t.Fatalf("dial service: %v", err)
		}
		path := "/telegram"
		if err := wsjson.Write(ctx, conn, proto.ConnectFrame{
			Type: proto.FrameConnect, DisplayName: "telegram", Circle: "default",
			Backend: proto.AgentClaudeCode, Role: proto.RoleService, Path: &path, PeerID: claimed,
		}); err != nil {
			conn.CloseNow()
			t.Fatalf("connect service: %v", err)
		}
		var connected proto.ConnectedFrame
		if err := wsjson.Read(ctx, conn, &connected); err != nil {
			conn.CloseNow()
			t.Fatalf("read service identity: %v", err)
		}
		if connected.DisplayName != "telegram" {
			t.Fatalf("daemon-owned Telegram address = %q, want telegram", connected.DisplayName)
		}
		return conn, connected.SessionID
	}

	conn, peerID := connectService(nil)
	defer conn.CloseNow()
	waitConnected(t, h, peerID)

	readCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	readErr := make(chan error, 1)
	go func() {
		_, _, err := conn.Read(readCtx)
		readErr <- err
	}()

	rec := postLifecycleJSON(t, mux, "/peer/unregister", UnregisterPeerRequest{Name: string(peerID)})
	if rec.Code != http.StatusOK {
		t.Fatalf("unregister: want 200, got %d (%s)", rec.Code, rec.Body.String())
	}

	select {
	case err := <-readErr:
		if status := websocket.CloseStatus(err); status != websocket.StatusGoingAway {
			t.Fatalf("client read close status = %d (%v), want %d", status, err, websocket.StatusGoingAway)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("unregister left the service socket open; client cannot reconnect")
	}

	reconnected, newPeerID := connectService(&peerID)
	defer reconnected.CloseNow()
	waitConnected(t, h, newPeerID)
	if newPeerID == "" {
		t.Fatal("service reconnect did not receive a new mesh identity")
	}
}

func TestDeletePeerRetiresIdentityAndRejectsPaneLessReconnect(t *testing.T) {
	h := newTestHub(t)
	mux := http.NewServeMux()
	h.Routes(mux)
	circle := "sanity"
	path := "/work/sanity"

	registered := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{
		Name: "sanity-codex", Path: &path, Backend: proto.AgentCodex, Circle: &circle,
	})
	if registered.Code != http.StatusOK {
		t.Fatalf("register: %d %s", registered.Code, registered.Body.String())
	}
	var first RegisterResponse
	if err := json.Unmarshal(registered.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}

	closed := deleteLifecycle(t, mux, "/peers/"+first.PeerID)
	if closed.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", closed.Code, closed.Body.String())
	}
	if _, ok := h.reg.GetPeer(proto.PeerID(first.PeerID)); ok {
		t.Fatal("terminal delete left peer in registry")
	}

	reconnect := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{
		PeerID: &first.PeerID, Name: "sanity-codex", Path: &path,
		Backend: proto.AgentCodex, Circle: &circle,
	})
	if reconnect.Code != http.StatusConflict {
		t.Fatalf("pane-less retired reconnect = %d %s, want 409", reconnect.Code, reconnect.Body.String())
	}
}

func TestValidatedRuntimeCertificateRecoversOnlySoftRetirement(t *testing.T) {
	store := statetest.NewStore(t, filepath.Join(t.TempDir(), "state.db"))

	h := newTestHub(t)
	h.store = store
	t.Cleanup(h.CloseBackground) // runs before the store's own cleanup (#1099)
	mux := http.NewServeMux()
	h.Routes(mux)
	path, runtimeID := "/work/native", "thread-native"
	registered := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{
		Name: "native-codex", Path: &path, Backend: proto.AgentCodex, Circle: strptr("0"),
		Metadata: map[string]any{"runtime_session_id": runtimeID},
	})
	if registered.Code != http.StatusOK {
		t.Fatalf("register: %d %s", registered.Code, registered.Body.String())
	}
	var first RegisterResponse
	if err := json.Unmarshal(registered.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	var envelope state.CertEnvelope
	raw, _ := json.Marshal(first.BirthCertificate)
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	id := proto.PeerID(first.PeerID)
	if _, err := h.reg.MarkOffline(context.Background(), id, true); err != nil {
		t.Fatal(err)
	}

	recovered := postLifecycleJSON(t, mux, "/peers/identity/validate", validateBirthCertificateRequest{
		BirthCertificate: envelope, Backend: proto.AgentCodex, Path: &path,
	})
	if recovered.Code != http.StatusOK {
		t.Fatalf("soft-retired certificate recovery: %d %s", recovered.Code, recovered.Body.String())
	}
	peer, ok := h.reg.GetPeer(id)
	if !ok || peer.Status != proto.StatusOnline {
		t.Fatalf("recovered peer = (%+v, %v), want online", peer, ok)
	}

	if _, err := h.reg.ClosePeer(context.Background(), id, "operator_close"); err != nil {
		t.Fatal(err)
	}
	blocked := postLifecycleJSON(t, mux, "/peers/identity/validate", validateBirthCertificateRequest{
		BirthCertificate: envelope, Backend: proto.AgentCodex, Path: &path,
	})
	if blocked.Code != http.StatusConflict {
		t.Fatalf("hard-retired certificate recovery: %d %s, want 409", blocked.Code, blocked.Body.String())
	}
}

// A shim proves its peer on every tool call, mid-turn included: that is not
// a restart, so a busy peer stays busy (#1167). A real re-register, a hook
// starting again, still resets a stale busy.
func TestValidatingACertificateMidTurnKeepsThePeerBusy(t *testing.T) {
	store := statetest.NewStore(t, filepath.Join(t.TempDir(), "state.db"))
	h := newTestHub(t)
	h.store = store
	t.Cleanup(h.CloseBackground) // runs before the store's own cleanup (#1099)
	mux := http.NewServeMux()
	h.Routes(mux)
	path := "/work/busy"
	registered := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{
		Name: "busy-claude", Path: &path, Backend: proto.AgentClaudeCode, Circle: strptr("0"),
	})
	if registered.Code != http.StatusOK {
		t.Fatalf("register: %d %s", registered.Code, registered.Body.String())
	}
	var first RegisterResponse
	if err := json.Unmarshal(registered.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	var envelope state.CertEnvelope
	raw, _ := json.Marshal(first.BirthCertificate)
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	id := proto.PeerID(first.PeerID)
	busy, working := proto.StatusBusy, proto.TurnWorking
	if err := h.reg.ReportStatus(context.Background(), id, &busy, &working); err != nil {
		t.Fatal(err)
	}

	validated := postLifecycleJSON(t, mux, "/peers/identity/validate", validateBirthCertificateRequest{
		BirthCertificate: envelope, Backend: proto.AgentClaudeCode, Path: &path,
	})
	if validated.Code != http.StatusOK {
		t.Fatalf("validate: %d %s", validated.Code, validated.Body.String())
	}
	if p, _ := h.reg.GetPeer(id); p.Status != proto.StatusBusy || p.TurnState != proto.TurnWorking {
		t.Fatalf("after a mid-turn validate: %s/%s, want busy/working", p.Status, p.TurnState)
	}

	again := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{
		PeerID: &first.PeerID, Name: "busy-claude", Path: &path, Backend: proto.AgentClaudeCode, Circle: strptr("0"),
	})
	if again.Code != http.StatusOK {
		t.Fatalf("re-register: %d %s", again.Code, again.Body.String())
	}
	if p, _ := h.reg.GetPeer(id); p.Status != proto.StatusOnline {
		t.Fatalf("after a re-register: %s, want online", p.Status)
	}
}

func TestRegisterPeerRequiresCircleButAcceptsLiteralDefault(t *testing.T) {
	h := newTestHub(t)
	mux := http.NewServeMux()
	h.Routes(mux)

	missing := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{Name: "worker"})
	if missing.Code != http.StatusUnprocessableEntity {
		t.Fatalf("missing circle: want 422, got %d (%s)", missing.Code, missing.Body.String())
	}
	explicit := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{Name: "worker", Circle: strptr("default")})
	if explicit.Code != http.StatusOK {
		t.Fatalf("explicit literal default: want 200, got %d (%s)", explicit.Code, explicit.Body.String())
	}
}

func TestPaneRegistrationDerivesCircleAndRoleFromSpawnOwnership(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	path, pane := t.TempDir(), "%77"
	evidence := &service.PlaceEvidence{PlaceID: pane, Label: "trusted:worker", CurrentPath: path}
	ownership := service.NewFileOwnership("test-host", func(place proto.Pane) (*service.PlaceEvidence, error) {
		if place.ID == pane {
			return evidence, nil
		}
		return nil, nil
	})
	ownership.Record(service.OwnershipRecord{
		PaneID: pane, Path: path, Backend: string(proto.AgentCodex), Circle: "trusted",
		Role: string(proto.RoleAgent), TmuxSession: evidence.Label, Machine: "test-host",
	})

	h := newTestHub(t)
	h.WithSpawn(service.NewSpawnService(nil, ownership, nil, nil), nil, nil, "test-host", proto.CircleBoundarySession)
	mux := http.NewServeMux()
	h.Routes(mux)

	// No caller-selected circle or role: both come from the live ownership proof.
	rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{
		Name: "worker", Path: &path, PaneID: &pane, Backend: proto.AgentCodex,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("pane registration: want 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	var registered RegisterResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &registered); err != nil {
		t.Fatal(err)
	}
	p, ok := h.reg.GetPeer(proto.PeerID(registered.PeerID))
	if !ok || p.Circle != "trusted" || p.Role != proto.RoleAgent {
		t.Fatalf("pane peer = %+v, want trusted agent", p)
	}
}

func TestManualPaneRegistrationUsesLiveTmuxCircleAndAgentRole(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	path, pane := t.TempDir(), "%79"
	ownership := service.NewFileOwnership("test-host", func(place proto.Pane) (*service.PlaceEvidence, error) {
		if place.ID == pane {
			return &service.PlaceEvidence{PlaceID: pane, Label: "manual:window", CurrentPath: path}, nil
		}
		return nil, nil
	})
	h := newTestHub(t)
	h.WithSpawn(service.NewSpawnService(nil, ownership, nil, nil), nil, nil, "test-host", proto.CircleBoundarySession)
	mux := http.NewServeMux()
	h.Routes(mux)

	rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{Name: "manual", Path: &path, PaneID: &pane})
	if rec.Code != http.StatusOK {
		t.Fatalf("manual pane registration: want 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	var registered RegisterResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &registered)
	p, ok := h.reg.GetPeer(proto.PeerID(registered.PeerID))
	if !ok || p.Circle != "manual" || p.Role != proto.RoleAgent {
		t.Fatalf("manual pane peer = %+v, want manual agent", p)
	}
}

func TestWindowBoundaryRegistrationUsesStableWindowCircle(t *testing.T) {
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	path, pane := t.TempDir(), "%80"
	ownership := service.NewFileOwnership("test-host", func(place proto.Pane) (*service.PlaceEvidence, error) {
		if place.ID == pane {
			return &service.PlaceEvidence{PlaceID: pane, SessionName: "mesh", WindowID: "@19", Label: "mesh:renamable", CurrentPath: path}, nil
		}
		return nil, nil
	})
	h := newTestHub(t)
	h.WithSpawn(service.NewSpawnService(nil, ownership, nil, nil), nil, nil, "test-host", proto.CircleBoundaryWindow)
	mux := http.NewServeMux()
	h.Routes(mux)

	rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{Name: "manual", Path: &path, PaneID: &pane})
	if rec.Code != http.StatusOK {
		t.Fatalf("window pane registration: want 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	var registered RegisterResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &registered)
	p, _ := h.reg.GetPeer(proto.PeerID(registered.PeerID))
	if p.Circle != "window-19" {
		t.Fatalf("circle = %q, want window-19", p.Circle)
	}
}

func TestPaneRegistrationRejectsUnprovedOrContradictoryIdentity(t *testing.T) {
	h := newTestHub(t)
	mux := http.NewServeMux()
	h.Routes(mux)
	path, pane := t.TempDir(), "%88"
	if rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{
		Name: "worker", Path: &path, PaneID: &pane, Circle: strptr("default"),
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("unproved pane registration: want 403, got %d (%s)", rec.Code, rec.Body.String())
	}

	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	evidence := &service.PlaceEvidence{PlaceID: pane, Label: "trusted:worker", CurrentPath: path}
	ownership := service.NewFileOwnership("test-host", func(place proto.Pane) (*service.PlaceEvidence, error) {
		if place.ID == pane {
			return evidence, nil
		}
		return nil, nil
	})
	ownership.Record(service.OwnershipRecord{
		PaneID: pane, Path: path, Backend: string(proto.AgentClaudeCode), Circle: "trusted",
		Role: string(proto.RoleAgent), TmuxSession: evidence.Label, Machine: "test-host",
	})
	h.WithSpawn(service.NewSpawnService(nil, ownership, nil, nil), nil, nil, "test-host", proto.CircleBoundarySession)

	// A circle that is no valid id (an older hook's raw rex label) does not
	// refuse a pane-backed registration either.
	if rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{
		Name: "worker", Path: &path, PaneID: &pane, Circle: strptr("Client Work"),
	}); rec.Code != http.StatusOK {
		t.Fatalf("raw label circle: want 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	// A stale circle (a session renamed since the client learned it) does
	// not refuse: the pane's own evidence decides the circle (#1493).
	rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{
		Name: "worker", Path: &path, PaneID: &pane, Circle: strptr("other"),
	})
	var stale RegisterResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &stale)
	if rec.Code != http.StatusOK || stale.Circle != "trusted" {
		t.Fatalf("stale pane circle: want 200 in circle trusted, got %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{
		Name: "worker", Path: &path, PaneID: &pane, Role: proto.RoleOrchestrator,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("contradictory pane role: want 403, got %d (%s)", rec.Code, rec.Body.String())
	}
}

// TestSetDescriptionUnknownPeer404 covers the description endpoint's 404 path:
// an unknown name must not be papered over.
func TestSetDescriptionUnknownPeer404(t *testing.T) {
	h := newTestHub(t)
	mux := http.NewServeMux()
	h.Routes(mux)

	rec := postLifecycleJSON(t, mux, "/peers/nope-claude-code/description", SetDescriptionRequest{
		Description: "reviewing PR #1",
	})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("description for unknown peer: want 404, got %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestRegisterPeerPersistsResumeCapability(t *testing.T) {
	store := statetest.NewStore(t, filepath.Join(t.TempDir(), "state.db"))

	h := newTestHub(t)
	h.store = store
	t.Cleanup(h.CloseBackground) // runs before the store's own cleanup (#1099)
	mux := http.NewServeMux()
	h.Routes(mux)

	path := t.TempDir()
	runtimeID := "runtime-123"
	rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{
		Name:    "codex-1",
		Path:    &path,
		Backend: proto.AgentCodex,
		Circle:  strptr("default"),
		Metadata: map[string]any{
			"runtime_session_id": runtimeID,
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /peers: want 200, got %d (%s)", rec.Code, rec.Body.String())
	}

	backend := string(proto.AgentCodex)
	binding, err := store.GetByRuntimeSession(context.Background(), runtimeID, &backend, &path)
	if err != nil {
		t.Fatalf("GetByRuntimeSession: %v", err)
	}
	if binding == nil {
		t.Fatal("expected session binding for registered peer")
	}
	if binding.ResumeCapability["strategy"] != "codex_resume" {
		t.Fatalf("resume_capability = %v, want codex_resume strategy", binding.ResumeCapability)
	}
	if binding.ResumeCapability["supported"] != true {
		t.Fatalf("resume_capability.supported = %v, want true", binding.ResumeCapability["supported"])
	}
}

func strptr(s string) *string { return &s }

// #490 end to end: with the registry reading the real session_bindings, a
// second Codex thread in the same workspace gets its own peer, and the first
// thread returns to its own.
func TestRegisterCodexThreadsKeyIdentityOnSessionBinding(t *testing.T) {
	store := statetest.NewStore(t, filepath.Join(t.TempDir(), "state.db"))

	h := newTestHub(t)
	h.store = store
	t.Cleanup(h.CloseBackground) // runs before the store's own cleanup (#1099)
	h.reg.WithSessionIndex(store)
	mux := http.NewServeMux()
	h.Routes(mux)
	path := "/work/repowire"
	register := func(thread string) RegisterResponse {
		t.Helper()
		rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{
			Name: "repowire", Path: &path, Backend: proto.AgentCodex, Circle: strptr("0"),
			Metadata: map[string]any{"runtime_session_id": thread},
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("register %s: %d %s", thread, rec.Code, rec.Body.String())
		}
		var resp RegisterResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		return resp
	}

	a := register("thread-A")
	if _, err := h.reg.MarkOffline(context.Background(), proto.PeerID(a.PeerID), false); err != nil {
		t.Fatal(err)
	}
	b := register("thread-B")
	if b.PeerID == a.PeerID || b.DisplayName == a.DisplayName {
		t.Fatalf("thread-B took thread-A's identity: %+v vs %+v", b, a)
	}
	if back := register("thread-A"); back.PeerID != a.PeerID || back.DisplayName != a.DisplayName {
		t.Fatalf("thread-A came back as %+v, want %+v", back, a)
	}
}

// A reconnect claiming a peer_id an operator closed is refused as final, so
// runtimes stop instead of retrying (#535). The code stays peer_retired, which
// running ws-hooks already stop on; a soft retirement is not final.
func TestWSReconnectToClosedPeerIsRefusedAsFinal(t *testing.T) {
	h := newTestHub(t)
	mux := http.NewServeMux()
	h.Routes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	path := "/work/plugin"
	id, _, err := h.reg.AllocateAndRegister(ctx, peer.AllocateParams{Circle: "default", Backend: proto.AgentOpenCode,
		Path: &path, Machine: "m", Role: proto.RoleAgent})
	if err != nil {
		t.Fatal(err)
	}
	connect := func() proto.ErrorFrame {
		conn, _, err := websocket.Dial(ctx, "ws"+srv.URL[len("http"):]+"/ws", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.CloseNow()
		if err := wsjson.Write(ctx, conn, proto.ConnectFrame{Type: proto.FrameConnect, DisplayName: "plugin", Circle: "default",
			Backend: proto.AgentOpenCode, Role: proto.RoleAgent, Path: &path, PeerID: &id}); err != nil {
			t.Fatal(err)
		}
		var frame proto.ErrorFrame
		if err := wsjson.Read(ctx, conn, &frame); err != nil {
			t.Fatal(err)
		}
		return frame
	}

	if _, err := h.reg.MarkOffline(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if frame := connect(); frame.Code != "peer_retired" || frame.Final {
		t.Fatalf("soft-retired reconnect frame = %+v, want peer_retired, not final", frame)
	}
	if _, err := h.reg.ClosePeer(ctx, id, "operator_close"); err != nil {
		t.Fatal(err)
	}
	if frame := connect(); frame.Code != "peer_retired" || !frame.Final {
		t.Fatalf("closed reconnect frame = %+v, want final peer_retired", frame)
	}
}

// A registration carrying the runtime's own session name answers with that
// name as the address, so the first name a client sees is already right.
func TestRegisterPeerAppliesNativeName(t *testing.T) {
	h := newTestHub(t)
	mux := http.NewServeMux()
	h.Routes(mux)

	path := "/work/myproj"
	rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{
		Name: "myproj", Path: &path, Backend: proto.AgentClaudeCode, Circle: strptr("default"),
		NativeName: strptr("Fix Telegram access"),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /peers: want 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	var resp RegisterResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.DisplayName != "fix-telegram-access" {
		t.Fatalf("display_name = %q, want fix-telegram-access", resp.DisplayName)
	}
	if p, _ := h.reg.GetPeer(proto.PeerID(resp.PeerID)); p == nil || p.DisplayName != "fix-telegram-access" {
		t.Fatalf("registry name = %+v", p)
	}
}
