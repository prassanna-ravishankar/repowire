package fsutil

import (
	"os"
	"syscall"
)

// Locked runs fn holding an exclusive lock on path's lock file (path +
// ".lock"), so read-modify-write cycles on path by cooperating processes do
// not overwrite each other. A lock that cannot be taken does not stop fn: the
// callers' files are best effort, and fn runs as it did before it was locked.
func Locked(path string, fn func()) {
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		fn()
		return
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX) == nil {
		defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}
	fn()
}
