package state

import (
	"context"
	"crypto/rand"
	"encoding/hex"
)

// hostFingerprintKey holds the sealed id of the machine this database runs
// on (internal/hostid), so a copy on another machine is told apart (#1407).
const hostFingerprintKey = "host_fingerprint"

// HostFingerprint is the recorded sealed machine id, "" when none is yet.
func (s *Store) HostFingerprint(ctx context.Context) (string, error) {
	return s.metaValue(ctx, hostFingerprintKey)
}

// SetHostFingerprint records sealed as the machine this database runs on.
func (s *Store) SetHostFingerprint(ctx context.Context, sealed string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO daemon_meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, hostFingerprintKey, sealed)
	return err
}

// RenewStoreEpoch gives this database a new epoch: a copy made into a new
// install, which the relay then tells apart from the one it was copied
// from. Every other record stays.
func (s *Store) RenewStoreEpoch(ctx context.Context) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	epoch := hex.EncodeToString(b[:])
	_, err := s.db.ExecContext(ctx, `INSERT INTO daemon_meta(key, value) VALUES ('store_epoch', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, epoch)
	return epoch, err
}
