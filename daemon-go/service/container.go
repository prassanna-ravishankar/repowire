package service

import (
	"context"
	"slices"
	"strings"

	"github.com/repowire/repowire/daemon-go/proto"
)

// Container is the socket that owns a spawned agent's execution: where it
// runs, how it starts and stops, and the evidence that it is still there
// (rfcs/agent-container.md). The tmux plug (container_tmux.go) is the
// default and today the only one; ACP, Codex App Server threads and hosted
// agents are later plugs. A place is named by a plug-scoped id (for tmux,
// the pane id).
//
// Callers reason over PlaceEvidence, never over a plug's own vocabulary. A
// verb a plug cannot honour is an optional interface it does not implement
// (LayoutDescriber), not a fake.
type Container interface {
	// Kind names the plug ("tmux").
	Kind() string
	// Reserve creates a place without launching into it (restart reserves
	// the new place before it stops the old runtime).
	Reserve(cfg SpawnConfig) (PanePlacement, error)
	// Launch starts the agent, in cfg.Reserved when set, else in a new place.
	Launch(cfg SpawnConfig) (SpawnResult, error)
	// Stop removes the place and what runs in it; true on success. Callers
	// prove ownership first.
	Stop(placeID string) bool
	// Probe reads a place once (#1496): its live evidence; nil, nil when the
	// place's own server says it is gone; or an error when the plug could not
	// tell, which says nothing about the place. A destructive caller refuses
	// on an error (retryable), and any other keeps what it knew: an error is
	// never read as gone.
	Probe(place proto.Pane) (*PlaceEvidence, error)
}

// NewContainer is the daemon's Container: new places go to the plug kind
// names ("rex", else tmux), and an existing place goes to the plug its id
// belongs to, so peers on both live side by side and switching kind strands
// none of them.
func NewContainer(kind string) Container {
	r := routedContainer{tmux: NewTmuxContainer(), rex: NewRexContainer()}
	r.spawn = r.tmux
	if kind == "rex" {
		r.spawn = r.rex
	}
	return r
}

type routedContainer struct{ spawn, tmux, rex Container }

func (r routedContainer) plugFor(id string) Container {
	if proto.IsRexPlace(id) {
		return r.rex
	}
	return r.tmux
}

func (r routedContainer) Kind() string { return r.spawn.Kind() }

// placeFor is the plug a new place goes to: TargetPane's own plug when
// SameWindow or the window boundary puts the place beside it (restart keeps
// an agent in the plug it ran in, a window circle is the plug's own window),
// else the spawn's chosen one, else the configured one.
func (r routedContainer) placeFor(cfg SpawnConfig) Container {
	if (cfg.SameWindow || cfg.CircleBoundary == proto.CircleBoundaryWindow) && cfg.TargetPane != "" {
		return r.plugFor(cfg.TargetPane)
	}
	switch cfg.Container {
	case "rex":
		return r.rex
	case "tmux":
		return r.tmux
	}
	return r.spawn
}

// Containers are the plugs a spawn may choose (SpawnConfig.Container).
var Containers = []string{"tmux", "rex"}

// PlugKind is the plug place id belongs to: "rex" for a rex place, else
// "tmux".
func PlugKind(id string) string {
	if proto.IsRexPlace(id) {
		return "rex"
	}
	return "tmux"
}

func (r routedContainer) Reserve(cfg SpawnConfig) (PanePlacement, error) {
	return r.placeFor(cfg).Reserve(cfg)
}

// Launch fills a reserved place in its own plug; an unreserved launch places
// as Reserve would.
func (r routedContainer) Launch(cfg SpawnConfig) (SpawnResult, error) {
	if cfg.Reserved != nil {
		return r.plugFor(cfg.Reserved.PaneID).Launch(cfg)
	}
	return r.placeFor(cfg).Launch(cfg)
}
func (r routedContainer) Stop(id string) bool { return r.plugFor(id).Stop(id) }
func (r routedContainer) Probe(place proto.Pane) (*PlaceEvidence, error) {
	return r.plugFor(place.ID).Probe(place)
}

// ProbePlace is Probe by the plug place's id names, without a Container.
func ProbePlace(place proto.Pane) (*PlaceEvidence, error) {
	if proto.IsRexPlace(place.ID) {
		return rexContainer{}.Probe(place)
	}
	return tmuxContainer{}.Probe(place)
}

// PlaceEvidence is what a plug can prove, live, about one place. Destructive
// proof, ownership validation and restart read it and nothing plug-specific.
type PlaceEvidence struct {
	// Kind names the plug that answered ("tmux").
	Kind string
	// PlaceID is the plug-scoped id that was probed (a tmux pane id).
	PlaceID string
	// SessionName and WindowID place it for daemon.circle_boundary: the
	// session is the circle under "session", the stable window id under
	// "window". A plug without windows leaves WindowID empty, and
	// window-boundary circles then do not resolve.
	SessionName string
	WindowID    string
	// Sessions are all the sessions the place is in, when the plug says: a
	// tmux window can be in several (link-window, a session group), and
	// SessionName is then only the one tmux last saw active.
	Sessions []string
	// Label is the place's human name, recorded as the peer's and the
	// ownership record's tmux_session ("session:window" for tmux).
	Label string
	// CurrentPath is the working directory the place reports.
	CurrentPath string
	// RootPID is the place's root process: a peer's agent must run in its
	// tree for the place to be the peer's. Zero when the place has none.
	RootPID int
	// Epoch is when the plug's id space began (unix seconds; the tmux
	// server's start). Place ids are unique only within one epoch, so an
	// ownership record written before it cannot describe this place. Zero
	// when unknown.
	Epoch float64
}

// Running is whether e shows a running program: a rex block outlives its
// program (root pid 0 then); a tmux pane always has one.
func (e *PlaceEvidence) Running() bool { return e != nil && e.RootPID > 0 }

// In is e as seen from session when the place is in it, else e as it is.
func (e *PlaceEvidence) In(session string) *PlaceEvidence {
	if !slices.Contains(e.Sessions, session) {
		return e
	}
	seen := *e
	seen.SessionName, seen.Label = session, session+strings.TrimPrefix(e.Label, e.SessionName)
	return &seen
}

// Circle is the circle this place is in under boundary (session when unset).
func (e *PlaceEvidence) Circle(boundary proto.CircleBoundary) string {
	if e == nil {
		return ""
	}
	if boundary == "" {
		boundary = proto.CircleBoundarySession
	}
	session := e.SessionName
	if session == "" {
		session, _, _ = strings.Cut(e.Label, ":")
	}
	if e.Kind == "rex" {
		return proto.RexCircle(boundary, session, e.WindowID)
	}
	return proto.TmuxCircle(boundary, session, e.WindowID)
}

// PeerContainer is a plug that owns some peers outright: their execution has
// no pane to prove, and the plug stops it by peer (a hosted agent is one).
// An operator close (kill_peer, DELETE /peers/{name}) asks each in turn; the
// first that Owns the peer stops it, and the caller then applies the close,
// as for every backend.
type PeerContainer interface {
	// Kind names the plug ("hosted").
	Kind() string
	// Owns reports whether this plug runs p's execution.
	Owns(p *proto.Peer) bool
	// StopPeer ends p's execution for good. It must not change registry
	// state: the caller closes the peer once StopPeer succeeds, and keeps it
	// registered when it fails.
	StopPeer(ctx context.Context, p *proto.Peer) error
}
