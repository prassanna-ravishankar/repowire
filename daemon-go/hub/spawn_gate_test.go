package hub

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

func withCodexSpawnWait(t *testing.T, d time.Duration) {
	t.Helper()
	previous := codexSpawnWait
	codexSpawnWait = d
	t.Cleanup(func() { codexSpawnWait = previous })
}

func neverSettled(string) (bool, bool) { return false, false }

// enterAsync runs enter in the background and reports when it returns.
func enterAsync(g *codexSpawnGate, ctx context.Context, path string, settled func(string) (bool, bool)) <-chan error {
	done := make(chan error, 1)
	go func() {
		release, err := g.enter(ctx, path, settled)
		if release != nil {
			release("%99")
		}
		done <- err
	}()
	return done
}

func notYet(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("the second Codex spawn went ahead (%v) while the first had not registered", err)
	case <-time.After(150 * time.Millisecond):
	}
}

func within(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(3 * time.Second):
		t.Fatal("the second Codex spawn is still waiting")
		return nil
	}
}

// #1560: a second Codex spawn into a path waits while the first is still
// launching, and while its runtime has not registered on its pane; the
// registration lets it go. Another path never waits.
func TestASecondCodexSpawnIntoAPathWaitsForTheFirstToRegister(t *testing.T) {
	withCodexSpawnWait(t, 5*time.Second)
	var g codexSpawnGate
	release, err := g.enter(context.Background(), "/work/b", neverSettled)
	if err != nil {
		t.Fatal(err)
	}
	second := enterAsync(&g, context.Background(), "/work/b", neverSettled)
	notYet(t, second) // the first is launching
	if _, err := g.enter(context.Background(), "/work/other", neverSettled); err != nil {
		t.Fatalf("another path waited: %v", err)
	}
	release("%5")
	notYet(t, second)   // launched, not registered
	g.paneSettled("%6") // another pane's registration changes nothing
	notYet(t, second)
	g.paneSettled("%5")
	if err := within(t, second); err != nil {
		t.Fatal(err)
	}
}

// A first spawn whose pane is gone (or whose runtime registered before the
// wait began) does not hold the next one; a failed launch frees the path.
func TestACodexSpawnDoesNotWaitOnAGonePaneOrAFailedLaunch(t *testing.T) {
	withCodexSpawnWait(t, 5*time.Second)
	var g codexSpawnGate
	release, _ := g.enter(context.Background(), "/work/b", neverSettled)
	release("%5")
	gone := func(pane string) (bool, bool) { return false, pane == "%5" }
	if err := within(t, enterAsync(&g, context.Background(), "/work/b", gone)); err != nil {
		t.Fatal(err)
	}

	release, _ = g.enter(context.Background(), "/work/c", neverSettled)
	second := enterAsync(&g, context.Background(), "/work/c", neverSettled)
	notYet(t, second)
	release("") // the launch failed: no runtime is coming
	if err := within(t, second); err != nil {
		t.Fatal(err)
	}
}

// A first runtime that never registers (stuck at a first-run prompt) makes
// the next spawn fail with an actionable 409 at the deadline, not wait for
// ever; the pane is asked once more first. A cancelled request returns.
func TestACodexSpawnBehindAStuckOneIsRefusedAtTheDeadline(t *testing.T) {
	withCodexSpawnWait(t, 200*time.Millisecond)
	var g codexSpawnGate
	release, _ := g.enter(context.Background(), "/work/b", neverSettled)
	release("%5")
	var asked atomic.Int32
	settled := func(string) (bool, bool) { asked.Add(1); return false, false }
	err := within(t, enterAsync(&g, context.Background(), "/work/b", settled))
	var spawnErr *service.SpawnError
	if !errors.As(err, &spawnErr) || spawnErr.Status != http.StatusConflict {
		t.Fatalf("err = %v, want a 409", err)
	}
	detail, _ := spawnErr.Detail.(map[string]any)
	hint, _ := detail["hint"].(string)
	if detail["error"] != "codex_spawn_pending" || !strings.Contains(hint, "An earlier Codex spawn into /work/b hasn't registered yet") ||
		!strings.Contains(hint, "retry, or check its pane") || detail["pane_id"] != "%5" {
		t.Fatalf("detail = %#v", detail)
	}
	if asked.Load() != 2 {
		t.Fatalf("the pane was asked %d times, want 2 (at the start of the wait and at its deadline)", asked.Load())
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := within(t, enterAsync(&g, ctx, "/work/b", neverSettled)); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: err = %v", err)
	}
}

// lockedSpawnRegistry lets a test put peers on the mesh while spawns read it.
type lockedSpawnRegistry struct {
	*fakeSpawnRegistry
	mu sync.Mutex
}

func (r *lockedSpawnRegistry) GetPeerByPane(pane proto.Pane) (*proto.Peer, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fakeSpawnRegistry.GetPeerByPane(pane)
}

// register puts a live Codex peer on pane of socket and runs what
// POST /peers runs for the gate after a registration.
func (r *lockedSpawnRegistry) register(h *Hub, id, socket, pane string) {
	p := peerWith(id, id, "mesh", proto.StatusOnline)
	p.PaneID, p.TmuxSocket = &pane, &socket
	r.mu.Lock()
	r.peers = append(r.peers, p)
	r.mu.Unlock()
	h.codexSpawnRegistered(&pane)
}

func newGateHub(t *testing.T, hooksOnly bool) (*Hub, *lockedSpawnRegistry, string) {
	t.Helper()
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	t.Setenv("REPOWIRE_CACHE_DIR", t.TempDir())
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome) // not the host's hooks.json
	if hooksOnly {
		if err := os.WriteFile(filepath.Join(codexHome, "hooks.json"), []byte(`{"cmd":"repowire hook session --backend=codex"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	tmux := &fakeTmux{
		spawnResult: service.SpawnResult{DisplayName: "b-codex", TmuxSession: "mesh:b", PaneID: "%5"},
		evidence:    map[string]*service.PlaceEvidence{"%5": {PlaceID: "%5"}, "%6": {PlaceID: "%6"}},
	}
	reg := &lockedSpawnRegistry{fakeSpawnRegistry: &fakeSpawnRegistry{}}
	own := service.NewFileOwnership("test-host", tmux.Probe)
	svc := newHermeticSpawnService(t, tmux, own, map[proto.AgentType]string{proto.AgentClaudeCode: "claude", proto.AgentCodex: "codex"}, []string{root})
	h := &Hub{}
	h.WithSpawn(svc, reg, service.NewAskTracker(0), "test-host", proto.CircleBoundarySession)
	return h, reg, root
}

func spawnAsync(h *Hub, root string, backend proto.AgentType) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := h.spawnPeer(context.Background(), SpawnRequest{Path: root, Backend: &backend, Circle: "mesh"})
		done <- err
	}()
	return done
}

// Through the spawn route: the second Codex spawn into a path launches only
// after the first's runtime registered on its pane in the daemon's own tmux
// server; a peer on the same pane id of another server opens nothing, and a
// Claude spawn there does not wait.
func TestCodexSpawnsIntoOnePathLaunchOneAtATime(t *testing.T) {
	withCodexSpawnWait(t, 5*time.Second)
	h, reg, root := newGateHub(t, false)
	if err := within(t, spawnAsync(h, root, proto.AgentCodex)); err != nil {
		t.Fatal(err)
	}
	second := spawnAsync(h, root, proto.AgentCodex)
	notYet(t, second)
	if err := within(t, spawnAsync(h, root, proto.AgentClaudeCode)); err != nil {
		t.Fatalf("a Claude spawn waited: %v", err)
	}
	reg.register(h, "elsewhere", "/tmp/another-tmux-server", "%5")
	notYet(t, second)
	reg.register(h, "first-codex", service.TmuxServerSocket(), "%5")
	if err := within(t, second); err != nil {
		t.Fatal(err)
	}
}

// Hooks-only Codex claims its hint by its own pane, so its spawns never wait.
func TestHooksOnlyCodexSpawnsDoNotWait(t *testing.T) {
	withCodexSpawnWait(t, 5*time.Second)
	h, _, root := newGateHub(t, true)
	for range 2 {
		if err := within(t, spawnAsync(h, root, proto.AgentCodex)); err != nil {
			t.Fatal(err)
		}
	}
}

// A registration that lands before the first spawn's launch returns (the
// bridge can be that quick) does not leave the next spawn waiting: the
// launch reads the registry once its pane is published.
func TestARegistrationBeforeTheLaunchReturnsStillFreesThePath(t *testing.T) {
	withCodexSpawnWait(t, 5*time.Second)
	var g codexSpawnGate
	var onMesh atomic.Bool
	settled := func(pane string) (bool, bool) { return pane == "%5" && onMesh.Load(), false }
	release, _ := g.enter(context.Background(), "/work/b", settled)
	second := enterAsync(&g, context.Background(), "/work/b", neverSettled)
	notYet(t, second)
	onMesh.Store(true)
	g.paneSettled("%5") // POST /peers, before the pane is known: wakes nobody
	notYet(t, second)
	release("%5")
	if err := within(t, second); err != nil {
		t.Fatal(err)
	}
}

// A closed pane wakes the spawn waiting on it, ahead of the deadline.
func TestAClosedPaneWakesTheSpawnWaitingOnIt(t *testing.T) {
	withCodexSpawnWait(t, 5*time.Second)
	var g codexSpawnGate
	release, _ := g.enter(context.Background(), "/work/b", neverSettled)
	release("%5")
	second := enterAsync(&g, context.Background(), "/work/b", neverSettled)
	notYet(t, second)
	g.paneSettled("%5") // the pane-died event
	if err := within(t, second); err != nil {
		t.Fatal(err)
	}
}

// The deadline is the request's, not one timer event: a waiter that loses the
// path to another, after its deadline passed, is refused rather than left
// waiting behind the new holder with no timer left.
func TestADeadlinePassedStaysPassedWhenAnotherWaiterWinsThePath(t *testing.T) {
	withCodexSpawnWait(t, 200*time.Millisecond)
	var g codexSpawnGate
	release, _ := g.enter(context.Background(), "/work/b", neverSettled)
	release("%5")
	var gone atomic.Bool
	takeover := make(chan struct{})
	// At its deadline, the waiter finds %5 gone; meanwhile another spawn took
	// the path and holds it on %7, which never registers.
	settled := func(pane string) (bool, bool) {
		if pane == "%5" && gone.Load() {
			<-takeover
			return false, true
		}
		return false, false
	}
	waiter := enterAsync(&g, context.Background(), "/work/b", settled)
	notYet(t, waiter)
	gone.Store(true)
	go func() {
		time.Sleep(250 * time.Millisecond) // after the waiter's deadline
		g.mu.Lock()
		first := g.pending["/work/b"]
		g.mu.Unlock()
		g.settle(first)
		if r, err := g.enter(context.Background(), "/work/b", neverSettled); err == nil {
			r("%7")
		}
		close(takeover)
	}()
	err := within(t, waiter)
	var spawnErr *service.SpawnError
	if !errors.As(err, &spawnErr) || spawnErr.Status != http.StatusConflict {
		t.Fatalf("err = %v, want the 409 at once", err)
	}
}

// A request cancelled while it waited launches nothing, even when the path
// frees at the same moment.
func TestACancelledWaiterDoesNotTakeTheFreedPath(t *testing.T) {
	withCodexSpawnWait(t, 5*time.Second)
	var g codexSpawnGate
	release, _ := g.enter(context.Background(), "/work/b", neverSettled)
	release("%5")
	ctx, cancel := context.WithCancel(context.Background())
	// The request is cancelled just as the first pane is found gone: the path
	// is free, and the loop comes back to it with a cancelled context.
	settled := func(pane string) (bool, bool) { cancel(); return false, true }
	waiter := enterAsync(&g, ctx, "/work/b", settled)
	if err := within(t, waiter); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want cancelled", err)
	}
	g.mu.Lock()
	held := g.pending["/work/b"]
	g.mu.Unlock()
	if held != nil {
		t.Fatalf("the cancelled request holds the path (pane %q)", held.pane)
	}
}

// The registration route is what lets the next spawn go: a real POST /peers
// on the pending pane, judged by the real registry.
func TestPostPeersOnThePendingPaneLetsTheNextCodexSpawnGo(t *testing.T) {
	withCodexSpawnWait(t, 5*time.Second)
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	path, pane := t.TempDir(), "%81"
	tmux := &fakeTmux{evidence: map[string]*service.PlaceEvidence{pane: {PlaceID: pane, Label: "mesh:work", CurrentPath: path}}}
	h := newTestHub(t)
	h.WithSpawn(service.NewSpawnService(tmux, service.NewFileOwnership("test-host", tmux.Probe), nil, nil), h.reg, nil, "test-host", proto.CircleBoundarySession)
	mux := http.NewServeMux()
	h.Routes(mux)

	release, err := h.codexSpawns.enter(context.Background(), path, neverSettled)
	if err != nil {
		t.Fatal(err)
	}
	release(pane)
	next := enterAsync(&h.codexSpawns, context.Background(), path, neverSettled)
	notYet(t, next)
	circle, socket := "mesh", service.TmuxServerSocket()
	rec := postLifecycleJSON(t, mux, "/peers", RegisterPeerRequest{Name: "worker", Path: &path, PaneID: &pane, TmuxSocket: &socket, Backend: proto.AgentCodex, Circle: &circle})
	if rec.Code != http.StatusOK {
		t.Fatalf("register: %d %s", rec.Code, rec.Body.String())
	}
	if err := within(t, next); err != nil {
		t.Fatal(err)
	}
}
