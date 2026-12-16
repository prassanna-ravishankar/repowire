package service

// container_rex.go is the rex plug of the Container socket
// (rfcs/agent-container.md): everything that shells to rex to place, launch,
// stop or probe a spawned agent. Its place ids are rex block ids
// ("block:<uuid>", proto.IsRexBlock), which never collide with tmux's %N, so
// routedContainer sends each id to its own plug.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/rexcmd"
)

// rexPlaceholder is what a reserved block runs until Launch: it reads one
// line, the path of a launch script, and runs it. A launch command can hold
// a multi-kilobyte captured PATH, more than a terminal's line discipline
// takes as input, so only the short path is typed into the block.
const rexPlaceholder = `IFS= read -r f && exec sh "$f"`

// rexContainer is the rex plug. A circle is a rex session labelled with the
// circle's name, as it is a tmux session for the tmux plug, and each spawned
// agent gets its own tab there, labelled with its display name.
type rexContainer struct{}

// NewRexContainer returns the rex plug (shells to `rex`).
func NewRexContainer() Container { return rexContainer{} }

// Kind names the plug.
func (rexContainer) Kind() string { return "rex" }

// Reserve opens a placeholder block: beside TargetPane when SameWindow asks
// for it (restart keeps the replacement beside the block it replaces), else
// in a new tab of the circle's session. Window-boundary circles name tmux
// windows (window-N), so the rex plug declares them unsupported.
func (rexContainer) Reserve(cfg SpawnConfig) (PanePlacement, error) {
	if cfg.CircleBoundary == proto.CircleBoundaryWindow {
		return PanePlacement{}, fmt.Errorf("the rex container supports daemon.circle_boundary session only")
	}
	name := filepath.Base(cfg.Path)
	if cfg.SameWindow && proto.IsRexBlock(cfg.TargetPane) {
		id, err := rexBlockID(rexcmd.Output("", "run", "-s", cfg.TargetPane, "-b", cfg.TargetPane, "--split", "right",
			"--focus=false", "-c", cfg.Path, "--json", "--", "sh", "-c", rexPlaceholder))
		if err == nil {
			b, _, err := rexcmd.Inspect("", id)
			if err != nil {
				return PanePlacement{}, fmt.Errorf("rex could not resolve the tab of %s: %w", id, err)
			}
			return PanePlacement{PaneID: id, TmuxSession: b.SessionLabel + ":" + b.WindowLabel, DisplayName: name}, nil
		}
		// A failed split falls back to a new tab, as for tmux.
	}

	session, labels, err := rexSession(cfg.Circle)
	if err != nil {
		return PanePlacement{}, err
	}
	name = uniqueLabel(name, labels)
	var id string
	if session == "" {
		id, err = rexBlockID(rexcmd.Output("", "new", cfg.Circle, "--window", name, "-c", cfg.Path, "--json", "--", "sh", "-c", rexPlaceholder))
	} else {
		id, err = rexBlockID(rexcmd.Output("", "window", "new", "-s", session, name, "--focus=false", "-c", cfg.Path, "--json", "--", "sh", "-c", rexPlaceholder))
	}
	if err != nil {
		return PanePlacement{}, fmt.Errorf("rex open tab in %s: %w", cfg.Circle, err)
	}
	return PanePlacement{PaneID: id, TmuxSession: cfg.Circle + ":" + name, DisplayName: name}, nil
}

// Launch writes the spawn hint, then hands the reserved block's placeholder
// a script that runs the launch command.
func (c rexContainer) Launch(cfg SpawnConfig) (SpawnResult, error) {
	placement := cfg.Reserved
	if placement == nil {
		created, err := c.Reserve(cfg)
		if err != nil {
			return SpawnResult{}, err
		}
		placement = &created
	}
	var rolePtr *string
	if cfg.Role != "" {
		r := string(cfg.Role)
		rolePtr = &r
	}
	writeHint(cfg.Path, string(cfg.Backend), cfg.Circle, placement.PaneID, rolePtr, cfg.PeerID, cfg.Message != nil)

	script, err := os.CreateTemp("", "repowire-rex-launch-*.sh")
	if err != nil {
		return SpawnResult{}, fmt.Errorf("rex launch script: %w", err)
	}
	// The script removes itself first: it holds the launch env, and only the
	// placeholder that reads its path needs it.
	_, err = script.WriteString("rm -f \"$0\"\n" + commandWithEnv(cfg.Command, cfg.Env) + "\n")
	if closeErr := script.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		input, _ := json.Marshal(map[string]string{"data": script.Name() + "\r"})
		_, err = rexcmd.Output("", "block", "call", "-s", placement.PaneID, "-b", placement.PaneID, "write", string(input))
	}
	if err != nil {
		_ = os.Remove(script.Name())
		return SpawnResult{}, fmt.Errorf("rex launch command: %w", err)
	}
	return SpawnResult{DisplayName: placement.DisplayName, TmuxSession: placement.TmuxSession, PaneID: placement.PaneID, Message: cfg.Message}, nil
}

// Stop closes the block and ends what runs in it; true on success.
func (rexContainer) Stop(id string) bool {
	if !proto.IsRexBlock(id) {
		return false
	}
	_, err := rexcmd.Output("", "api", "call", "-s", id, "block.close", `{"block_id":"`+id+`"}`)
	return err == nil
}

// Probe reads the block's session, tab and processes. Its WindowID is rex's
// own (window:<uuid>), which names no window-boundary circle. Block ids are never
// reused, so the evidence has no epoch: a record from before a rex server
// restart still names the block rex restored.
func (rexContainer) Probe(id string) *PlaceEvidence {
	if !proto.IsRexBlock(id) {
		return nil
	}
	b, found, err := rexcmd.Inspect("", id)
	if err != nil || !found {
		return nil
	}
	return &PlaceEvidence{
		Kind:        "rex",
		PlaceID:     id,
		SessionName: b.SessionLabel,
		WindowID:    b.WindowID,
		Label:       b.SessionLabel + ":" + b.WindowLabel,
		CurrentPath: b.Cwd,
		RootPID:     b.RootPID,
	}
}

// rexSession is the id of the session labelled circle ("" when there is
// none) and the labels of its tabs.
func rexSession(circle string) (string, map[string]struct{}, error) {
	out, err := rexcmd.Output("", "ls", "--json")
	if err != nil {
		return "", nil, fmt.Errorf("rex ls: %w", err)
	}
	var list struct {
		Sessions []struct {
			SessionID string `json:"session_id"`
			Label     string `json:"label"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return "", nil, fmt.Errorf("rex ls: %w", err)
	}
	for _, s := range list.Sessions {
		if s.Label != circle {
			continue
		}
		labels := map[string]struct{}{}
		if out, err := rexcmd.Output("", "session", "inspect", s.SessionID, "--json"); err == nil {
			var view struct {
				Windows []struct {
					Label string `json:"label"`
				} `json:"windows"`
			}
			if json.Unmarshal(out, &view) == nil {
				for _, w := range view.Windows {
					labels[w.Label] = struct{}{}
				}
			}
		}
		return s.SessionID, labels, nil
	}
	return "", nil, nil
}

// rexBlockID reads the first block id from a rex creation result (`run`,
// `window new` or `new`).
func rexBlockID(out []byte, err error) (string, error) {
	if err != nil {
		return "", err
	}
	var created struct {
		BlockIDs       []string `json:"block_ids"`
		InitialWindows []struct {
			BlockIDs []string `json:"block_ids"`
		} `json:"initial_windows"`
	}
	if err := json.Unmarshal(out, &created); err != nil {
		return "", err
	}
	if len(created.InitialWindows) > 0 {
		created.BlockIDs = created.InitialWindows[0].BlockIDs
	}
	if len(created.BlockIDs) == 0 || !proto.IsRexBlock(created.BlockIDs[0]) {
		return "", fmt.Errorf("rex returned no block: %s", strings.TrimSpace(string(out)))
	}
	return created.BlockIDs[0], nil
}

var rexServer struct {
	sync.Mutex
	address string
}

// RexServerAddress is the address of the rex server the daemon's rex calls
// reach, as rex reports it ($REX_SERVER in its blocks), so a hook's pane and
// the daemon's name one block the same way. Kept once known; "" while no
// server answers.
func RexServerAddress() string {
	rexServer.Lock()
	defer rexServer.Unlock()
	if rexServer.address != "" {
		return rexServer.address
	}
	out, err := rexcmd.Output("", "whoami", "--json")
	if err != nil {
		return ""
	}
	var who struct {
		Endpoint string `json:"endpoint"`
	}
	if json.Unmarshal(out, &who) == nil {
		rexServer.address = who.Endpoint
	}
	return rexServer.address
}
