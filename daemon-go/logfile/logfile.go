// Package logfile keeps a service's log file to a bounded size (#1152).
//
// launchd opens a service's StandardOutPath and hands it to the process as
// stdout and stderr; nothing on macOS trims it. Rotate takes over the standard
// logger when stderr is that file: a line that would take the file past its
// limit first moves it aside (name.1 … name.N, the oldest dropped) and opens
// a fresh one on stdout and stderr, so panics and anything else written to
// the descriptors land there too. Nothing runs on a timer: rotation happens
// on the write that needs it. Under systemd, stderr is the journal, and in a
// terminal it is the terminal; Rotate leaves both alone.
package logfile

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/sys/unix"
)

// Defaults for the services: at most about 40 MB of log each.
const (
	MaxBytes = 10 << 20
	Keep     = 3
)

// Rotate bounds the log at path when stderr is that file, and reports
// whether it did. Call it once, at the start of the process.
func Rotate(path string, max int64, keep int) bool {
	w := &rotator{path: path, max: max, keep: keep}
	if !w.stderrIs(path) {
		return false
	}
	log.SetOutput(w)
	return true
}

type rotator struct {
	mu   sync.Mutex
	path string
	max  int64
	keep int
	// off is set once a rotation fails: the log then grows as before, with
	// one line saying why, rather than one on every write.
	off bool
}

// stderrIs reports whether stderr is the regular file at path.
func (w *rotator) stderrIs(path string) bool {
	fd, err := os.Stderr.Stat()
	if err != nil || !fd.Mode().IsRegular() {
		return false
	}
	named, err := os.Stat(path)
	return err == nil && os.SameFile(fd, named)
}

func (w *rotator) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	// The file's own size, not a count of this writer's bytes: panics, the
	// standard library and child processes write to it too.
	if info, err := os.Stderr.Stat(); !w.off && err == nil && info.Size() > 0 && info.Size()+int64(len(p)) > w.max {
		if err := w.rotate(); err != nil {
			w.off = true
			fmt.Fprintf(os.Stderr, "logfile: stopped rotating %s: %v\n", w.path, err)
		}
	}
	return os.Stderr.Write(p)
}

// rotate moves the log aside and points stdout and stderr at a new one.
func (w *rotator) rotate() error {
	// Only the file this process writes is moved: if something else already
	// replaced it, moving the replacement aside would lose its lines.
	if !w.stderrIs(w.path) {
		return fmt.Errorf("it is no longer the file this process writes")
	}
	// Each rename replaces the file it moves onto, so the oldest drops off.
	for i := w.keep - 1; i >= 1; i-- {
		_ = os.Rename(fmt.Sprintf("%s.%d", w.path, i), fmt.Sprintf("%s.%d", w.path, i+1))
	}
	if w.keep > 0 {
		if err := os.Rename(w.path, w.path+".1"); err != nil {
			return err
		}
	} else if err := os.Remove(w.path); err != nil {
		return err
	}
	fresh, err := os.OpenFile(w.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer fresh.Close()
	for _, fd := range []int{int(os.Stdout.Fd()), int(os.Stderr.Fd())} {
		if err := unix.Dup2(int(fresh.Fd()), fd); err != nil {
			return err
		}
	}
	return nil
}

// Path is where a service's launchd job writes its log, such as
// Path("daemon.log").
func Path(file string) string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".repowire", file)
}

// Service bounds the log of the service whose launchd job writes file.
func Service(file string) bool {
	return Rotate(Path(file), MaxBytes, Keep)
}
