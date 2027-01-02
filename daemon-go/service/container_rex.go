package service

// container_rex.go is the rex plug of the Container socket
// (rfcs/agent-container.md): everything that shells to rex to place, launch,
// stop or probe a spawned agent. Its place ids are rex block ids
// ("block:<uuid>", proto.IsRexBlock), which never collide with tmux's %N, so
// routedContainer sends each id to its own plug.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/rexcmd"
)

// ClaudeChannelServer names the channel server in Claude's launch line when
// setup's experimental channel transport is on.
const ClaudeChannelServer = "server:repowire-channel"

// rexPlaceholder is what a reserved block runs until Launch: it reads one
// line, the path of a launch script, and runs it. A launch command can hold
// a multi-kilobyte captured PATH, more than a terminal's line discipline
// takes as input, so only the short path is typed into the block. Any other
// line is a person's command (a failed restart tells them to run
// would_run.manual there): it runs, and the block keeps a shell.
const rexPlaceholder = `IFS= read -r f; case "$f" in */repowire-rex-launch-*.sh) [ -f "$f" ] && exec sh "$f";; esac; eval "$f"; exec "${SHELL:-/bin/sh}" -i`

// rexCircles serializes finding and opening a circle's session and tab.
var rexCircles sync.Mutex

// rexContainer is the rex plug. A circle is a rex session labelled with the
// circle's name, as it is a tmux session for the tmux plug, and each spawned
// agent gets its own tab there, labelled with its display name.
type rexContainer struct{}

// NewRexContainer returns the rex plug (shells to `rex`).
func NewRexContainer() Container { return rexContainer{} }

// Kind names the plug.
func (rexContainer) Kind() string { return "rex" }

// Reserve opens a placeholder block: beside TargetPane when SameWindow or the
// window boundary asks for it (restart keeps the replacement beside the block
// it replaces; a window circle is one rex tab, window-<uuid>), else in a new
// tab of the circle's session.
func (c rexContainer) Reserve(cfg SpawnConfig) (PanePlacement, error) {
	if refusal := RexRefusal(cfg.Backend, cfg.Command); refusal != nil {
		return PanePlacement{}, refusal
	}
	// Read before the block exists: a launch that later reads the same
	// instance knows no restart replaced the placeholder in between.
	epoch, err := rexcmd.Started("")
	if err != nil {
		return PanePlacement{}, fmt.Errorf("rex server identity unavailable: %w", err)
	}
	placement, err := c.reserve(cfg)
	placement.Epoch = epoch
	return placement, err
}

// RexRefusal is the 422 for an agent that cannot register from a rex block,
// launched by command: nil when it can.
func RexRefusal(backend proto.AgentType, command string) *SpawnError {
	switch {
	case backend == proto.AgentPi || backend == proto.AgentOpenCode:
		// Their plugins name their place by $TMUX_PANE only, so in a rex
		// block they would never register against it.
		return &SpawnError{Status: 422, Detail: string(backend) + " cannot run in a rex block yet: its plugin knows only tmux panes. Spawn it with daemon.container: tmux."}
	case backend == proto.AgentClaudeCode && strings.Contains(command, ClaudeChannelServer):
		// The channel server registers by $TMUX_PANE only, and in channel
		// mode it is Claude's only registration.
		return &SpawnError{Status: 422, Detail: "Claude in channel mode (repowire setup --experimental-channels) cannot run in a rex block yet: the channel server knows only tmux panes. Spawn it with daemon.container: tmux."}
	}
	return nil
}

func (rexContainer) reserve(cfg SpawnConfig) (PanePlacement, error) {
	name := filepath.Base(cfg.Path)
	window := cfg.CircleBoundary == proto.CircleBoundaryWindow
	if window && !proto.IsRexPlace(cfg.TargetPane) {
		return PanePlacement{}, fmt.Errorf("a rex window circle needs a rex target, not %q", cfg.TargetPane)
	}
	if (cfg.SameWindow || window) && proto.IsRexPlace(cfg.TargetPane) {
		target, err := rexcmd.BlockOf("", cfg.TargetPane)
		if err == nil {
			var id string
			id, err = rexBlockID(rexcmd.Output("", "run", "-s", target, "-b", target, "--split", "right",
				"--focus=false", "-c", cfg.Path, "--json", "--", "sh", "-c", rexPlaceholder))
			if err == nil {
				b, _, err := rexcmd.Inspect("", id)
				if err != nil {
					return PanePlacement{}, fmt.Errorf("rex could not resolve the tab of %s: %w", id, err)
				}
				return PanePlacement{PaneID: id, TmuxSession: b.SessionLabel + ":" + b.WindowLabel, DisplayName: name}, nil
			}
		}
		if window { // a window circle has no other tab to fall back to
			return PanePlacement{}, fmt.Errorf("rex split beside %s: %w", cfg.TargetPane, err)
		}
		// A failed split falls back to a new tab, as for tmux.
	}

	// One circle's lookup and creation at a time: rex accepts two sessions
	// with one label, and two spawns into a new circle would each make one.
	rexCircles.Lock()
	defer rexCircles.Unlock()
	session, label, labels, err := rexSession(cfg.Circle)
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
	if label == "" {
		label = cfg.Circle // the session rex just made, labelled the circle
	}
	// The locator is the session's own label, as the probe reads it back
	// (ownership is proven against it), not the circle it names (#1493).
	return PanePlacement{PaneID: id, TmuxSession: label + ":" + name, DisplayName: name}, nil
}

// Launch hands the reserved block's placeholder a script that runs the
// launch command, with the spawn hint written once the block is known to be
// the one reserved, and taken back if the hand-over fails.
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

	// The server instance the block runs under keys its proof: the spawned
	// mark and the ownership record prove the block only while the same
	// instance holds it. Without one the agent could never be proven, so the
	// launch fails before it starts.
	epoch, err := rexcmd.Started("")
	if err != nil {
		return SpawnResult{}, fmt.Errorf("rex server identity unavailable: %w", err)
	}
	if epoch != placement.Epoch {
		// The server restarted since the block was reserved: what holds its id
		// now is a restored login shell, not the placeholder.
		return SpawnResult{}, fmt.Errorf("the rex server restarted since block %s was reserved; not launching into the restored block", placement.PaneID)
	}

	script, err := os.CreateTemp("", "repowire-rex-launch-*.sh")
	if err != nil {
		return SpawnResult{}, fmt.Errorf("rex launch script: %w", err)
	}
	_, err = script.WriteString(rexLaunchScript(commandWithEnv(cfg.Command, cfg.Env)))
	if closeErr := script.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = removeLaunchScript(script.Name()) // never handed over
	} else {
		writeHint(cfg.Path, string(cfg.Backend), cfg.Circle, placement.PaneID, rolePtr, cfg.PeerID, cfg.ResumeID, cfg.Message != nil)
		input, _ := json.Marshal(map[string]string{"data": script.Name() + "\r"})
		if _, err = rexcmd.Output("", "block", "call", "-s", placement.PaneID, "-b", placement.PaneID, "write", string(input)); err != nil {
			// The call can fail (its timeout, say) after rex delivered the input.
			err = withdrawLaunch(script.Name(), placement.PaneID, err)
		} else {
			err = awaitLaunchTaken(script.Name(), placement.PaneID)
		}
	}
	if err != nil {
		dropHint(cfg.Path, string(cfg.Backend), placement.PaneID)
		return SpawnResult{}, fmt.Errorf("rex launch command: %w", err)
	}
	ensureRexWatch()
	return SpawnResult{DisplayName: placement.DisplayName, TmuxSession: placement.TmuxSession, PaneID: placement.PaneID, Message: cfg.Message, Epoch: epoch}, nil
}

// rexLaunchAck bounds how long Launch waits for the placeholder to take its
// script: it is waiting on read, so it answers in milliseconds.
var rexLaunchAck = 5 * time.Second

// awaitLaunchTaken waits until the block's placeholder has taken the launch
// script at path, which the script acknowledges by removing itself as its
// first act (rexLaunchScript). rex accepting the write says only that rex
// took the input: a placeholder that died, or a terminal that dropped the
// line, would otherwise be reported as a launched agent with its ownership
// recorded (#1499). Past the bound Launch removes the script itself; whichever
// removal comes first decides, so a script taken at the last moment is still
// a launch, and one removed here can no longer run.
func awaitLaunchTaken(path, block string) error {
	for deadline := time.Now().Add(rexLaunchAck); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return nil
		}
	}
	return withdrawLaunch(path, block, fmt.Errorf("block %s did not take the launch within %s (its placeholder is gone or the input was dropped)", block, rexLaunchAck))
}

// ErrLaunchMayStart marks a failed launch whose script could not be taken
// back: the agent may still start in the block, so a second launch could run
// two.
var ErrLaunchMayStart = errors.New("the launch may still start there; check the block before spawning again")

// removeLaunchScript is the unlink that decides a launch; a var for tests.
var removeLaunchScript = os.Remove

// withdrawLaunch takes back the launch script at path after cause. nil means
// the placeholder removed it first, so the agent was launched despite cause;
// otherwise the error says whether it can still start. A failed unlink is
// tried once more, and the last one decides: nothing unlinks the script after
// it, so what it found stays true of the launch reported.
func withdrawLaunch(path, block string, cause error) error {
	err := removeLaunchScript(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		err = removeLaunchScript(path)
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		// Not revoked: the script is still there for a late placeholder.
		return fmt.Errorf("%w; its launch script %s could not be withdrawn from block %s (%v): %w", cause, path, block, err, ErrLaunchMayStart)
	}
	return fmt.Errorf("%w; nothing was started", cause)
}

// rexLaunchScript is the script the placeholder runs. Its first act, removing
// itself (it holds the launch env), is its claim on the launch and its
// acknowledgement to awaitLaunchTaken: only one of the script and Launch's
// timeout cleanup can win the unlink, so the agent starts only when the script
// won (an `rm` without -f fails on a path already removed), and never after
// Launch has reported that nothing started (#1596 review).
//
// It then execs command, so the agent replaces the script's shell and is the
// block's root process, which restart signals when the peer reports no agent
// pid (Codex). Only a command that is certainly one simple command is exec'd
// directly: no sh exec's the last command of sh -c for certain (dash does
// not). Anything else runs as tmux's respawn-pane runs it, through exec sh -c,
// where the agent may stay the shell's child.
func rexLaunchScript(command string) string {
	line := "exec sh -c " + ShellQuote(command)
	if simpleCommand(command) {
		line = "exec " + command
	}
	return "rm \"$0\" || exit 1\n" + line + "\n"
}

// simpleCommand reports whether command is certainly one simple command that
// exec can run: words of plain characters (letters, digits and _./:@%+,=-)
// or complete single-quoted strings, the first a plain program name, not an
// assignment and not a shell word exec cannot run. Anything else (double
// quotes, $, globs, backslashes, operators, redirections, newlines) is not.
func simpleCommand(command string) bool {
	var words []string
	word, quoted, inQuote := "", false, false
	for _, r := range command {
		switch {
		case inQuote:
			if r == '\'' {
				inQuote = false
			} else if r == '\n' {
				return false
			}
			word += string(r)
		case r == '\'':
			inQuote, quoted = true, true
			word += string(r)
		case r == ' ' || r == '\t':
			if word != "" {
				words = append(words, word)
			}
			word = ""
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', strings.ContainsRune("_./:@%+,=-", r):
			word += string(r)
		default:
			return false
		}
		if len(words) == 0 && quoted {
			return false // a quoted program name
		}
	}
	if inQuote {
		return false
	}
	if word != "" {
		words = append(words, word)
	}
	return len(words) > 0 && !strings.Contains(words[0], "=") && !shellWords[words[0]]
}

// shellWords are the first words exec cannot run as a program: shell
// keywords and builtins.
var shellWords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(". : [ ! { } alias bg break case cd command continue declare do done elif else esac eval exec exit export false fc fg fi for function getopts hash if in jobs kill let local newgrp printf pwd read readonly return select set shift source test then time times trap true type typeset ulimit umask unalias unset until wait while echo") {
		m[w] = true
	}
	return m
}()

// Stop refuses: a rex block id outlives a rex server restart, which restores
// another process under it, so an id alone proves nothing. StopPlace closes
// a block, with the evidence it was proven on (rexClose).
func (rexContainer) Stop(id string) bool {
	log.Printf("rex stop needs proven evidence: refusing to close %s by id alone", id)
	return false
}

// rexClose is the only place a rex block is closed: only while the server
// instance proven holds it, read again conclusively just before the close (a
// restart since the proof restored another process under the id), and never
// without proven evidence. A circle's session the block leaves empty stays:
// rex keeps an empty session, has no destroy-if-empty, and a tab opened
// between a check and a destroy would be closed unproven. The circle's next
// spawn opens its tab there.
func rexClose(id string, proven *PlaceEvidence) bool {
	if !proto.IsRexBlock(id) || proven == nil || proven.Epoch == 0 {
		return false
	}
	ev, err := rexEvidence(id)
	if err != nil || ev == nil || ev.Epoch != proven.Epoch {
		return false
	}
	_, err = rexcmd.Output("", "api", "call", "-s", id, "block.close", `{"block_id":"`+id+`"}`)
	return err == nil
}

// Probe reads the block's session, tab and processes; a window id probes the
// tab's focused block. Its WindowID (window:<uuid>) names the window-boundary
// circle window-<uuid>. Its Epoch is the rex server's start, which names the
// server instance: a restarted server restores the block under its id but not
// its program (rex 1.0.1 opens a login shell there), so proof earned under
// another instance proves nothing. Nil when the block is gone or rex did not
// answer; rexEvidence tells the two apart. Only the daemon's own rex server
// is read: a place recorded on another endpoint is not dialed (a recorded
// endpoint is the client's word, and rex reaches network and ssh ones as the
// daemon's user) and is not judged either, so lazy repair never reads it as
// gone because the own server lacks it (#1512).
func (rexContainer) Probe(place proto.Pane) (*PlaceEvidence, error) {
	if place.Socket != "" {
		if own := RexServerAddress(); place.Socket != own {
			return nil, fmt.Errorf("rex place %s is recorded on server %s, not the daemon's own (%s): not read", place.ID, place.Socket, firstNonEmpty(own, "unknown"))
		}
	}
	return rexEvidence(place.ID)
}

// rexEvidence is the block's evidence, nil when rex says the block is gone, or
// an error when rex did not answer conclusively (no server, unreadable output,
// no server instance): that says nothing about the block, and destructive
// proof waits for an answer rather than reading it as gone.
func rexEvidence(id string) (*PlaceEvidence, error) {
	block, err := rexcmd.BlockOf("", id)
	if errors.Is(err, rexcmd.ErrPlaceNotFound) {
		return nil, nil // every session was read, and none has the window
	}
	if err != nil {
		return nil, err
	}
	b, found, err := rexcmd.Inspect("", block)
	if !found {
		return nil, nil // rex says the block does not exist (with an error)
	}
	if err != nil {
		return nil, err
	}
	epoch, err := rexcmd.Started("")
	if err != nil {
		return nil, err
	}
	ensureRexWatch()
	return &PlaceEvidence{
		Epoch:       epoch,
		Kind:        "rex",
		PlaceID:     block,
		SessionName: b.SessionLabel, // raw, as ownership records it; Circle derives the circle
		WindowID:    b.WindowID,
		Label:       b.SessionLabel + ":" + b.WindowLabel,
		CurrentPath: b.Cwd,
		RootPID:     b.RootPID,
	}, nil
}

// rexSession is the id and label of the session whose circle is circle (""
// when there is none) and the labels of its tabs: the session labelled circle, else one
// whose label names circle (proto.RexSessionCircle), as "Client Work" names
// Client-Work.
func rexSession(circle string) (string, string, map[string]struct{}, error) {
	out, err := rexcmd.Output("", "ls", "--json")
	if err != nil {
		return "", "", nil, fmt.Errorf("rex ls: %w", err)
	}
	var list struct {
		Sessions []struct {
			SessionID string `json:"session_id"`
			Label     string `json:"label"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return "", "", nil, fmt.Errorf("rex ls: %w", err)
	}
	match := -1
	for i, s := range list.Sessions {
		if s.Label == circle {
			match = i
			break
		}
		if match < 0 && proto.RexSessionCircle(s.Label) == circle {
			match = i
		}
	}
	for i, s := range list.Sessions {
		if i != match {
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
		return s.SessionID, s.Label, labels, nil
	}
	return "", "", nil, nil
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
	// failedAt is when discovery last got no answer: callers within
	// rexDiscoveryRetry take "" at once rather than each waiting out
	// another timeout (#1586 review). A failure is not a timer: the next
	// call after the window asks again.
	failedAt time.Time
}

// rexDiscoveryRetry is how long an unanswered discovery stands.
const rexDiscoveryRetry = 10 * time.Second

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
	if !rexServer.failedAt.IsZero() && time.Since(rexServer.failedAt) < rexDiscoveryRetry {
		return ""
	}
	out, err := rexcmd.Output("", "whoami", "--json")
	if err != nil {
		rexServer.failedAt = time.Now()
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

// ResetRexServerAddress forgets the rex server RexServerAddress found, so
// its next call asks rex again (a test that faked one restores it).
func ResetRexServerAddress() {
	rexServer.Lock()
	rexServer.address, rexServer.failedAt = "", time.Time{}
	rexServer.Unlock()
}

// rexWatch follows `rex events` while the daemon has rex places: a closed
// block is its pane-died, as tmux's pane-exited hook reports a pane's, and a
// renamed tab or session is tmux's window or session rename. It
// starts on the rex plug's first use (a launch, or a probe that found a
// block, as every rex peer's registration does) and is never restarted on a
// timer: when the stream ends, because the rex server stopped, the next use
// starts it again.
var rexWatch struct {
	sync.Mutex
	ctx     context.Context
	onEvent func(rexcmd.Event)
	running bool
}

// OnRexEvent sets what the rex events Repowire acts on (a closed block, a
// renamed tab or session) report to, for as long as ctx lives (main: the
// lifecycle handler, for the daemon's life).
func OnRexEvent(ctx context.Context, f func(rexcmd.Event)) {
	rexWatch.Lock()
	defer rexWatch.Unlock()
	rexWatch.ctx, rexWatch.onEvent = ctx, f
}

func ensureRexWatch() {
	rexWatch.Lock()
	defer rexWatch.Unlock()
	if rexWatch.running || rexWatch.onEvent == nil || rexWatch.ctx.Err() != nil {
		return
	}
	rexWatch.running = true
	go func(ctx context.Context, f func(rexcmd.Event)) {
		defer func() {
			rexWatch.Lock()
			rexWatch.running = false
			rexWatch.Unlock()
		}()
		if err := followRexEvents(ctx, f); err != nil && ctx.Err() == nil {
			log.Printf("rex events: the stream ended (%v); the next rex place starts it again", err)
		}
	}(rexWatch.ctx, rexWatch.onEvent)
}

// followRexEvents streams every session's events from the rex server until
// it stops or ctx ends, reporting each event Repowire acts on.
func followRexEvents(ctx context.Context, f func(rexcmd.Event)) error {
	cmd := exec.CommandContext(ctx, rexcmd.Binary(), "--autostart=false", "events", "--json")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	lines := bufio.NewScanner(out)
	lines.Buffer(make([]byte, 64*1024), 4*1024*1024) // events carry process and port lists
	for lines.Scan() {
		if ev, ok := rexcmd.ParseEvent(lines.Bytes()); ok {
			f(ev)
		}
	}
	return cmd.Wait()
}

// shells are the programs a rex block restored without its own runs: rex
// starts the user's login shell there ("-zsh" as a login shell's name).
var shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "fish": true, "dash": true, "ksh": true, "tcsh": true, "csh": true, "nu": true}

// RexBlockHoldsAShell reports whether rex block id's foreground process is a
// shell: nothing else runs in it, not an agent rex is resuming there. Any
// answer other than a readable shell (another program, an unread block) is
// false.
func RexBlockHoldsAShell(id string) bool {
	b, found, err := rexcmd.Inspect("", id)
	if err != nil || !found || b.Exited {
		return false
	}
	return shells[filepath.Base(strings.TrimPrefix(b.Command, "-"))]
}
