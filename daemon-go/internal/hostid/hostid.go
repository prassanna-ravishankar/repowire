// Package hostid tells this machine apart from another holding a copy of
// its state directory (#1407). It reads the machine's own id (macOS's
// IOPlatformUUID, Linux's machine-id), which survives a hostname change, and
// only ever keeps a salted hash of it: the raw id is never logged, stored or
// sent.
package hostid

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
)

// AdoptFile, beside the state database, is what `repowire setup
// --new-machine` or `--replace-machine` leaves for the daemon's next start,
// which applies it (the daemon is the database's only writer) and removes it.
// It holds one of the two modes.
const (
	AdoptFile      = "host-adopt"
	NewMachine     = "new-machine"     // this copy becomes its own install
	ReplaceMachine = "replace-machine" // this machine takes over the install
)

// ErrUnavailable is a machine whose id cannot be read: the guard stands down.
var ErrUnavailable = errors.New("hostid: this machine's id cannot be read")

// Raw is this machine's id, replaceable in tests.
var Raw = raw

var platformUUID = regexp.MustCompile(`"IOPlatformUUID"\s*=\s*"([^"]+)"`)

func raw() (string, error) {
	switch runtime.GOOS {
	case "darwin":
		out, err := exec.Command("ioreg", "-rd1", "-c", "IOPlatformExpertDevice").Output()
		if err != nil {
			return "", ErrUnavailable
		}
		if m := platformUUID.FindSubmatch(out); m != nil {
			return string(m[1]), nil
		}
	case "linux":
		for _, path := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
			if b, err := os.ReadFile(path); err == nil {
				if id := strings.TrimSpace(string(b)); id != "" {
					return id, nil
				}
			}
		}
	}
	return "", ErrUnavailable
}

const version = "v1"

// Seal is the stored form of id: a fresh salt and the hash of salt and id.
func Seal(id string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	return version + ":" + hex.EncodeToString(salt) + ":" + digest(salt, id), nil
}

// Matches reports whether sealed was made from id. A form it cannot read is
// no match.
func Matches(sealed, id string) bool {
	parts := strings.Split(sealed, ":")
	if len(parts) != 3 || parts[0] != version {
		return false
	}
	salt, err := hex.DecodeString(parts[1])
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(parts[2]), []byte(digest(salt, id))) == 1
}

func digest(salt []byte, id string) string {
	sum := sha256.Sum256(append(append([]byte{}, salt...), id...))
	return hex.EncodeToString(sum[:])
}
