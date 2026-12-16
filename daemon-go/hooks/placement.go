package hooks

import (
	"strings"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/proto"
)

// placement is where this hook's agent runs: the container plug hosting it
// (rfcs/agent-container.md) and its place there. It is the hook-side half of
// the daemon's Container socket: the daemon proves and stops places, the hook
// only says which one it is in. The wire keeps today's names (pane_id,
// tmux_session).
type placement struct {
	// Kind names the plug ("tmux"); empty outside any known one.
	Kind string
	// PaneID is the place id, and Pane is it on the plug's server (#1399).
	PaneID string
	Pane   proto.Pane
	// SessionName and WindowID place it for daemon.circle_boundary.
	SessionName, WindowID string
	// Label is the place's human name, sent as tmux_session.
	Label string
}

// detectPlacement finds the place this hook runs in. tmux is the only plug
// today; another one adds its detector ahead of the zero placement.
func detectPlacement() placement {
	if p, ok := detectTmux(); ok {
		return p
	}
	return placement{}
}

// detectTmux is the tmux detector: the hook's own pane ($TMUX_PANE, else
// found from its parent processes) on its own server.
func detectTmux() (placement, bool) {
	pane := ownPane()
	if pane.ID == "" {
		return placement{}, false
	}
	p := placement{Kind: "tmux", PaneID: pane.ID, Pane: pane}
	out, err := tmuxCmd(pane.Socket, "display-message", "-t", pane.ID, "-p", "#{session_name}\t#{window_name}\t#{window_id}").Output()
	if err != nil {
		return p, true
	}
	if parts := strings.Split(strings.TrimSpace(string(out)), "\t"); len(parts) == 3 {
		p.SessionName, p.WindowID = parts[0], parts[2]
		if parts[0] != "" && parts[1] != "" {
			p.Label = parts[0] + ":" + parts[1]
		}
	}
	return p, true
}

// circle is the place's circle under boundary.
func (p placement) circle(boundary proto.CircleBoundary) string {
	return proto.TmuxCircle(boundary, p.SessionName, p.WindowID)
}

// placementCircle reads the configured boundary and answers the place's
// circle under it, with the circle_source the daemon records: the plug's
// kind ("tmux"), suffixed "_window" under the window boundary. Outside any
// plug the circle is empty and callers fall back to a spawn hint.
func placementCircle(p placement) (proto.CircleBoundary, string, string, error) {
	cfg, err := config.Load()
	boundary := cfg.Daemon.CircleBoundary
	source := p.Kind
	if boundary == proto.CircleBoundaryWindow {
		source += "_window"
	}
	return boundary, p.circle(boundary), source, err
}
