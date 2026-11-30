package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/internal/tmuxtest"
)

func TestPaneScreenKeepsOnlySGR(t *testing.T) {
	raw := "\x1b[1;31mred\x1b[0m plain\x1b[2J\x1b[10;5H moved\x1b]0;title\x07 osc\x07bell\ttab\x1bcreset\x1b[?25l\n" +
		"\x1b[38;5;196mcolour\x1b[m\u009bc1 \x1b(Bcharset\n"
	got := paneScreen([]byte(raw), 4)
	// tmux writes UTF-8, so a C1 control arrives as a rune (U+009B) and is
	// dropped like C0; ESC c (reset) and ESC ( B (charset) go whole.
	want := "\x1b[1;31mred\x1b[0m plain moved oscbelltabreset\n\x1b[38;5;196mcolour\x1b[mc1 charset\n\n"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if lines := strings.Split(got, "\n"); len(lines) != 4 {
		t.Fatalf("%d lines, want exactly the 4 rows", len(lines))
	}
	if got := paneScreen([]byte("a\nb\nc\nd\n"), 2); got != "a\nb" {
		t.Fatalf("extra rows not dropped: %q", got)
	}
}

// TestCapturePaneReadsTheVisibleScreen: a real (sandboxed) tmux pane is
// captured at its physical size, with its colour kept.
func TestCapturePaneReadsTheVisibleScreen(t *testing.T) {
	srv := tmuxtest.New(t)
	if _, err := srv.Run("new-session", "-d", "-s", "view", "-x", "60", "-y", "12", `printf '\033[32mgreen\033[0m and plain\n'; sleep 60`); err != nil {
		t.Fatal(err)
	}
	pane, err := srv.Run("display-message", "-p", "-t", "view", "#{pane_id}")
	if err != nil {
		t.Fatal(err)
	}
	var capture PaneCapture
	deadline := time.Now().Add(5 * time.Second)
	for {
		capture, err = CapturePane(pane)
		if err == nil && strings.Contains(capture.Text, "plain") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("capture: %+v, %v", capture, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if capture.PaneID != pane || capture.Cols != 60 || capture.Rows != 12 || capture.PanePID() == "" {
		t.Fatalf("capture = %+v", capture)
	}
	if lines := strings.Split(capture.Text, "\n"); len(lines) != 12 {
		t.Fatalf("%d lines, want 12", len(lines))
	}
	if !strings.Contains(capture.Text, "\x1b[32mgreen") {
		t.Fatalf("colour lost: %q", strings.SplitN(capture.Text, "\n", 2)[0])
	}
	if _, err := CapturePane("%9999"); err == nil {
		t.Fatal("a missing pane captured")
	}
}

func TestCapturePaneRefusesAnOversizedPane(t *testing.T) {
	srv := tmuxtest.New(t)
	if _, err := srv.Run("new-session", "-d", "-s", "huge", "-x", "600", "-y", "20", "sleep 60"); err != nil {
		t.Fatal(err)
	}
	pane, _ := srv.Run("display-message", "-p", "-t", "huge", "#{pane_id}")
	if _, err := CapturePane(pane); !errors.Is(err, ErrPaneTooLarge) {
		t.Fatalf("a 600-column pane: %v", err)
	}
}

// TestCapturePaneRefusesAScreenFromANewOccupant (#665): a pane respawned
// between reading its root process and reading its screen is not reported,
// since the screen may belong to what runs there now.
func TestCapturePaneRefusesAScreenFromANewOccupant(t *testing.T) {
	srv := tmuxtest.New(t)
	if _, err := srv.Run("new-session", "-d", "-s", "swap", "-x", "40", "-y", "5", "printf 'owner\\n'; sleep 60"); err != nil {
		t.Fatal(err)
	}
	pane, _ := srv.Run("display-message", "-p", "-t", "swap", "#{pane_id}")
	saved := beforePaneScreen
	t.Cleanup(func() { beforePaneScreen = saved })
	beforePaneScreen = func() {
		beforePaneScreen = saved
		if _, err := srv.Run("respawn-pane", "-k", "-t", pane, "printf 'intruder\\n'; sleep 60"); err != nil {
			t.Error(err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if capture, err := CapturePane(pane); !errors.Is(err, ErrPaneChanged) {
		t.Fatalf("a respawn mid-capture: %q, %v", capture.Text, err)
	}
}
