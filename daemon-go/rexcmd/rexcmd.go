// Package rexcmd is how Repowire's own code calls rex
// (https://www.superlogical.com/rex), the second Container plug
// (rfcs/agent-container.md). The daemon and the hooks both read a block
// through it, so they cannot disagree about what a block is.
//
// A rex block id is "block:<uuid>", never reused, so unlike a tmux pane id it
// needs no server epoch to stay unique; the server address still travels with
// it as proto.Pane.Socket.
package rexcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/repowire/repowire/daemon-go/internal/boundedcmd"
)

// Timeout bounds one rex call, with whatever it starts (boundedcmd).
const Timeout = 5 * time.Second

// macAppCLI is where Rex.app keeps its CLI under the user's home on macOS;
// the app does not put it on PATH.
const macAppCLI = "Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app/Contents/MacOS/rex"

// Binary is the rex CLI to run: the one rex names in its own blocks
// ($REX_BIN_DIR), else rex on PATH, else Rex.app's on macOS. "rex" when none
// is found, so the call fails as a missing command.
func Binary() string {
	if dir := os.Getenv("REX_BIN_DIR"); dir != "" {
		if path := filepath.Join(dir, "rex"); executable(path) {
			return path
		}
	}
	if path, err := exec.LookPath("rex"); err == nil {
		return path
	}
	if home, err := os.UserHomeDir(); err == nil {
		if path := filepath.Join(home, macAppCLI); executable(path) {
			return path
		}
	}
	return "rex"
}

func executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
}

// Command is rex run against server ("" lets rex find the local one),
// bounded by Timeout. It never starts a missing server: a probe must not
// conjure the place it is asking about.
func Command(server string, args ...string) (*exec.Cmd, context.CancelFunc) {
	return command(context.Background(), server, args...)
}

func command(ctx context.Context, server string, args ...string) (*exec.Cmd, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	full := []string{"--autostart=false"}
	if server != "" {
		full = append(full, "-S", server)
	}
	return boundedcmd.Command(ctx, Binary(), append(full, args...)...), cancel
}

// Output runs Command and returns stdout, with rex's stderr in the error.
func Output(server string, args ...string) ([]byte, error) {
	return output(context.Background(), server, args...)
}

func output(ctx context.Context, server string, args ...string) ([]byte, error) {
	cmd, cancel := command(ctx, server, args...)
	defer cancel()
	out, err := boundedcmd.Output(cmd)
	if errors.Is(err, exec.ErrNotFound) {
		return out, fmt.Errorf("rex CLI not found: not on PATH, in $REX_BIN_DIR, or in Rex.app: %w", err)
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(exit.Stderr) > 0 {
		err = &Error{Err: err, Stderr: strings.TrimSpace(string(exit.Stderr))}
	}
	return out, err
}

// Error is a rex call that rex itself refused.
type Error struct {
	Err    error
	Stderr string
}

func (e *Error) Error() string { return e.Err.Error() + ": " + e.Stderr }
func (e *Error) Unwrap() error { return e.Err }

// notFoundPattern is rex's answer that a target does not exist, with or
// without the reason it adds after a colon:
//
//	Error: session target "block:…" not found: no open block has ID "block:…"
var notFoundPattern = regexp.MustCompile(`(?m)^Error: (?:block|session|window) target "[^"\n]+" not found(?::|$)`)

// NotFound reports that rex, reached, said the target does not exist. Any
// other failure (no server, a timeout) says nothing about the block.
func NotFound(err error) bool {
	var rexErr *Error
	return errors.As(err, &rexErr) && notFoundPattern.MatchString(rexErr.Stderr)
}

// NoServer reports that there is no rex to ask: no CLI, or no server running.
// Then no block exists either; any other failure says nothing about that.
func NoServer(err error) bool {
	var rexErr *Error
	return errors.Is(err, exec.ErrNotFound) ||
		errors.As(err, &rexErr) && strings.HasPrefix(rexErr.Stderr, "Error: no Rex server is running")
}

// noProcessPattern is rex's answer for a block that is no terminal (a tunnel,
// a file system).
var noProcessPattern = regexp.MustCompile(`(?m)^Error: block \S+ has no method "process"`)

// runsNothing reports that rex, reached, said the block runs no program.
func runsNothing(err error) bool {
	var rexErr *Error
	return errors.As(err, &rexErr) && noProcessPattern.MatchString(rexErr.Stderr)
}

// Gone asks server whether block id is gone: sure only on rex's own answer,
// that the block exists or that it does not.
func Gone(server, id string) (gone, sure bool, err error) {
	_, err = Output(server, "session", "inspect", id, "--json")
	if err == nil || NotFound(err) {
		return err != nil, true, nil
	}
	return false, false, err
}

// Event is one event of `rex events --json` that Repowire acts on: a
// block_closed (BlockID), a window_label_changed (WindowID, Label) or a
// session_label_changed (Label), each in SessionID.
type Event struct {
	Type, SessionID, BlockID, WindowID, Label string
}

// Event types ParseEvent reads.
const (
	BlockClosedEvent  = "block_closed"
	WindowLabelEvent  = "window_label_changed"
	SessionLabelEvent = "session_label_changed"
)

// ParseEvent reads one line of `rex events --json`; ok is false for an event
// Repowire does not act on, or one missing what names its target.
func ParseEvent(line []byte) (ev Event, ok bool) {
	var raw struct {
		Type    string `json:"type"`
		Payload struct {
			SessionID string `json:"session_id"`
			Event     struct {
				Type    string `json:"type"`
				Payload struct {
					BlockID  string `json:"block_id"`
					WindowID string `json:"window_id"`
					Label    string `json:"label"`
				} `json:"payload"`
			} `json:"event"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &raw) != nil || raw.Type != "session_event" || raw.Payload.SessionID == "" {
		return Event{}, false
	}
	p := raw.Payload.Event.Payload
	ev = Event{Type: raw.Payload.Event.Type, SessionID: raw.Payload.SessionID, BlockID: p.BlockID, WindowID: p.WindowID, Label: p.Label}
	switch ev.Type {
	case BlockClosedEvent:
		return ev, ev.BlockID != ""
	case WindowLabelEvent:
		return ev, ev.WindowID != ""
	case SessionLabelEvent:
		return ev, true
	}
	return Event{}, false
}

// Window is one tab of a session: its id, label and blocks.
type Window struct {
	ID, Label string
	Blocks    []string
}

// SessionWindows reads session id on server: its label and its tabs.
func SessionWindows(server, id string) (string, []Window, error) {
	out, err := Output(server, "session", "inspect", id, "--json")
	if err != nil {
		return "", nil, err
	}
	var s sessionView
	if err := json.Unmarshal(out, &s); err != nil {
		return "", nil, err
	}
	var windows []Window
	for _, w := range s.Windows {
		win := Window{ID: w.WindowID, Label: w.Label}
		for _, layer := range w.Layers {
			for _, b := range layer.Blocks {
				win.Blocks = append(win.Blocks, b.BlockID)
			}
		}
		windows = append(windows, win)
	}
	return s.Label, windows, nil
}

// Block is what rex reports, live, about one block.
type Block struct {
	ID           string
	SessionID    string
	SessionLabel string
	WindowID     string
	WindowLabel  string
	// RootPID is the terminal's child: the process rex started in the block.
	RootPID int
	// Command and Cwd are the foreground process's name and directory.
	Command, Cwd string
	// Exited is true once the block's program has ended (a block kept open).
	Exited bool
}

// Inspect reads block id on server. found is false only when rex answered
// that the block does not exist; err is set when rex could not tell.
func Inspect(server, id string) (b Block, found bool, err error) {
	view, err := Output(server, "session", "inspect", id, "--json")
	if err != nil {
		return Block{}, !NotFound(err), err
	}
	// A block call looks in the caller's own session unless -s names one; a
	// block id names the session that holds it.
	proc, err := Output(server, "block", "call", "-s", id, "-b", id, "process", "{}")
	if err != nil {
		return Block{}, !NotFound(err), err
	}
	// Output rex gave but Repowire cannot read says nothing about whether
	// the block exists: inconclusive (found, with the error), never gone.
	b, err = parseBlock(id, view, proc)
	return b, true, err
}

// ListBlocks reads every terminal block on server, each as Inspect would: one
// listing, one inspect per session and one process read per block, all within
// ctx. A session or block closed in between is left out; one rex did not
// answer for is an error, so a caller may read absence from the list.
func ListBlocks(ctx context.Context, server string) ([]Block, error) {
	out, err := output(ctx, server, "ls", "--json")
	if err != nil {
		return nil, err
	}
	var list struct {
		Sessions *[]struct {
			SessionID string `json:"session_id"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("unreadable rex listing: %w", err)
	}
	if list.Sessions == nil {
		return nil, fmt.Errorf("rex listed no sessions array: %q", out)
	}
	var blocks []Block
	for _, session := range *list.Sessions {
		view, err := output(ctx, server, "session", "inspect", session.SessionID, "--json")
		if NotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var s sessionView
		if err := json.Unmarshal(view, &s); err != nil {
			return nil, fmt.Errorf("unreadable rex session view: %w", err)
		}
		for _, w := range s.Windows {
			for _, layer := range w.Layers {
				for _, blk := range layer.Blocks {
					proc, err := output(ctx, server, "block", "call", "-s", blk.BlockID, "-b", blk.BlockID, "process", "{}")
					if NotFound(err) || runsNothing(err) {
						continue
					}
					if err != nil {
						return nil, err
					}
					b, err := parseBlock(blk.BlockID, view, proc)
					if err != nil {
						return nil, err
					}
					blocks = append(blocks, b)
				}
			}
		}
	}
	return blocks, nil
}

// BlockOf names the block a rex place stands for: a block itself, or a
// window's focused block (rex takes no window id as a target, so the window
// is found by listing sessions). An id that is no rex place is an error.
func BlockOf(server, id string) (string, error) {
	if strings.HasPrefix(id, "block:") {
		return id, nil
	}
	if !strings.HasPrefix(id, "window:") {
		return "", fmt.Errorf("%q is no rex place", id)
	}
	out, err := Output(server, "ls", "--json")
	if err != nil {
		return "", err
	}
	var list struct {
		Sessions *[]struct {
			SessionID string `json:"session_id"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return "", err
	}
	if list.Sessions == nil {
		return "", fmt.Errorf("rex listed no sessions array: %q", out)
	}
	var unread error
	for _, session := range *list.Sessions {
		view, err := Output(server, "session", "inspect", session.SessionID, "--json")
		if err != nil {
			unread = err
			continue
		}
		block, err := focusedBlock(view, id)
		if err != nil {
			unread = err
			continue
		}
		if block != "" {
			return block, nil
		}
	}
	if unread != nil {
		// A session went unread: the window may be in it.
		return "", fmt.Errorf("rex window %s: not in the sessions read: %w", id, unread)
	}
	return "", fmt.Errorf("rex window %s: %w", id, ErrPlaceNotFound)
}

// ErrPlaceNotFound is BlockOf's answer when rex listed every session and
// none has the window: the window is gone, not unread.
var ErrPlaceNotFound = errors.New("not found")

// focusedBlock is window's focused block in a session view, or "" when the
// view has no such window. A view that does not decode, or names the window
// with no block, is an error: the window is not known to be absent.
func focusedBlock(view []byte, window string) (string, error) {
	var s struct {
		Windows *[]struct {
			WindowID       string `json:"window_id"`
			FocusedBlockID string `json:"focused_block_id"`
		} `json:"windows"`
	}
	if err := json.Unmarshal(view, &s); err != nil {
		return "", fmt.Errorf("unreadable rex session view: %w", err)
	}
	if s.Windows == nil {
		return "", fmt.Errorf("rex session view lists no windows array: %q", view)
	}
	for _, w := range *s.Windows {
		if w.WindowID == "" {
			return "", errors.New("rex session view lists a window with no id")
		}
		if w.WindowID == window {
			if w.FocusedBlockID == "" {
				return "", fmt.Errorf("rex window %s names no focused block", window)
			}
			return w.FocusedBlockID, nil
		}
	}
	return "", nil
}

type sessionView struct {
	SessionID string `json:"session_id"`
	Label     string `json:"label"`
	Windows   []struct {
		WindowID       string `json:"window_id"`
		Label          string `json:"label"`
		FocusedBlockID string `json:"focused_block_id"`
		Layers         []struct {
			Blocks []struct {
				BlockID string `json:"block_id"`
			} `json:"blocks"`
		} `json:"layers"`
	} `json:"windows"`
}

type processView struct {
	LastExit *struct{} `json:"last_exit"`
	Child    *struct {
		PID int `json:"pid"`
	} `json:"child"`
	Foreground *struct {
		Name string `json:"name"`
		Cwd  string `json:"cwd"`
	} `json:"foreground"`
}

// parseBlock reads `rex session inspect <block>` and `rex block call
// process` for block id.
func parseBlock(id string, view, proc []byte) (Block, error) {
	var s sessionView
	if err := json.Unmarshal(view, &s); err != nil {
		return Block{}, err
	}
	var p processView
	if err := json.Unmarshal(proc, &p); err != nil {
		return Block{}, err
	}
	b := Block{ID: id, SessionID: s.SessionID, SessionLabel: s.Label, Exited: p.LastExit != nil}
	for _, w := range s.Windows {
		for _, layer := range w.Layers {
			for _, blk := range layer.Blocks {
				if blk.BlockID == id {
					b.WindowID, b.WindowLabel = w.WindowID, w.Label
				}
			}
		}
	}
	if p.Child != nil {
		b.RootPID = p.Child.PID
	}
	if p.Foreground != nil {
		b.Command, b.Cwd = p.Foreground.Name, p.Foreground.Cwd
	}
	return b, nil
}

// Started is when server's running instance started, in unix seconds: rex
// restores a session's blocks under their old ids after a restart, but not
// the programs that ran in them, so it is the epoch a record of a block's
// process must postdate.
func Started(server string) (float64, error) {
	out, err := Output(server, "whoami", "--json")
	if err != nil {
		return 0, err
	}
	return startedAt(out)
}

func startedAt(whoami []byte) (float64, error) {
	var who struct {
		StartedAt time.Time `json:"started_at"`
	}
	if err := json.Unmarshal(whoami, &who); err != nil {
		return 0, err
	}
	if who.StartedAt.IsZero() {
		return 0, errors.New("rex whoami names no started_at")
	}
	return float64(who.StartedAt.UnixNano()) / 1e9, nil
}
