package state

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
)

// hostFingerprintKey holds the sealed id of the machine this database runs
// on (internal/hostid), so a copy on another machine is told apart (#1407).
// hostAdoptedKey is the last setup request applied to it.
const (
	hostFingerprintKey = "host_fingerprint"
	hostAdoptedKey     = "host_adopted"
)

// HostFingerprint is the recorded sealed machine id, "" when none is yet.
func (s *Store) HostFingerprint(ctx context.Context) (string, error) {
	return s.metaValue(ctx, hostFingerprintKey)
}

// HostAdopted is the last setup request applied (AdoptHost), "" when none.
func (s *Store) HostAdopted(ctx context.Context) (string, error) {
	return s.metaValue(ctx, hostAdoptedKey)
}

// SetHostFingerprint records sealed as the machine this database runs on.
func (s *Store) SetHostFingerprint(ctx context.Context, sealed string) error {
	_, err := s.db.ExecContext(ctx, upsertMeta, hostFingerprintKey, sealed)
	return err
}

// AdoptHost applies setup request: this database now runs on the machine
// sealed names, and with newInstall it gets a new epoch, a copy made into an
// install of its own that the relay tells apart from the one it was copied
// from. One transaction, with the request recorded, so a request applied
// once (its file not yet removed) is not applied again: applied reports
// whether this call changed anything.
func (s *Store) AdoptHost(ctx context.Context, request, sealed string, newInstall bool) (applied bool, err error) {
	if request == "" {
		return false, errors.New("adopt host: no request id")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("adopt host: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var done string
	if err := tx.QueryRowContext(ctx, `SELECT value FROM daemon_meta WHERE key = ?`, hostAdoptedKey).Scan(&done); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("adopt host: %w", err)
	}
	if done == request {
		return false, nil
	}
	if newInstall {
		var b [16]byte
		if _, err := rand.Read(b[:]); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, upsertMeta, "store_epoch", hex.EncodeToString(b[:])); err != nil {
			return false, fmt.Errorf("adopt host: new install id: %w", err)
		}
	}
	for _, kv := range [][2]string{{hostFingerprintKey, sealed}, {hostAdoptedKey, request}} {
		if _, err := tx.ExecContext(ctx, upsertMeta, kv[0], kv[1]); err != nil {
			return false, fmt.Errorf("adopt host: %w", err)
		}
	}
	return true, tx.Commit()
}

const upsertMeta = `INSERT INTO daemon_meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`
