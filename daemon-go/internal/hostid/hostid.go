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

// The two ways `repowire setup` settles a copied state directory.
const (
	NewMachine     = "new-machine"     // this copy becomes its own install
	ReplaceMachine = "replace-machine" // this machine takes over the install
)

// AdoptPath is the request `repowire setup --new-machine` or
// `--replace-machine` leaves beside the database at dbPath, for that
// database's daemon only: it applies it at its next start (it is the
// database's only writer) and removes it.
func AdoptPath(dbPath string) string { return dbPath + ".host-adopt" }

// WriteAdopt leaves mode for the daemon of dbPath, sealed to this machine:
// a request copied to another machine with the state directory is not that
// machine's to apply.
func WriteAdopt(dbPath, mode string) error {
	id, err := Raw()
	if err != nil {
		return err
	}
	sealed, err := Seal(id)
	if err != nil {
		return err
	}
	return os.WriteFile(AdoptPath(dbPath), []byte(mode+" "+sealed+"\n"), 0o600)
}

// ReadAdopt is the request left for dbPath: its mode, and the seal of the
// machine that asked.
func ReadAdopt(dbPath string) (mode, sealed string, err error) {
	b, err := os.ReadFile(AdoptPath(dbPath))
	if err != nil {
		return "", "", err
	}
	mode, sealed, _ = strings.Cut(strings.TrimSpace(string(b)), " ")
	return mode, sealed, nil
}

// ErrUnavailable is a machine whose id cannot be read: the guard stands down.
var ErrUnavailable = errors.New("hostid: this machine's id cannot be read")

// Raw is this machine's id, replaceable in tests.
var Raw = raw

var (
	platformUUID = regexp.MustCompile(`"IOPlatformUUID"\s*=\s*"([^"]+)"`)
	// machine-id is 32 lowercase hex digits; "uninitialized" (first boot)
	// and anything else is not one.
	machineID = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

func raw() (string, error) {
	switch runtime.GOOS {
	case "darwin":
		out, err := exec.Command("/usr/sbin/ioreg", "-rd1", "-c", "IOPlatformExpertDevice").Output()
		if err != nil {
			return "", ErrUnavailable
		}
		if m := platformUUID.FindSubmatch(out); m != nil {
			return string(m[1]), nil
		}
	case "linux":
		for _, path := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
			if b, err := os.ReadFile(path); err == nil {
				if id := strings.TrimSpace(string(b)); machineID.MatchString(id) {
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
