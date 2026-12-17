package state

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
)

// hostFingerprintKey holds the sealed id of the machine this database runs
// on (internal/hostid), so a copy on another machine is told apart (#1407).
const hostFingerprintKey = "host_fingerprint"

// HostFingerprint is the recorded sealed machine id, "" when none is yet.
func (s *Store) HostFingerprint(ctx context.Context) (string, error) {
	return s.metaValue(ctx, hostFingerprintKey)
}

// InstallID is the install id this database holds (its store epoch), ""
// when it has none yet. It only reads, so it is safe on a read-only store
// beside a running daemon, unlike StoreEpoch, which creates one.
func (s *Store) InstallID(ctx context.Context) (string, error) {
	return s.metaValue(ctx, "store_epoch")
}

// SetHostFingerprint records sealed as the machine this database runs on.
func (s *Store) SetHostFingerprint(ctx context.Context, sealed string) error {
	_, err := s.db.ExecContext(ctx, upsertMeta, hostFingerprintKey, sealed)
	return err
}

// AdoptHost records that this database now runs on the machine sealed
// names; with newInstall it also gets a new epoch, a copy made into an
// install of its own, which the relay tells apart from the one it was copied
// from. One transaction: the new epoch is never committed without the
// machine that makes a second adoption a no-op.
func (s *Store) AdoptHost(ctx context.Context, sealed string, newInstall bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("adopt host: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if newInstall {
		var b [16]byte
		if _, err := rand.Read(b[:]); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, upsertMeta, "store_epoch", hex.EncodeToString(b[:])); err != nil {
			return fmt.Errorf("adopt host: new install id: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, upsertMeta, hostFingerprintKey, sealed); err != nil {
		return fmt.Errorf("adopt host: %w", err)
	}
	return tx.Commit()
}

const upsertMeta = `INSERT INTO daemon_meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`
