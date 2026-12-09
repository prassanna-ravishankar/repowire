package proto

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPaneMatches(t *testing.T) {
	for _, c := range []struct {
		name          string
		held, want    Pane
		match, legacy bool
	}{
		{"same server", Pane{"/s/a", "%3"}, Pane{"/s/a", "%3"}, true, false},
		{"other server, same id", Pane{"/s/a", "%3"}, Pane{"/s/b", "%3"}, false, false},
		{"other id", Pane{"/s/a", "%3"}, Pane{"/s/a", "%4"}, false, false},
		{"peer socket unknown", Pane{"", "%3"}, Pane{"/s/b", "%3"}, true, true},
		{"lookup socket unknown", Pane{"/s/a", "%3"}, Pane{"", "%3"}, true, true},
		{"both unknown", Pane{"", "%3"}, Pane{"", "%3"}, true, true},
		{"no pane held", Pane{"", ""}, Pane{"", ""}, false, false},
	} {
		match, legacy := c.held.Matches(c.want)
		if match != c.match || legacy != c.legacy {
			t.Errorf("%s: Matches = (%v, %v), want (%v, %v)", c.name, match, legacy, c.match, c.legacy)
		}
	}
}

// On macOS /tmp is a symlink to /private/tmp, so $TMUX and #{socket_path} can
// name one server two ways; canonical, they are one string.
func TestCanonicalSocketResolvesSymlinks(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "sock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	want := CanonicalSocket(filepath.Join(real, "sock"))
	for _, spelling := range []string{
		filepath.Join(link, "sock"),
		link + "/./sock",
		link + "//sock",
	} {
		if got := CanonicalSocket(spelling); got != want {
			t.Errorf("CanonicalSocket(%q) = %q, want %q", spelling, got, want)
		}
	}
	// A socket whose server is gone still resolves through its directory.
	if got, wantGone := CanonicalSocket(filepath.Join(link, "gone")), filepath.Join(filepath.Dir(want), "gone"); got != wantGone {
		t.Errorf("gone socket = %q, want %q", got, wantGone)
	}
	// ...and so does one whose directory is not made yet.
	if got, wantNew := CanonicalSocket(filepath.Join(link, "tmux-1", "default")), filepath.Join(filepath.Dir(want), "tmux-1", "default"); got != wantNew {
		t.Errorf("socket in a missing dir = %q, want %q", got, wantNew)
	}
	if got := CanonicalSocket("/no/such/dir/../sock"); got != "/no/such/sock" {
		t.Errorf("unresolvable = %q, want cleaned", got)
	}
	if CanonicalSocket("  ") != "" {
		t.Error("blank socket should stay unknown")
	}
}

func TestSocketFromTMUX(t *testing.T) {
	if got := SocketFromTMUX("/no/such/sock,123,0"); got != "/no/such/sock" {
		t.Errorf("SocketFromTMUX = %q", got)
	}
	if SocketFromTMUX("") != "" {
		t.Error("outside tmux the socket is unknown")
	}
	t.Setenv("TMUX", "/no/such/sock,1,0")
	if got := PaneLookupPath("%3"); got != "/peers/by-pane/%253?tmux_socket=%2Fno%2Fsuch%2Fsock" {
		t.Errorf("PaneLookupPath = %q", got)
	}
	t.Setenv("TMUX", "")
	if got := PaneLookupPath("%3"); got != "/peers/by-pane/%253" {
		t.Errorf("PaneLookupPath outside tmux = %q", got)
	}
}
