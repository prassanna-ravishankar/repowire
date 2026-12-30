package service

import (
	"github.com/repowire/repowire/daemon-go/proto"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/repowire/repowire/daemon-go/internal/tmuxtest"
)

// noUTF8Locale runs the rest of the test as a daemon with no UTF-8 locale
// does, such as one under a systemd user unit that sets none (#1402): loc ""
// unsets LC_ALL, LC_CTYPE and LANG, anything else is LC_ALL. It unsets TMUX
// too, as such a daemon has none: tmux takes even an empty TMUX as a sign of
// UTF-8 output, which would hide the bug. tmuxtest's shim still names the
// sandbox's socket in every call.
func noUTF8Locale(t *testing.T, loc string) {
	t.Helper()
	for _, name := range []string{"LC_ALL", "LC_CTYPE", "LANG", "TMUX"} {
		t.Setenv(name, "") // restored at cleanup
		os.Unsetenv(name)
	}
	if loc != "" {
		t.Setenv("LC_ALL", loc)
	}
}

// Without -u, tmux under these locales prints the probe's tab separators and
// a path's non-ASCII bytes as "_", so the probe read every pane as gone and
// a pane-backed registration got pane_not_live (#1402).
func TestThePaneProbeParsesUnderANonUTF8Locale(t *testing.T) {
	for _, loc := range []string{"", "C", "POSIX"} {
		t.Run("LC_ALL="+loc, func(t *testing.T) {
			srv := tmuxtest.New(t)
			dir := filepath.Join(t.TempDir(), "äpath")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			noUTF8Locale(t, loc)
			srv.Start("-s", "work", "-n", "agents", "-c", dir, "sleep 60")
			pane, err := srv.Run("display-message", "-p", "-t", "work:agents", "#{pane_id}")
			if err != nil {
				t.Fatal(err)
			}
			want, _ := filepath.EvalSymlinks(dir)
			var got *PlaceEvidence
			deadline := time.Now().Add(5 * time.Second)
			for {
				// pane_current_path can lag the pane's start (Linux CI).
				got, _ = tmuxContainer{}.Probe(proto.Pane{Socket: srv.Socket, ID: pane})
				if got != nil {
					if p, _ := filepath.EvalSymlinks(got.CurrentPath); p == want {
						break
					}
				}
				if time.Now().After(deadline) {
					t.Fatalf("probe under LC_ALL=%q = %+v, want work:agents at %s", loc, got, want)
				}
				time.Sleep(50 * time.Millisecond)
			}
			if got.SessionName != "work" || got.Label != "work:agents" || got.Kind != "tmux" || got.RootPID <= 0 {
				t.Fatalf("probe = %+v", got)
			}
			geometry, err := (tmuxContainer{}).Describe()
			if err != nil || len(geometry) != 1 || geometry[0].WindowName != "agents" {
				t.Fatalf("Describe under LC_ALL=%q = %+v, %v", loc, geometry, err)
			}
			if p, _ := filepath.EvalSymlinks(geometry[0].CWD); p != want {
				t.Fatalf("Describe cwd = %q, want %s", geometry[0].CWD, want)
			}
		})
	}
}
