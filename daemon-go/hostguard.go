package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"

	"github.com/repowire/repowire/daemon-go/internal/hostid"
)

// copiedStateReason is the relay link's last error on a copied state
// directory: what happened and both ways out.
const copiedStateReason = "this state directory was copied from another machine, so the relay is not dialed (it would share that machine's install and take its home): run `repowire setup --new-machine` if this is a second machine, or `repowire setup --replace-machine` if it replaces the one it was copied from"

type hostStore interface {
	HostFingerprint(ctx context.Context) (string, error)
	SetHostFingerprint(ctx context.Context, sealed string) error
	AdoptHost(ctx context.Context, sealed string, newInstall bool) error
}

// hostGuard tells whether the state database at dbPath was copied from
// another machine (#1407), returning why the relay must not be dialed, or
// "". self is the name this daemon runs as; recorded is the name the
// database last ran as, which a refused copy never renames (main), so it is
// the name of the machine it was copied from.
//
// The machine that owns the database is never refused: an install from
// before the guard records this machine on its first start, and a setup
// request left on the owner (run twice, or applied by a start that stopped
// before removing it) is discarded. A machine whose id cannot be read is not
// guarded.
func hostGuard(ctx context.Context, store hostStore, dbPath, self, recorded string) string {
	id, err := hostid.Raw()
	if err != nil {
		return ""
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
	mode, asker, err := hostid.ReadAdopt(dbPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("host: %s: %v", hostid.AdoptPath(dbPath), err)
		}
		log.Print("host: " + copiedStateReason)
		return copiedStateReason
	}
	if !hostid.Matches(asker, id) {
		// Copied here with the state directory: another machine's choice.
		discardRequest(dbPath, "it was made on another machine")
		log.Print("host: " + copiedStateReason)
		return copiedStateReason
	}
	newInstall := false
	switch mode {
	case hostid.NewMachine:
		// Under the name of the machine it was copied from, the relay would
		// take this one for that machine coming back and hand it home.
		if recorded != "" && self == recorded {
			reason := fmt.Sprintf("this copy runs as %q, the name of the machine it was copied from, so it is not made a new machine yet (the relay would take it for that machine): give it its own name (daemon.machine_name in config.yaml, or its hostname) and restart the daemon", self)
			log.Print("host: " + reason)
			return reason
		}
		newInstall = true
	case hostid.ReplaceMachine:
	default:
		discardRequest(dbPath, fmt.Sprintf("it asks for %q, which is neither %s nor %s", mode, hostid.NewMachine, hostid.ReplaceMachine))
		log.Print("host: " + copiedStateReason)
		return copiedStateReason
	}
	sealed, err := hostid.Seal(id)
	if err == nil {
		err = store.AdoptHost(ctx, sealed, newInstall)
	}
	if err != nil {
		log.Printf("host: apply setup --%s, which the next start retries: %v", mode, err)
		return copiedStateReason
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
