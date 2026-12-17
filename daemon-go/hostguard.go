package main

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/repowire/repowire/daemon-go/internal/hostid"
)

// copiedStateReason is the relay link's last error on a copied state
// directory: what happened and both ways out.
const copiedStateReason = "this state directory was copied from another machine, so the relay is not dialed (it would share that machine's install and take its home): run `repowire setup --new-machine` if this is a second machine, or `repowire setup --replace-machine` if it replaces the one it was copied from"

type hostStore interface {
	HostFingerprint(ctx context.Context) (string, error)
	SetHostFingerprint(ctx context.Context, sealed string) error
	RenewStoreEpoch(ctx context.Context) (string, error)
}

// hostGuard tells whether this state directory was copied from another
// machine (#1407), returning why the relay must not be dialed, or "". A
// machine whose id cannot be read is not guarded; a database with no
// recorded machine records this one and never refuses, so an upgrade keeps
// its relay link.
func hostGuard(ctx context.Context, store hostStore, stateDir string) string {
	id, err := hostid.Raw()
	if err != nil {
		return ""
	}
	marker := filepath.Join(stateDir, hostid.AdoptFile)
	if raw, err := os.ReadFile(marker); err == nil {
		if adoptHost(ctx, store, strings.TrimSpace(string(raw)), id) {
			_ = os.Remove(marker)
			return ""
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		log.Printf("host: %s: %v", marker, err)
	}
	recorded, err := store.HostFingerprint(ctx)
	if err != nil {
		log.Printf("host: the recorded machine could not be read; not guarding this start: %v", err)
		return ""
	}
	if recorded == "" {
		recordHost(ctx, store, id)
		return ""
	}
	if hostid.Matches(recorded, id) {
		return ""
	}
	log.Print("host: " + copiedStateReason)
	return copiedStateReason
}

// adoptHost applies a setup marker: new-machine makes this copy a new
// install, replace-machine keeps the install for this machine. Either way
// this machine is recorded. It reports whether the marker was applied.
func adoptHost(ctx context.Context, store hostStore, mode, id string) bool {
	switch mode {
	case hostid.NewMachine:
		if _, err := store.RenewStoreEpoch(ctx); err != nil {
			log.Printf("host: new install id: %v", err)
			return false
		}
		log.Print("host: this state directory is now its own install (setup --new-machine)")
	case hostid.ReplaceMachine:
		log.Print("host: this machine takes over the install it was copied from (setup --replace-machine)")
	default:
		log.Printf("host: %s says %q, which is neither %s nor %s; ignored", hostid.AdoptFile, mode, hostid.NewMachine, hostid.ReplaceMachine)
		return false
	}
	return recordHost(ctx, store, id)
}

func recordHost(ctx context.Context, store hostStore, id string) bool {
	sealed, err := hostid.Seal(id)
	if err == nil {
		err = store.SetHostFingerprint(ctx, sealed)
	}
	if err != nil {
		log.Printf("host: record this machine: %v", err)
		return false
	}
	return true
}
