package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/repowire/repowire/daemon-go/internal/hostid"
	"github.com/repowire/repowire/daemon-go/state"
)

// copiedStateReason is the relay link's last error on a copied state
// directory: what happened and both ways out.
const copiedStateReason = "this state directory was copied from another machine, so the relay is not dialed (it would share that machine's install and take its home): run `repowire setup --new-machine` if this is a second machine, or `repowire setup --replace-machine` if it replaces the one it was copied from"

// copiedState is copiedStateReason for the daemon of dbPath: one on another
// database than setup's default names it, so the fix reaches this daemon.
func copiedState(dbPath string) string {
	if filepath.Clean(dbPath) == filepath.Clean(state.DefaultPath()) {
		return copiedStateReason
	}
	return copiedStateReason + fmt.Sprintf(" (add --db %s)", dbPath)
}

type hostStore interface {
	HostFingerprint(ctx context.Context) (string, error)
	SetHostFingerprint(ctx context.Context, sealed string) error
	AdoptHost(ctx context.Context, sealed string, newInstall bool) error
	InstallID(ctx context.Context) (string, error)
	StoreEpoch(ctx context.Context) (string, error)
}

// hostGuard tells whether the state database at dbPath was copied from
// another machine (#1407), returning why the relay must not be dialed, or
// "". Only the relay link: names, records and the local mesh are untouched.
//
// The machine that owns the database is never refused: an install from
// before the guard records this machine on its first start, and a setup
// request left on the owner (run twice, or applied by a start that stopped
// before removing it) is discarded. A machine whose id cannot be read is not
// guarded.
func hostGuard(ctx context.Context, store hostStore, dbPath string) string {
	id, err := hostid.Raw()
	if err != nil {
		return ""
	}
	// Every guarded database has an install id, relay or not, so a copy of
	// a local-only one can be settled too: setup binds its request to it.
	if _, err := store.StoreEpoch(ctx); err != nil {
		log.Printf("host: create the install id: %v", err)
	}
	owner, err := store.HostFingerprint(ctx)
	if err != nil {
		log.Printf("host: the recorded machine could not be read; not guarding this start: %v", err)
		return ""
	}
	if owner == "" || hostid.Matches(owner, id) {
		if owner == "" {
			recordHost(ctx, store, id)
		}
		discardRequest(dbPath, "this machine already owns this state directory")
		return ""
	}
	req, err := hostid.ReadAdopt(dbPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("host: %s: %v", hostid.AdoptPath(dbPath), err)
		}
		log.Print("host: " + copiedState(dbPath))
		return copiedState(dbPath)
	}
	if !hostid.Matches(req.Machine, id) {
		// Copied here with the state directory: another machine's choice.
		discardRequest(dbPath, "it was made on another machine")
		log.Print("host: " + copiedState(dbPath))
		return copiedState(dbPath)
	}
	install, err := store.InstallID(ctx)
	if err != nil {
		log.Printf("host: the install id could not be read, so the setup request waits for the next start: %v", err)
		return copiedState(dbPath)
	}
	if req.Install == "" || req.Install != install {
		// The database at this path is not the one setup was run for (one
		// restored over it since), or the request predates this binding.
		discardRequest(dbPath, "it was made for another database at this path; run setup again")
		log.Print("host: " + copiedState(dbPath))
		return copiedState(dbPath)
	}
	mode := req.Mode
	newInstall := false
	switch mode {
	case hostid.NewMachine:
		newInstall = true
	case hostid.ReplaceMachine:
	default:
		discardRequest(dbPath, fmt.Sprintf("it asks for %q, which is neither %s nor %s", mode, hostid.NewMachine, hostid.ReplaceMachine))
		log.Print("host: " + copiedState(dbPath))
		return copiedState(dbPath)
	}
	sealed, err := hostid.Seal(id)
	if err == nil {
		err = store.AdoptHost(ctx, sealed, newInstall)
	}
	if err != nil {
		log.Printf("host: apply setup --%s, which the next start retries: %v", mode, err)
		return copiedState(dbPath)
	}
	log.Printf("host: setup --%s applied: this machine now owns this state directory", mode)
	discardRequest(dbPath, "")
	return ""
}

func recordHost(ctx context.Context, store hostStore, id string) {
	sealed, err := hostid.Seal(id)
	if err == nil {
		err = store.SetHostFingerprint(ctx, sealed)
	}
	if err != nil {
		log.Printf("host: record this machine: %v", err)
	}
}

// discardRequest removes a setup request, logging why when it was not
// applied.
func discardRequest(dbPath, why string) {
	err := os.Remove(hostid.AdoptPath(dbPath))
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		log.Printf("host: remove %s: %v", hostid.AdoptPath(dbPath), err)
	case why != "":
		log.Printf("host: a setup request was discarded: %s", why)
	}
}
