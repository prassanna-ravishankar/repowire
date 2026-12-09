package logfile

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The rotator takes over the process's own stdout and stderr, so each case
// runs in a child process whose stderr is a log file, as under launchd.
func TestMain(m *testing.M) {
	if mode := os.Getenv("LOGFILE_HELPER"); mode != "" {
		os.Exit(helper(mode, os.Getenv("LOGFILE_PATH")))
	}
	os.Exit(m.Run())
}

func helper(mode, path string) int {
	if !Rotate(path, 1000, 2) {
		fmt.Println("not taken")
	}
	if mode == "replaced" {
		// Something else moved the log away and started a new one.
		_ = os.Rename(path, path+".moved")
		_ = os.WriteFile(path, []byte("someone else's\n"), 0o600)
	}
	for i := 0; i < 100; i++ {
		log.Printf("line %03d %s", i, strings.Repeat("x", 60))
	}
	fmt.Fprintln(os.Stderr, "direct to stderr")
	fmt.Fprintln(os.Stdout, "direct to stdout")
	return 0
}

// run starts the helper with stderr and stdout appended to logPath, as
// launchd's StandardOutPath does.
func run(t *testing.T, mode, logPath, named string) string {
	t.Helper()
	out, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "LOGFILE_HELPER="+mode, "LOGFILE_PATH="+named)
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(logPath)
	return string(data)
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// A log that would grow past its limit is moved aside first; the newest
// lines and anything written straight to stdout or stderr after a rotation
// land in the fresh file; only keep old files stay, none past the limit.
func TestTheLogStaysUnderItsLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.log")
	if err := os.WriteFile(path, []byte(strings.Repeat("old\n", 400)), 0o600); err != nil {
		t.Fatal(err)
	}
	current := run(t, "rotate", path, path)
	for _, want := range []string{"line 099", "direct to stderr", "direct to stdout"} {
		if !strings.Contains(current, want) {
			t.Fatalf("the current log lacks %q:\n%s", want, current)
		}
	}
	for _, file := range []string{path, path + ".1", path + ".2"} {
		info, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > 1000 || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s is %d bytes, mode %v; want at most 1000, 0600", filepath.Base(file), info.Size(), info.Mode().Perm())
		}
	}
	if _, err := os.Stat(path + ".3"); !os.IsNotExist(err) {
		t.Fatal("more than 2 old logs kept")
	}
	if older := read(t, path+".1"); !strings.Contains(older, "line 0") || strings.Contains(older, "line 099") {
		t.Fatalf("log.1 should hold the lines just before the current file:\n%s", older)
	}
}

// Rotate leaves a process alone whose stderr is not the named file: the
// journal, a terminal, or a log of the user's choosing.
func TestOnlyTheNamedFileIsRotated(t *testing.T) {
	dir := t.TempDir()
	other, named := filepath.Join(dir, "mine.log"), filepath.Join(dir, "daemon.log")
	if err := os.WriteFile(named, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got := run(t, "rotate", other, named)
	if !strings.HasPrefix(got, "not taken") || !strings.Contains(got, "line 099") {
		t.Fatalf("stderr elsewhere must be left alone:\n%.200s", got)
	}
	if _, err := os.Stat(other + ".1"); !os.IsNotExist(err) {
		t.Fatal("a file Rotate was not given was rotated")
	}
}

// When something else has replaced the log, its file is not moved aside.
func TestAReplacedLogIsNotMovedAside(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.log")
	run(t, "replaced", path, path)
	if got := read(t, path); got != "someone else's\n" {
		t.Fatalf("the replacement log was touched:\n%.200s", got)
	}
	if _, err := os.Stat(path + ".1"); !os.IsNotExist(err) {
		t.Fatal("the replacement was moved aside")
	}
	if moved := read(t, path+".moved"); strings.Count(moved, "stopped rotating") != 1 || !strings.Contains(moved, "line 099") {
		t.Fatalf("the process's own log should say once that it stopped rotating, and keep logging:\n%.300s", moved)
	}
}
