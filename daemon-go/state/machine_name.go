package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// daemon_meta keys for this machine's name (#1403): the name the daemon last
// finished running as, and the names a rename in progress is moving away
// from.
const (
	machineNameKey     = "machine_name"
	machineRenamingKey = "machine_name_renaming"
)

// MachineNames is what the store knows of this machine's names: the one it
// last finished a start as ("" before the first), and the names of a rename
// that did not finish (a crash between its steps).
func (s *Store) MachineNames(ctx context.Context) (recorded string, unfinished []string, err error) {
	recorded, err = s.metaValue(ctx, machineNameKey)
	if err != nil {
		return "", nil, err
	}
	raw, err := s.metaValue(ctx, machineRenamingKey)
	if err != nil || raw == "" {
		return recorded, nil, err
	}
	if err := json.Unmarshal([]byte(raw), &unfinished); err != nil {
		return "", nil, fmt.Errorf("machine names: %s: %w", machineRenamingKey, err)
	}
	return recorded, unfinished, nil
}

// BeginMachineRename records, before any record is rewritten, every name a
// rename from from to to may leave records under: the old names and to
// itself (some records may already have moved), added to those of any rename
// that did not finish. A crash before FinishMachineRename leaves them for the
// next start, whatever name it runs as.
func (s *Store) BeginMachineRename(ctx context.Context, from []string, to string) error {
	_, unfinished, err := s.MachineNames(ctx)
	if err != nil {
		return err
	}
	for _, name := range append(slices.Clone(from), to) {
		if !slices.Contains(unfinished, name) {
			unfinished = append(unfinished, name)
		}
	}
	raw, _ := json.Marshal(unfinished)
	_, err = s.db.ExecContext(ctx, `INSERT INTO daemon_meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		machineRenamingKey, string(raw))
	if err != nil {
		return fmt.Errorf("begin machine rename: %w", err)
	}
	return nil
}

// FinishMachineRename moves this machine's session bindings from the names
// in from to to (ACP adoption matches a binding's machine), records to as the
// machine's name and clears the unfinished rename, in one transaction.
// With from empty it only records to.
func (s *Store) FinishMachineRename(ctx context.Context, from []string, to string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("finish machine rename: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, old := range from {
		if _, err := tx.ExecContext(ctx, `UPDATE session_bindings SET metadata = json_set(metadata, '$.machine', ?)
			WHERE json_valid(metadata) AND json_extract(metadata, '$.machine') = ?`, to, old); err != nil {
			return fmt.Errorf("finish machine rename: session bindings: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO daemon_meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		machineNameKey, to); err != nil {
		return fmt.Errorf("finish machine rename: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM daemon_meta WHERE key = ?`, machineRenamingKey); err != nil {
		return fmt.Errorf("finish machine rename: %w", err)
	}
	return tx.Commit()
}

func (s *Store) metaValue(ctx context.Context, key string) (string, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM daemon_meta WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("daemon_meta %s: %w", key, err)
	}
	return value, nil
}
