package tmuxcmd

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestArgsPutUFirst(t *testing.T) {
	got := Args("-S", "/s", "display-message", "-p", "#{pane_id}")
	if strings.Join(got, " ") != "-u -S /s display-message -p #{pane_id}" {
		t.Fatalf("Args = %q", got)
	}
	if c := Command("list-panes"); strings.Join(c.Args, " ") != "tmux -u list-panes" {
		t.Fatalf("Command = %q", c.Args)
	}
}

// rawTmux is a process started on "tmux" by name, not through Args.
var rawTmux = regexp.MustCompile(`Command(Context)?\([^)]*"tmux"`)

// Every tmux call in the module goes through this package (#1402): a call
// built with its own arguments would print "_" for tabs and UTF-8 under a
// non-UTF-8 locale again. Test files are exempt (their tmux is the sandbox's).
func TestNoTmuxCallBypassesArgs(t *testing.T) {
	root := ".."
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == "node_modules" || name == "tmuxtest" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(src), "\n") {
			if rawTmux.MatchString(line) && !strings.Contains(line, "Args(") {
				t.Errorf("%s:%d runs tmux without tmuxcmd: %s", path, i+1, strings.TrimSpace(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
