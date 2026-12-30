package codexbridge

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/repowire/repowire/daemon-go/internal/boundedcmd"
	"github.com/repowire/repowire/daemon-go/proto"
	"github.com/repowire/repowire/daemon-go/rexcmd"
)

// placement.go finds the circle of a thread nobody placed: one with no spawn
// hint and no REPOWIRE_CODEX_CIRCLE. An App Server thread names no pane, so
// the containers are asked where codex runs in the thread's directory. That
// says which circle the thread is in only when every match names the same one,
// and never which pane is the thread's (hintedPlace).

// errAmbiguous is a scan whose matches name different circles.
var errAmbiguous = errors.New("codex runs in this directory in more than one circle")

// rexScanBudget bounds the whole rex scan, up to boundedcmd.WaitDelay more
// when a stray process holds rex's output. A server that answers takes tens of
// milliseconds per block.
var rexScanBudget = 2 * time.Second

// placeByScan sets the thread's circle from the containers, before its first
// registration. It runs on the thread's own goroutine: the App Server's read
// loop never waits for rex. Anything but one certain circle leaves the
// fallback, under which the daemon keeps a known thread's stored circle.
//
// A circle only rex names is a fallback too, better than default but not than
// one the thread was given: the codex the scan found may be another thread's.
// It places a new thread, and lifts a known one out of default (liftFromDefault).
func (p *threadPeer) placeByScan(ctx context.Context, tmux tmuxPlacement) {
	circle, err := scannedCircle(ctx, p.cwd, p.bridge.boundary, tmux)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		log.Printf("codex bridge: circle of thread %s not taken from its container: %v", p.id, err)
		return
	}
	if circle == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.circle = circle
	if tmux.circle != "" {
		p.circleSrc = placementSource(p.bridge.boundary)
	} else {
		p.rexCircle = circle
	}
}

// liftFromDefault registers the thread again, in the circle rex named, when
// the daemon answered its registration with default: the circle it had stored
// for a thread it knew. It does so once; from then on the stored circle, which
// may change, is the thread's. The caller holds pubMu.
func (p *threadPeer) liftFromDefault(ctx context.Context) error {
	p.mu.Lock()
	rex := p.rexCircle
	if rex == "" || rex == defaultCircle || p.circle != defaultCircle {
		p.rexCircle = ""
		p.mu.Unlock()
		return nil
	}
	p.circle, p.circleSrc = rex, placementSource(p.bridge.boundary)
	p.mu.Unlock()
	err := p.registerLocked(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.circleSrc = "fallback"
	if err != nil {
		p.circle = defaultCircle // the next attempt starts over
		return err
	}
	p.rexCircle = ""
	return nil
}

// scannedCircle is the one circle codex runs in for cwd across tmux and rex,
// "" when it runs in neither. A container that did not answer may hold
// another match, so it is an error, as two circles are.
func scannedCircle(ctx context.Context, cwd string, boundary proto.CircleBoundary, tmux tmuxPlacement) (string, error) {
	if tmux.err != nil {
		return "", tmux.err
	}
	rex, err := rexCircle(ctx, cwd, boundary)
	if err != nil {
		return "", err
	}
	if tmux.circle != "" && rex != "" && tmux.circle != rex {
		return "", errAmbiguous
	}
	return firstNonempty(tmux.circle, rex), nil
}

// rexCircle is the one circle whose rex blocks run codex in cwd, "" when none
// does or there is no rex.
func rexCircle(ctx context.Context, cwd string, boundary proto.CircleBoundary) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, rexScanBudget)
	defer cancel()
	blocks, err := rexcmd.ListBlocks(ctx, "")
	if rexcmd.NoServer(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("rex scan: %w", err)
	}
	if len(blocks) == 0 {
		return "", nil
	}
	processes, err := boundedcmd.Output(boundedcmd.Command(ctx, "ps", "-axo", "pid=,ppid=,command="))
	if err != nil {
		return "", fmt.Errorf("rex scan: ps: %w", err)
	}
	circle := ""
	for _, b := range blocks {
		if b.Exited || !sameDir(b.Cwd, cwd) || !blockRunsCodex(b.Command, b.RootPID, string(processes)) {
			continue
		}
		found := proto.RexCircle(boundary, b.SessionLabel, b.WindowID)
		if found == "" {
			return "", fmt.Errorf("rex scan: block %s names no circle", b.ID)
		}
		if circle != "" && circle != found {
			return "", errAmbiguous
		}
		circle = found
	}
	return circle, nil
}

// blockRunsCodex reports whether a rex block runs codex: as its foreground
// program (a native codex started by name shows no path in ps), or anywhere
// under its root process, as a tmux pane is judged.
func blockRunsCodex(foreground string, root int, processes string) bool {
	return root > 0 && (foreground == "codex" || processTreeHasCodex(processes, root))
}

// placementSource is the circle_source of a circle read from a container,
// whichever it is: the wire knows only tmux's name (hooks.placementCircle).
func placementSource(boundary proto.CircleBoundary) string {
	if boundary == proto.CircleBoundaryWindow {
		return "tmux_window"
	}
	return "tmux"
}
