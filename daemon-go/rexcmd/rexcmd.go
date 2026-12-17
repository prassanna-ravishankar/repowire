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
	"os/exec"
	"strings"
	"time"
)

// Timeout bounds one rex call.
const Timeout = 5 * time.Second

// Command is rex run against server ("" lets rex find the local one),
// bounded by Timeout. It never starts a missing server: a probe must not
// conjure the place it is asking about.
func Command(server string, args ...string) (*exec.Cmd, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	full := []string{"--autostart=false"}
	if server != "" {
		full = append(full, "-S", server)
	}
	return exec.CommandContext(ctx, "rex", append(full, args...)...), cancel
}

// Output runs Command and returns stdout, with rex's stderr in the error.
func Output(server string, args ...string) ([]byte, error) {
	cmd, cancel := Command(server, args...)
	defer cancel()
	out, err := cmd.Output()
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

// NotFound reports that rex, reached, said the target does not exist. Any
// other failure (no server, a timeout) says nothing about the block.
func NotFound(err error) bool {
	var rexErr *Error
	return errors.As(err, &rexErr) && strings.Contains(rexErr.Stderr, "not found")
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

// BlockClosed reads one line of `rex events --json`: the block and session
// of a block_closed event, ok false for any other event.
func BlockClosed(line []byte) (block, session string, ok bool) {
	var ev struct {
		Type    string `json:"type"`
		Payload struct {
			SessionID string `json:"session_id"`
			Event     struct {
				Type    string `json:"type"`
				Payload struct {
					BlockID string `json:"block_id"`
				} `json:"payload"`
			} `json:"event"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &ev) != nil || ev.Type != "session_event" || ev.Payload.Event.Type != "block_closed" || ev.Payload.Event.Payload.BlockID == "" {
		return "", "", false
	}
	return ev.Payload.Event.Payload.BlockID, ev.Payload.SessionID, true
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
	b, err = parseBlock(id, view, proc)
	return b, err == nil, err
}

// ListBlocks reads every block on server, each as Inspect would: one
// listing, one inspect per session and one process read per block. Blocks
// rex stops answering for in between are left out.
func ListBlocks(server string) ([]Block, error) {
	out, err := Output(server, "ls", "--json")
	if err != nil {
		return nil, err
	}
	var list struct {
		Sessions []struct {
			SessionID string `json:"session_id"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, err
	}
	var blocks []Block
	for _, session := range list.Sessions {
		view, err := Output(server, "session", "inspect", session.SessionID, "--json")
		if err != nil {
			continue
		}
		var s sessionView
		if json.Unmarshal(view, &s) != nil {
			continue
		}
		for _, w := range s.Windows {
			for _, layer := range w.Layers {
				for _, blk := range layer.Blocks {
					proc, err := Output(server, "block", "call", "-s", blk.BlockID, "-b", blk.BlockID, "process", "{}")
					if err != nil {
						continue
					}
					if b, err := parseBlock(blk.BlockID, view, proc); err == nil {
						blocks = append(blocks, b)
					}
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
		Sessions []struct {
			SessionID string `json:"session_id"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return "", err
	}
	for _, session := range list.Sessions {
		view, err := Output(server, "session", "inspect", session.SessionID, "--json")
		if err != nil {
			continue
		}
		if block := focusedBlock(view, id); block != "" {
			return block, nil
		}
	}
	return "", fmt.Errorf("rex window %s: not found", id)
}

// focusedBlock is window's focused block in a session view, or "".
func focusedBlock(view []byte, window string) string {
	var s sessionView
	if json.Unmarshal(view, &s) != nil {
		return ""
	}
	for _, w := range s.Windows {
		if w.WindowID == window {
			return w.FocusedBlockID
		}
	}
	return ""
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
