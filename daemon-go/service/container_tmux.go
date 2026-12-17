package service

// container_tmux.go is the tmux plug of the Container socket: everything
// that shells to tmux to place, launch, stop or probe a spawned agent.

import (
	"errors"
	"fmt"
	"log"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/repowire/repowire/daemon-go/proto"
)

// tmuxContainer is the tmux plug of the Container socket
// (rfcs/agent-container.md). It shells to the `tmux` CLI. It reproduces spawn_peer's
// get-or-create-session + unique-window-name flow without libtmux, writes the
// spawn hint before launch (so codex's late MCP boot can discover its circle),
// then starts the command directly in the newly created pane. Commands can
// contain a multi-kilobyte captured PATH, so launch uses respawn-pane's direct
// shell-command argument rather than interactive terminal input.
type tmuxContainer struct{}

// NewTmuxContainer returns the tmux plug (shells to `tmux`).
func NewTmuxContainer() Container { return tmuxContainer{} }

// Kind names the plug.
func (tmuxContainer) Kind() string { return "tmux" }

// Launch writes the spawn hint and replaces the placeholder shell of a fresh
// (or reserved) pane with the launch command.
func (c tmuxContainer) Launch(cfg SpawnConfig) (SpawnResult, error) {
	placement := cfg.Reserved
	if placement == nil {
		created, err := c.Reserve(cfg)
		if err != nil {
			return SpawnResult{}, err
		}
		placement = &created
	}

	// Drop the spawn hint BEFORE launch so a fast-registering runtime sees it.
	var rolePtr *string
	if cfg.Role != "" {
		r := string(cfg.Role)
		rolePtr = &r
	}
	writeHint(cfg.Path, string(cfg.Backend), cfg.Circle, placement.PaneID, rolePtr, cfg.PeerID, cfg.Message != nil)

	command := commandWithEnv(cfg.Command, cfg.Env)
	if err := tmuxStartCommand(placement.PaneID, command); err != nil {
		return SpawnResult{}, fmt.Errorf("tmux launch command: %w", err)
	}

	return SpawnResult{
		DisplayName: placement.DisplayName,
		TmuxSession: placement.TmuxSession,
		PaneID:      placement.PaneID,
		Message:     cfg.Message,
	}, nil
}

// Reserve creates a placeholder-shell pane according to the configured
// circle boundary (or beside TargetPane when SameWindow is set).
func (tmuxContainer) Reserve(cfg SpawnConfig) (PanePlacement, error) {
	displayName := filepath.Base(cfg.Path)
	if cfg.CircleBoundary == proto.CircleBoundaryWindow || (cfg.SameWindow && cfg.TargetPane != "") {
		paneID, err := tmuxQuery(windowSplitArgs(cfg.TargetPane, cfg.Path)...)
		if err == nil && paneID != "" {
			target, err := tmuxQuery("display-message", "-t", paneID, "-p", "#{session_name}:#{window_name}")
			if err != nil || target == "" {
				return PanePlacement{}, fmt.Errorf("tmux could not resolve window for %s: %w", paneID, err)
			}
			return PanePlacement{PaneID: paneID, TmuxSession: target, DisplayName: displayName}, nil
		}
		if cfg.CircleBoundary == proto.CircleBoundaryWindow {
			return PanePlacement{}, fmt.Errorf("tmux split-window: %w", err)
		}
	}

	paneID, err := ensureSession(cfg.Circle, cfg.Path, displayName)
	if err != nil {
		return PanePlacement{}, err
	}
	windowName := displayName
	if paneID == "" {
		windowName = uniqueWindowName(cfg.Circle, displayName)
		// Qualify the exact session; a bare numeric circle is a window index.
		paneID, err = tmuxQuery("new-window", "-P", "-F", "#{pane_id}", "-t", "="+cfg.Circle+":", "-n", windowName, "-c", cfg.Path)
		if err != nil {
			return PanePlacement{}, fmt.Errorf("tmux new-window: %w", err)
		}
	}
	target := cfg.Circle + ":" + windowName
	if paneID == "" {
		return PanePlacement{}, fmt.Errorf("tmux did not return a pane for %s", target)
	}
	return PanePlacement{PaneID: paneID, TmuxSession: target, DisplayName: windowName}, nil
}

// tmuxStartCommand replaces the fresh shell in paneID with command. The pane is
// created immediately above and its spawn hint has already been persisted, so
// killing that placeholder shell is safe and a fast runtime can still recover
// its requested identity. Passing command as respawn-pane's shell-command avoids
// interactive editor limits while retaining tmux's normal shell parsing.
func tmuxStartCommand(paneID, command string) error {
	cmd, cancel := TmuxCommand("respawn-pane", "-k", "-t", paneID, command)
	defer cancel()
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("respawn-pane: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func windowSplitArgs(targetPane, path string) []string {
	return []string{"split-window", "-P", "-F", "#{pane_id}", "-t", targetPane, "-c", path}
}

// Stop wraps `tmux kill-pane -t <pane>`; true on success. Pane ids survive
// renames, so this is the preferred kill handle for daemon-spawned peers.
func (tmuxContainer) Stop(paneID string) bool {
	if paneID == "" {
		return false
	}
	cmd, cancel := TmuxCommand("kill-pane", "-t", paneID)
	defer cancel()
	return cmd.Run() == nil
}

// Probe wraps `tmux display-message` (delegates to realProbeTmuxPane).
func (tmuxContainer) Probe(paneID string) *PlaceEvidence {
	return realProbeTmuxPane(paneID)
}

// ensureSession returns the first pane of a new session, or an empty string
// when the exact session already exists.
func ensureSession(session, dir, windowName string) (string, error) {
	if _, err := tmuxQuery("has-session", "-t", "="+session); err == nil {
		return "", nil
	}
	paneID, err := tmuxQuery("new-session", "-d", "-P", "-F", "#{pane_id}", "-s", session, "-c", dir, "-n", windowName)
	if err != nil {
		return "", fmt.Errorf("tmux new-session: %w", err)
	}
	return paneID, nil
}

// uniqueWindowName ports _unique_window_name: the base name, suffixed until
// it is free in the session. Best-effort: a listing failure returns the base
// name (tmux will still pick a working window).
func uniqueWindowName(session, base string) string {
	out, err := tmuxQuery("list-windows", "-t", "="+session, "-F", "#{window_name}")
	if err != nil {
		return base
	}
	existing := map[string]struct{}{}
	for _, name := range strings.Split(strings.TrimSpace(out), "\n") {
		if name != "" {
			existing[name] = struct{}{}
		}
	}
	return uniqueLabel(base, existing)
}

// uniqueLabel appends -2, -3, ... to base until it is not in taken.
func uniqueLabel(base string, taken map[string]struct{}) string {
	if _, ok := taken[base]; !ok {
		return base
	}
	for i := 2; ; i++ {
		candidate := fmt.Sprintf("%s-%d", base, i)
		if _, ok := taken[candidate]; !ok {
			return candidate
		}
	}
}

// realProbeTmuxPane ports probe_tmux_pane: `tmux display-message` for one pane,
// returning nil when tmux is unavailable, the pane is gone, or the fields are
// incomplete. This is the default probe seam for NewFileOwnership and the tmux plug's
// Probe.
func realProbeTmuxPane(paneID string) *PlaceEvidence {
	if paneID == "" {
		return nil
	}
	cmd, cancel := TmuxCommand("display-message", "-t", paneID, "-p", tmuxEvidenceFormat)
	defer cancel()
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	return tmuxEvidenceFrom(paneID, strings.TrimRight(string(out), "\n"))
}

// tmuxEvidenceFormat is the pane evidence display-message prints.
const tmuxEvidenceFormat = "#{session_name}\t#{window_id}\t#{window_name}\t#{pane_current_path}\t#{pane_pid}\t#{window_panes}\t#{start_time}"

// tmuxEvidenceFrom parses tmuxEvidenceFormat's line for paneID, or nil when
// its fields are incomplete.
func tmuxEvidenceFrom(paneID, line string) *PlaceEvidence {
	parts := strings.Split(line, "\t")
	if len(parts) < 6 || parts[0] == "" || parts[1] == "" || parts[2] == "" || parts[4] == "" {
		return nil
	}
	serverStart := 0.0
	if len(parts) >= 7 {
		serverStart, _ = strconv.ParseFloat(parts[6], 64) // older tmux: no start_time, stays 0
	}
	// window_panes is not kept, but a window that reports no panes is not
	// evidence.
	if windowPanes, err := strconv.Atoi(parts[5]); err != nil || windowPanes < 1 {
		return nil
	}
	rootPID, _ := strconv.Atoi(parts[4])
	return &PlaceEvidence{
		Kind:        "tmux",
		PlaceID:     paneID,
		SessionName: parts[0],
		WindowID:    parts[1],
		Label:       parts[0] + ":" + parts[2],
		CurrentPath: parts[3],
		RootPID:     rootPID,
		Epoch:       serverStart,
	}
}

// ErrOtherTmuxServer is ProbeConclusive's answer when the tmux server that
// answered is not the pane's own: the pane is on another server. The error
// is an *OtherTmuxServerError naming the server that answered.
var ErrOtherTmuxServer = errors.New("another tmux server answered")

// OtherTmuxServerError is ErrOtherTmuxServer with the socket that answered.
type OtherTmuxServerError struct{ Pane, Socket string }

func (e *OtherTmuxServerError) Error() string {
	return fmt.Sprintf("%v for %s: %s", ErrOtherTmuxServer, e.Pane, e.Socket)
}

func (e *OtherTmuxServerError) Unwrap() error { return ErrOtherTmuxServer }

// ProbeConclusive is Probe for a destructive proof (#1496): it tells a pane
// tmux says is gone (nil, nil) from one tmux did not answer for (an error),
// which Probe reads alike as nil. The answering server names its socket, so
// gone is only what the pane's own recorded server says: it has no such pane
// (tmux prints the socket and an empty pane id), or no server listens at that
// socket. A server at another socket is ErrOtherTmuxServer. No server at any
// other path, an unrecorded socket, or any other answer is an error: a wrong
// path or an unclear answer never reads as gone.
func (tmuxContainer) ProbeConclusive(pane proto.Pane) (*PlaceEvidence, error) {
	if pane.Socket == "" {
		return nil, fmt.Errorf("the tmux server of %s is not recorded", pane.ID)
	}
	format := "#{socket_path}\t#{pane_id}\t" + tmuxEvidenceFormat
	cmd, cancel := TmuxCommand("display-message", "-t", pane.ID, "-p", format)
	defer cancel()
	out, err := cmd.Output()
	if err != nil {
		if tmuxSaysGone(err, pane.Socket) {
			return nil, nil
		}
		if tmuxCannotFind(err) {
			// An older tmux (3.1c) fails a missing pane without naming its
			// server: ask that server which socket it is.
			return nil, tmuxOwnServerLacks(pane)
		}
		return nil, fmt.Errorf("tmux did not answer for %s: %w%s", pane.ID, err, tmuxStderr(err))
	}
	answer := strings.TrimSuffix(string(out), "\n")
	socket, rest, ok := strings.Cut(answer, "\t")
	id, line, ok2 := strings.Cut(rest, "\t")
	switch {
	// A newline is field data (a path may hold one); a tab is not, so the
	// answer has exactly the format's fields.
	case !ok || !ok2 || socket == "" || strings.Count(answer, "\t") != strings.Count(format, "\t"):
		return nil, fmt.Errorf("tmux gave an unreadable answer for %s: %q", pane.ID, answer)
	case proto.CanonicalSocket(socket) != proto.CanonicalSocket(pane.Socket):
		return nil, &OtherTmuxServerError{Pane: pane.ID, Socket: socket}
	case id == "":
		return nil, nil // the pane's own server has no such pane: tmux prints no pane id

	case id != pane.ID:
		return nil, fmt.Errorf("tmux gave an unreadable answer for %s: %q", pane.ID, answer)
	}
	if ev := tmuxEvidenceFrom(pane.ID, line); ev != nil && ev.RootPID > 0 {
		return ev, nil
	}
	return nil, fmt.Errorf("tmux gave unreadable evidence for %s: %q", pane.ID, line)
}

// tmuxCannotFind reports whether tmux's failure is its diagnostic for a pane
// or window its server does not have ("can't find pane: %9"), which names
// no server.
func tmuxCannotFind(err error) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return false
	}
	stderr := strings.TrimSpace(string(exit.Stderr))
	return strings.HasPrefix(stderr, "can't find pane") || strings.HasPrefix(stderr, "can't find window")
}

// tmuxOwnServerLacks is the reading of a "can't find" answer: nil (gone) when
// the server that gave it names itself the pane's own socket, an
// *OtherTmuxServerError when it names another, else an error.
func tmuxOwnServerLacks(pane proto.Pane) error {
	cmd, cancel := TmuxCommand("display-message", "-p", "#{socket_path}")
	defer cancel()
	out, err := cmd.Output()
	socket := strings.TrimSuffix(string(out), "\n")
	switch {
	case err != nil || socket == "":
		return fmt.Errorf("tmux could not find %s and did not say which server it is: %v%s", pane.ID, err, tmuxStderr(err))
	case proto.CanonicalSocket(socket) != proto.CanonicalSocket(pane.Socket):
		return &OtherTmuxServerError{Pane: pane.ID, Socket: socket}
	}
	return nil
}

// tmuxSaysGone reports whether tmux's failure says the pane is gone: no
// server listens at socket, the pane's own recorded socket ("" never
// matches), which tmux names in its diagnostic. A failure that does not
// name the server (such as "can't find pane" from an older tmux) is not
// evidence: which server said it is unknown.
func tmuxSaysGone(err error, socket string) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return false
	}
	path, ok := tmuxNoServerAt(strings.TrimSpace(string(exit.Stderr)))
	return ok && socket != "" && proto.CanonicalSocket(path) == proto.CanonicalSocket(socket)
}

// tmuxNoServerAt is the socket path tmux found no server at, from its
// diagnostic: "no server running on <path>" (Linux), or "error connecting
// to <path> (No such file or directory)" or "(Connection refused)" (a socket
// with no server). Any other connect error (a path that is not a socket, no
// permission) is not one.
func tmuxNoServerAt(stderr string) (string, bool) {
	for _, line := range strings.Split(stderr, "\n") {
		if path, ok := strings.CutPrefix(line, "no server running on "); ok {
			return strings.TrimSpace(path), true
		}
		rest, ok := strings.CutPrefix(line, "error connecting to ")
		if !ok {
			continue
		}
		for _, why := range []string{" (No such file or directory)", " (Connection refused)"} {
			if path, ok := strings.CutSuffix(strings.TrimSpace(rest), why); ok {
				return path, true
			}
		}
	}
	return "", false
}

// tmuxStderr is tmux's diagnostic in err, for an error message.
func tmuxStderr(err error) string {
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(exit.Stderr) > 0 {
		return ": " + strings.TrimSpace(string(exit.Stderr))
	}
	return ""
}

// tmuxQuery returns trimmed stdout, preserving stderr diagnostics on failure.
func tmuxQuery(args ...string) (string, error) {
	cmd, cancel := TmuxCommand(args...)
	defer cancel()
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
			return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// TmuxPaneGone asks the daemon's tmux server whether paneID is gone. Only
// tmux's own answer counts (tmuxPaneGoneFrom); sure is false otherwise, with
// the error that left it unsure.
func TmuxPaneGone(paneID string) (gone, sure bool, err error) {
	// One field, so no separator a locale could rewrite (#1402).
	cmd, cancel := TmuxCommand("display-message", "-t", paneID, "-p", "#{pane_id}")
	defer cancel()
	out, err := cmd.Output()
	gone, sure = tmuxPaneGoneFrom(paneID, out, err)
	return gone, sure, err
}

// tmuxPaneGoneFrom reads tmux's answer for paneID. Only what tmux positively
// reports is gone: no such pane, or no server on the socket. Any other
// failure (a timeout, a busy server, an exec error) is not evidence, and
// sure is false.
func tmuxPaneGoneFrom(paneID string, out []byte, err error) (gone, sure bool) {
	if err == nil {
		return strings.TrimSpace(string(out)) != paneID, true
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		stderr := string(exit.Stderr)
		for _, said := range []string{"can't find pane", "no server running", "error connecting to"} {
			if strings.Contains(stderr, said) {
				return true, true
			}
		}
	}
	return false, false
}

// TmuxPanePID is #{pane_pid} for paneID on the daemon's tmux server, or ""
// when tmux does not answer (the pane is gone, or no server runs).
func TmuxPanePID(paneID string) string {
	cmd, cancel := TmuxCommand("display-message", "-t", paneID, "-p", "#{pane_pid}")
	defer cancel()
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// TmuxPane is one pane of the daemon's tmux server, as list-panes shows it.
type TmuxPane struct {
	ID, Command, CWD, Session, Window, WindowID string
	PID                                         int
}

// ListTmuxPanes lists every pane of the daemon's tmux server; nil (logged)
// when tmux does not answer. Orphan discovery and the session-closed gate
// both read it, so they cannot disagree about which panes exist.
func ListTmuxPanes() []TmuxPane {
	cmd, cancel := TmuxCommand("list-panes", "-a", "-F", "#{pane_id}\t#{pane_pid}\t#{pane_current_command}\t#{pane_current_path}\t#{session_name}\t#{window_name}\t#{window_id}")
	defer cancel()
	out, err := cmd.CombinedOutput()
	if err != nil {
		log.Printf("tmux list-panes failed: %v: %s", err, strings.TrimSpace(string(out)))
		return nil
	}
	var panes []TmuxPane
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		parts := strings.Split(line, "\t")
		if len(parts) != 7 {
			continue
		}
		pid, _ := strconv.Atoi(parts[1])
		panes = append(panes, TmuxPane{ID: parts[0], PID: pid, Command: parts[2], CWD: parts[3], Session: parts[4], Window: parts[5], WindowID: parts[6]})
	}
	if len(panes) == 0 && len(out) > 0 {
		log.Printf("tmux list-panes returned unparseable output: %q", strings.TrimSpace(string(out)))
	}
	return panes
}
