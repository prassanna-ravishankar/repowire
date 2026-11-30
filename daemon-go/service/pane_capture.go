package service

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Pane view limits (#665): a capture larger than this is refused rather than
// buffered.
const (
	PaneMaxCols  = 500
	PaneMaxRows  = 200
	PaneMaxBytes = 256 << 10
)

// PaneCapture is the visible screen of a tmux pane: exactly Rows lines of at
// most Cols cells, SGR colour kept and every other control removed.
type PaneCapture struct {
	PaneID     string    `json:"pane_id"`
	Cols       int       `json:"cols"`
	Rows       int       `json:"rows"`
	CapturedAt time.Time `json:"captured_at"`
	Text       string    `json:"text"`
	panePID    string
}

// PanePID is the pane's root process at capture time; a different one means
// the pane now runs something else.
func (c PaneCapture) PanePID() string { return c.panePID }

// ErrPaneTooLarge is a pane or capture over the view limits.
var ErrPaneTooLarge = errors.New("pane is larger than the view carries")

// ErrPaneChanged is a pane whose root process changed during the capture:
// the screen may belong to what runs there now, so it is not returned.
var ErrPaneChanged = errors.New("pane changed during capture")

// beforePaneScreen runs between reading a pane's size and root process and
// reading its screen; tests use it to change the pane in between.
var beforePaneScreen = func() {}

func panePID(paneID string) (string, error) {
	cmd, cancel := TmuxCommand("display-message", "-p", "-t", paneID, "#{pane_pid}")
	defer cancel()
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("tmux display-message: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// CapturePane reads paneID's visible screen. Rows and columns stay physical
// (no -J); the alternate screen is captured as shown. The pane's root process
// is read before and after the screen; if it changed, the capture fails with
// ErrPaneChanged, so a screen is only ever reported with the root process
// that drew it.
func CapturePane(paneID string) (PaneCapture, error) {
	cmd, cancel := TmuxCommand("display-message", "-p", "-t", paneID, "#{pane_width} #{pane_height} #{pane_pid}")
	out, err := cmd.Output()
	cancel()
	if err != nil {
		return PaneCapture{}, fmt.Errorf("tmux display-message: %w", err)
	}
	fields := strings.Fields(string(out))
	if len(fields) != 3 {
		return PaneCapture{}, fmt.Errorf("tmux display-message: unexpected %q", strings.TrimSpace(string(out)))
	}
	cols, err1 := strconv.Atoi(fields[0])
	rows, err2 := strconv.Atoi(fields[1])
	if err1 != nil || err2 != nil || cols <= 0 || rows <= 0 {
		return PaneCapture{}, fmt.Errorf("tmux display-message: bad size %q", strings.TrimSpace(string(out)))
	}
	if cols > PaneMaxCols || rows > PaneMaxRows {
		return PaneCapture{}, fmt.Errorf("%w: %dx%d", ErrPaneTooLarge, cols, rows)
	}

	beforePaneScreen()
	cmd, cancel = TmuxCommand("capture-pane", "-p", "-e", "-t", paneID)
	defer cancel()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return PaneCapture{}, err
	}
	if err := cmd.Start(); err != nil {
		return PaneCapture{}, fmt.Errorf("tmux capture-pane: %w", err)
	}
	raw, readErr := io.ReadAll(io.LimitReader(stdout, PaneMaxBytes+1))
	if len(raw) > PaneMaxBytes {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return PaneCapture{}, fmt.Errorf("%w: over %d bytes", ErrPaneTooLarge, PaneMaxBytes)
	}
	if err := cmd.Wait(); err != nil || readErr != nil {
		return PaneCapture{}, fmt.Errorf("tmux capture-pane: %w", errors.Join(err, readErr))
	}
	if after, err := panePID(paneID); err != nil || after != fields[2] {
		return PaneCapture{}, fmt.Errorf("%w: root process %s, then %s", ErrPaneChanged, fields[2], after)
	}
	return PaneCapture{
		PaneID: paneID, Cols: cols, Rows: rows, CapturedAt: time.Now().UTC(),
		Text: paneScreen(raw, rows), panePID: fields[2],
	}, nil
}

// SGR is the only escape a pane view keeps: CSI ... m.
var paneEscapeRE = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[ -/]*[0-~])`)

// paneScreen keeps SGR sequences, removes every other escape and control
// character (keeping newlines), and returns exactly rows lines.
func paneScreen(raw []byte, rows int) string {
	text := paneEscapeRE.ReplaceAllStringFunc(string(raw), func(seq string) string {
		if strings.HasPrefix(seq, "\x1b[") && strings.HasSuffix(seq, "m") {
			return seq
		}
		return ""
	})
	var b strings.Builder
	for _, r := range text {
		if r == '\n' || r == '\x1b' || (r >= 0x20 && r != 0x7f && !(r >= 0x80 && r < 0xa0)) {
			b.WriteRune(r)
		}
	}
	// A stray ESC (not part of a kept SGR) cannot start anything any more.
	clean := strings.TrimSuffix(b.String(), "\n")
	lines := strings.Split(clean, "\n")
	for i, line := range lines {
		lines[i] = strayEscapes(line)
	}
	if len(lines) > rows {
		lines = lines[:rows]
	}
	for len(lines) < rows {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}

// strayEscapes drops an ESC that does not open a CSI ... m sequence.
func strayEscapes(line string) string {
	if !strings.Contains(line, "\x1b") {
		return line
	}
	var out bytes.Buffer
	for i := 0; i < len(line); i++ {
		if line[i] != 0x1b {
			out.WriteByte(line[i])
			continue
		}
		if m := sgrAt(line[i:]); m > 0 {
			out.WriteString(line[i : i+m])
			i += m - 1
		}
	}
	return out.String()
}

var sgrRE = regexp.MustCompile(`^\x1b\[[0-9;:]*m`)

func sgrAt(s string) int { return len(sgrRE.FindString(s)) }
