package proto

import (
	"os"
	"path/filepath"
	"strings"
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

func TestPaneSameIsStrict(t *testing.T) {
	for _, c := range []struct {
		name string
		a, b Pane
		same bool
	}{
		{"same server", Pane{"/s/a", "%3"}, Pane{"/s/a", "%3"}, true},
		{"other server", Pane{"/s/a", "%3"}, Pane{"/s/b", "%3"}, false},
		{"other id", Pane{"/s/a", "%3"}, Pane{"/s/a", "%4"}, false},
		{"one socket unknown", Pane{"", "%3"}, Pane{"/s/b", "%3"}, false},
		{"both unknown", Pane{"", "%3"}, Pane{"", "%3"}, false},
		{"no id", Pane{"/s/a", ""}, Pane{"/s/a", ""}, false},
	} {
		if got := c.a.Same(c.b); got != c.same {
			t.Errorf("%s: Same = %v, want %v", c.name, got, c.same)
		}
	}
}

// Two servers' %0 never share a token, one server spelt two ways (/tmp and
// /private/tmp on macOS) always does, and a pane without a known server or a
// %N id has none (#1399).
func TestPaneTokenNamesTheServer(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	a, b := filepath.Join(real, "a"), filepath.Join(real, "b")
	if PaneToken(Pane{a, "%0"}) == PaneToken(Pane{b, "%0"}) {
		t.Error("two servers' %0 share a token")
	}
	if got, want := PaneToken(Pane{filepath.Join(link, "a"), "%0"}), PaneToken(Pane{a, "%0"}); got != want || got == "" {
		t.Errorf("one server spelt two ways: %q vs %q", got, want)
	}
	if PaneToken(Pane{a, "%0"}) == PaneToken(Pane{a, "%1"}) {
		t.Error("two panes of one server share a token")
	}
	for _, p := range []Pane{{"", "%0"}, {a, ""}, {a, "0"}, {a, "%"}, {a, "%0/../x"}, {a, "%a"}} {
		if tok := PaneToken(p); tok != "" {
			t.Errorf("PaneToken(%+v) = %q, want none", p, tok)
		}
	}
}

// A rex block keeps hook state by its uuid on its server's address, which is
// a URL CanonicalSocket leaves alone; anything else after "block:" has none.
func TestPaneTokenNamesARexBlock(t *testing.T) {
	const server = "unix:///home/dev/rex/server.sock"
	if got := CanonicalSocket(server); got != server {
		t.Fatalf("CanonicalSocket(%q) = %q, want it unchanged", server, got)
	}
	a := Pane{server, "block:01a27fb9-8a0b-7afc-9340-08e7336abbac"}
	b := Pane{server, "block:01a27fc0-e6e9-7e77-84f8-baf601277ecb"}
	if !IsRexBlock(a.ID) || IsRexBlock("%3") {
		t.Fatal("IsRexBlock misreads a place id")
	}
	if ta, tb := PaneToken(a), PaneToken(b); ta == "" || ta == tb || !strings.HasSuffix(ta, "-01a27fb9-8a0b-7afc-9340-08e7336abbac") {
		t.Errorf("block tokens %q, %q", ta, tb)
	}
	for _, id := range []string{"block:", "block:../x", "block:a/b"} {
		if tok := PaneToken(Pane{server, id}); tok != "" {
			t.Errorf("PaneToken(%q) = %q, want none", id, tok)
		}
	}
}

func TestRexWindowNamesItsCircle(t *testing.T) {
	const w = "window:01a27fb9-8a2d-7ed8-9da4-aa8b12a6e85c"
	circle := TmuxCircle(CircleBoundaryWindow, "", w)
	if circle != "window-01a27fb9-8a2d-7ed8-9da4-aa8b12a6e85c" {
		t.Fatalf("circle = %q", circle)
	}
	if RexWindowOfCircle(circle) != w || !IsRexPlace(w) || IsRexPlace("@3") {
		t.Fatal("a rex window circle does not round-trip to its window")
	}
	if SharedCircle(circle) {
		t.Fatal("a rex window circle is shared off the machine")
	}
	if TmuxCircle(CircleBoundaryWindow, "", "window:nope") != "" || RexWindowOfCircle("window-12") != "" {
		t.Fatal("a malformed window id named a circle")
	}
}

func TestPaneLookupPathNamesTheServerByPlug(t *testing.T) {
	t.Setenv("TMUX", "/tmp/tmux-1/default,1,0")
	t.Setenv("REX_SERVER", "unix:///tmp/rex.sock")
	if got := PaneLookupPath("block:01a27fb9-8a0b-7afc-9340-08e7336abbac"); !strings.Contains(got, "tmux_socket=unix%3A%2F%2F%2Ftmp%2Frex.sock") {
		t.Fatalf("rex block lookup = %q", got)
	}
	if got := PaneLookupPath("%3"); strings.Contains(got, "rex.sock") {
		t.Fatalf("tmux pane lookup named the rex server: %q", got)
	}
}

// A rex session label becomes a valid circle id the same way everywhere:
// valid labels unchanged, other runs one "-", trimmed and cut to 64 (#1493).
func TestRexSessionCircle(t *testing.T) {
	long := strings.Repeat("a", 63) + " b"
	for label, want := range map[string]string{
		"mesh":        "mesh",
		"Client Work": "Client-Work",
		"  a / b  ":   "a-b",
		"proj.v2_x-y": "proj.v2_x-y",
		"café":        "caf",
		"日本":          "rex-cf2abf0c",
		"":            "",
		"-lead-":      "-lead-", " lead ": "lead",
		long:            strings.Repeat("a", 63),
		"x" + long[:63]: "x" + strings.Repeat("a", 63),
	} {
		if got := RexSessionCircle(label); got != want {
			t.Errorf("RexSessionCircle(%q) = %q, want %q", label, got, want)
		}
	}
}
