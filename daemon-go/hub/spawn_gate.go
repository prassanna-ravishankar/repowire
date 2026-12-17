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
// would hold the next spawn forever.
var codexSpawnWait = 60 * time.Second

type codexSpawnGate struct {
	mu      sync.Mutex
	pending map[string]*pendingCodexSpawn // by service.NormPath
}

// pendingCodexSpawn is one Codex spawn whose runtime has not registered yet.
// pane is "" while it launches.
type pendingCodexSpawn struct {
	pane string
	done chan struct{}
	once sync.Once
}

func (p *pendingCodexSpawn) finish() { p.once.Do(func() { close(p.done) }) }

// enter waits until no earlier Codex spawn into path is pending, then holds
// path for this one. release names the pane this spawn launched in, or ""
// when the launch failed (path is then free at once). settled reports
// whether pane's runtime registered (true, false) or the pane is gone
// (false, true); it is asked only when a wait starts and when it times out.
func (g *codexSpawnGate) enter(ctx context.Context, path string, settled func(pane string) (registered, gone bool)) (release func(pane string), err error) {
	deadline := time.NewTimer(codexSpawnWait)
	defer deadline.Stop()
	for {
		g.mu.Lock()
		if g.pending == nil {
			g.pending = map[string]*pendingCodexSpawn{}
		}
		p := g.pending[path]
		if p == nil {
			mine := &pendingCodexSpawn{done: make(chan struct{})}
			g.pending[path] = mine
			g.mu.Unlock()
			return func(pane string) { g.launched(path, mine, pane) }, nil
		}
		pane := p.pane
		g.mu.Unlock()
		if pane != "" {
			if registered, gone := settled(pane); registered || gone {
				g.settle(path, p)
				continue
			}
		}
		select {
		case <-p.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			if pane = g.paneOf(path, p); pane != "" {
				if registered, gone := settled(pane); registered || gone {
					g.settle(path, p)
					continue
				}
			}
			return nil, &service.SpawnError{Status: http.StatusConflict, Detail: map[string]any{
				"error": "codex_spawn_pending", "path": path, "pane_id": pane,
				"hint": "An earlier Codex spawn into " + path + " hasn't registered yet (pane " + pane + "); retry, or check its pane for a prompt.",
			}}
		}
	}
}

func (g *codexSpawnGate) launched(path string, p *pendingCodexSpawn, pane string) {
	if pane == "" {
		g.settle(path, p)
		return
	}
	g.mu.Lock()
	p.pane = pane
	g.mu.Unlock()
}

func (g *codexSpawnGate) paneOf(path string, p *pendingCodexSpawn) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return p.pane
}

// settle ends p's hold on path, waking its waiters.
func (g *codexSpawnGate) settle(path string, p *pendingCodexSpawn) {
	g.mu.Lock()
	if g.pending[path] == p {
		delete(g.pending, path)
	}
	g.mu.Unlock()
	p.finish()
}

// registered settles the pending spawn on pane: its runtime is on the mesh.
func (g *codexSpawnGate) registered(pane string) {
	if pane == "" {
		return
	}
	g.mu.Lock()
	found := map[*pendingCodexSpawn]string{}
	for path, p := range g.pending {
		if p.pane == pane {
			found[p] = path
		}
	}
	g.mu.Unlock()
	for p, path := range found {
		g.settle(path, p)
	}
}

// codexSpawnSettled reads whether the runtime spawned on pane registered,
// or its pane is gone on its plug's (tmux's or rex's) own word, asked of the
// container the spawn launched it with. No answer is neither.
func (h *Hub) codexSpawnSettled(pane string) (registered, gone bool) {
	place := service.LocalPane(pane)
	if p, ok := h.spawn.reg.GetPeerByPane(place); ok && p != nil && p.Status != proto.StatusOffline {
		return true, false
	}
	evidence, err := h.spawn.svc.Container().Probe(place)
	return false, err == nil && evidence == nil
}
