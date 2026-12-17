package hooks

import (
	"strings"

	"github.com/repowire/repowire/daemon-go/config"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/rexcmd"
)

// placement is where this hook's agent runs: the container plug hosting it
// (rfcs/agent-container.md) and its place there. It is the hook-side half of
// the daemon's Container socket: the daemon proves and stops places, the hook
// only says which one it is in. The wire keeps today's names (pane_id,
// tmux_session).
type placement struct {
	// Kind names the plug ("tmux" or "rex"); empty outside any known one.
	Kind string
	// PaneID is the place id, and Pane is it on the plug's server (#1399).
	PaneID string
	Pane   proto.Pane
	// SessionName and WindowID place it for daemon.circle_boundary.
	SessionName, WindowID string
	// Label is the place's human name, sent as tmux_session.
	Label string
}

// detectPlacement finds the place this hook runs in: its own pane, a tmux
// pane or else a rex block (ownPane), described by that place's plug.
func detectPlacement() placement { return placementOf(ownPane()) }

// placementOf describes pane, a tmux pane or rex block on its own server,
// through its plug.
func placementOf(pane proto.Pane) placement {
	switch {
	case pane.ID == "":
		return placement{}
	case proto.IsRexBlock(pane.ID):
		return detectRex(pane)
	default:
		return detectTmux(pane)
	}
}

// detectTmux describes a tmux pane on its own server.
func detectTmux(pane proto.Pane) placement {
	p := placement{Kind: "tmux", PaneID: pane.ID, Pane: pane}
	// The window title goes last, so a tab in it stays in the title and
	// cannot cost the circle.
	out, err := tmuxCmd(pane.Socket, "display-message", "-t", pane.ID, "-p", "#{session_name}\t#{window_id}\t#{window_name}").Output()
	if err != nil {
		return p
	}
	if parts := strings.SplitN(strings.TrimRight(string(out), "\n"), "\t", 3); len(parts) == 3 {
		p.SessionName, p.WindowID = parts[0], parts[1]
		if parts[0] != "" && parts[2] != "" {
			p.Label = parts[0] + ":" + parts[2]
		}
	}
	return p
}

// detectRex describes a rex block: its session is the circle under the
// session boundary, as a tmux session is (its label made a valid circle id,
// proto.RexSessionCircle), and its tab under the window one.
func detectRex(pane proto.Pane) placement {
	p := placement{Kind: "rex", PaneID: pane.ID, Pane: pane}
	if b, found, err := rexcmd.Inspect(pane.Socket, pane.ID); found && err == nil {
		p.SessionName, p.WindowID = b.SessionLabel, b.WindowID
		if b.SessionLabel != "" && b.WindowLabel != "" {
			p.Label = b.SessionLabel + ":" + b.WindowLabel
		}
	}
	return p
}

// circle is the place's circle under boundary.
func (p placement) circle(boundary proto.CircleBoundary) string {
	if p.Kind == "rex" && boundary == proto.CircleBoundarySession {
		return proto.RexSessionCircle(p.SessionName) // as the daemon's PlaceEvidence.Circle
	}
	return proto.TmuxCircle(boundary, p.SessionName, p.WindowID)
}

// placementCircle reads the configured boundary and answers the place's
// circle under it, with the circle_source the daemon records: "tmux",
// suffixed "_window" under the window boundary. That is the wire's name for
// pane evidence whatever the plug (a rex block too): daemons accept only it,
// and the daemon decides a pane-backed peer's source itself. Outside any
// plug the circle and source are empty and callers fall back to a spawn hint.
func placementCircle(p placement) (proto.CircleBoundary, string, string, error) {
	cfg, err := config.Load()
	boundary := cfg.Daemon.CircleBoundary
	source := ""
	if p.Kind != "" {
		source = "tmux"
		if boundary == proto.CircleBoundaryWindow {
			source += "_window"
		}
	}
	return boundary, p.circle(boundary), source, err
}

// CircleOf is the circle of pane, a tmux pane or rex block on its own
// server, under the configured boundary, derived as the hooks derive their
// own (#1491); "" for no place or an unreadable config.
func CircleOf(pane proto.Pane) string {
	if pane.ID == "" {
		return ""
	}
	_, circle, _, err := placementCircle(placementOf(pane))
	if err != nil {
		return ""
	}
	return circle
}
