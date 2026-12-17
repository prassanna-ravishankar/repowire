package hub

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/service"
)

// Codex spawns into one path go one at a time (#1560). The Codex bridge
// cannot tell which loaded thread runs in which pane when two panes run
// codex in one project: it then takes the oldest live spawn hint, so two
// runtimes still starting at once can register on each other's panes and get
// each other's opening messages. A Codex spawn into a path therefore waits
// until the earlier Codex spawn there has registered on its pane, or its pane
// is gone; at most one hint per path is then ever unclaimed, and the oldest
// live hint is always the starting runtime's own.

// codexSpawnWait bounds the wait: a runtime stuck at a first-run prompt
// would hold the next spawn forever. It stays under the relay's default 30 s
// request budget, so a spawn from the hosted dashboard gets the 409 below
// rather than the relay's 504.
var codexSpawnWait = 25 * time.Second

type codexSpawnGate struct {
	mu      sync.Mutex
	pending map[string]*pendingCodexSpawn // by service.NormPath
}

// pendingCodexSpawn is one Codex spawn whose runtime has not registered yet.
// pane is "" while it launches.
type pendingCodexSpawn struct {
	path string
	pane string
	done chan struct{}
	once sync.Once
}

// settledFunc reports whether the runtime spawned on pane registered, or the
// pane is gone; either ends that spawn's hold on its path.
type settledFunc func(pane string) (registered, gone bool)

// enter waits until no earlier Codex spawn into path is pending, then holds
// path for this one. release names the pane this spawn launched in, or ""
// when the launch failed (path is then free at once). settled is asked when
// a wait starts, when a launch returns (a registration may have come first)
// and at the deadline; registrations and pane deaths wake waiters between.
func (g *codexSpawnGate) enter(ctx context.Context, path string, settled settledFunc) (release func(pane string), err error) {
	wait, cancel := context.WithTimeout(ctx, codexSpawnWait)
	defer cancel()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err // a cancelled request launches nothing
		}
		g.mu.Lock()
		if g.pending == nil {
			g.pending = map[string]*pendingCodexSpawn{}
		}
		p := g.pending[path]
		if p == nil {
			mine := &pendingCodexSpawn{path: path, done: make(chan struct{})}
			g.pending[path] = mine
			g.mu.Unlock()
			return func(pane string) { g.launched(mine, pane, settled) }, nil
		}
		pane := p.pane
		g.mu.Unlock()
		if g.check(p, pane, settled) {
			continue
		}
		select {
		case <-p.done:
		case <-wait.Done():
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			pane = g.paneOf(p)
			if g.check(p, pane, settled) {
				continue
			}
			return nil, &service.SpawnError{Status: http.StatusConflict, Detail: map[string]any{
				"error": "codex_spawn_pending", "path": path, "pane_id": pane,
				"hint": "An earlier Codex spawn into " + path + " hasn't registered yet (pane " + pane + "); retry, or check its pane for a prompt.",
			}}
		}
	}
}

// check settles p when its pane's runtime registered or the pane is gone.
func (g *codexSpawnGate) check(p *pendingCodexSpawn, pane string, settled settledFunc) bool {
	if pane == "" {
		return false
	}
	if registered, gone := settled(pane); registered || gone {
		g.settle(p)
		return true
	}
	return false
}

func (g *codexSpawnGate) launched(p *pendingCodexSpawn, pane string, settled settledFunc) {
	if pane == "" {
		g.settle(p)
		return
	}
	g.mu.Lock()
	p.pane = pane
	g.mu.Unlock()
	// A registration that came before the pane was published found nothing
	// to wake; it is in the registry now.
	g.check(p, pane, settled)
}

func (g *codexSpawnGate) paneOf(p *pendingCodexSpawn) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return p.pane
}

// settle ends p's hold on its path, waking its waiters.
func (g *codexSpawnGate) settle(p *pendingCodexSpawn) {
	g.mu.Lock()
	if g.pending[p.path] == p {
		delete(g.pending, p.path)
	}
	g.mu.Unlock()
	p.once.Do(func() { close(p.done) })
}

// paneSettled settles the pending spawn on pane: its runtime registered on
// it, or the pane died.
func (g *codexSpawnGate) paneSettled(pane string) {
	if pane == "" {
		return
	}
	g.mu.Lock()
	var found []*pendingCodexSpawn
	for _, p := range g.pending {
		if p.pane == pane {
			found = append(found, p)
		}
	}
	g.mu.Unlock()
	for _, p := range found {
		g.settle(p)
	}
}

// CodexSpawnPaneGone tells the spawn gate a local pane died (#1560): a Codex
// spawn waiting on it goes on at once.
func (h *Hub) CodexSpawnPaneGone(pane proto.Pane) { h.codexSpawns.paneSettled(pane.ID) }

// codexSpawnRegistered lets a Codex spawn waiting on pane go on once a
// registration put a live peer on it. The registry is the judge, not the
// request: a pane id of another tmux server, or a pane the registry did not
// assign, opens nothing.
func (h *Hub) codexSpawnRegistered(pane *string) {
	if pane == nil || *pane == "" || h.spawn == nil || h.spawn.reg == nil {
		return
	}
	if h.paneOnMesh(*pane) {
		h.codexSpawns.paneSettled(*pane)
	}
}

// paneOnMesh reports whether a live peer holds the daemon's own pane.
func (h *Hub) paneOnMesh(pane string) bool {
	p, ok := h.spawn.reg.GetPeerByPane(service.LocalPane(pane))
	return ok && p != nil && p.Status != proto.StatusOffline
}

// codexSpawnSettled reads whether the runtime spawned on pane registered,
// or its pane is gone on its plug's (tmux's or rex's) own word, asked of the
// container the spawn launched it with. No answer is neither.
func (h *Hub) codexSpawnSettled(pane string) (registered, gone bool) {
	if h.paneOnMesh(pane) {
		return true, false
	}
	evidence, err := h.spawn.svc.Container().Probe(service.LocalPane(pane))
	return false, err == nil && evidence == nil
}
