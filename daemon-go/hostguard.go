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
	AdoptHost(ctx context.Context, request, sealed string, newInstall bool) (bool, error)
	HostAdopted(ctx context.Context) (string, error)
}

// hostGuard tells whether the state database at dbPath was copied from
// another machine (#1407), returning why the relay must not be dialed, or
// "". self is the name this daemon runs as, recorded the name the database
// last ran as. A machine whose id cannot be read is not guarded; a database
// with no recorded machine records this one and never refuses, so an
// upgrade keeps its relay link.
func hostGuard(ctx context.Context, store hostStore, dbPath, self, recorded string) string {
	id, err := hostid.Raw()
	if err != nil {
		return ""
	}
	if mode, request, err := hostid.ReadAdopt(dbPath); err == nil {
		if reason, settled := adoptHost(ctx, store, mode, request, id, self, recorded); settled {
			if err := os.Remove(hostid.AdoptPath(dbPath)); err != nil {
				log.Printf("host: remove the applied request: %v", err)
			}
			return ""
		} else if reason != "" {
			return reason
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		log.Printf("host: %s: %v", hostid.AdoptPath(dbPath), err)
	}
	sealed, err := store.HostFingerprint(ctx)
	if err != nil {
		log.Printf("host: the recorded machine could not be read; not guarding this start: %v", err)
		return ""
	}
	if sealed == "" {
		recordHost(ctx, store, id)
		return ""
	}
	if hostid.Matches(sealed, id) {
		return ""
	}
	log.Print("host: " + copiedStateReason)
	return copiedStateReason
}

// adoptHost applies a setup request: new-machine makes this copy an install
// of its own, replace-machine keeps the install for this machine; either way
// this machine is recorded. settled reports the request done (now, or by an
// earlier start). A new machine still under the name of the one it was
// copied from is not adopted: the relay would take it for that machine
// coming back and hand it home. reason then says what to do, and the request
// waits for the next start.
func adoptHost(ctx context.Context, store hostStore, mode, request, id, self, recorded string) (reason string, settled bool) {
	// Applied by an earlier start that stopped before removing it: by now
	// the machine may already run under its new name, so this is settled
	// before any name is compared.
	if done, err := store.HostAdopted(ctx); err == nil && request != "" && done == request {
		return "", true
	}
	switch mode {
	case hostid.NewMachine:
		if recorded != "" && self == recorded {
			reason = fmt.Sprintf("this copy runs as %q, the name of the machine it was copied from, so it is not made a new machine yet (the relay would take it for that machine): give it its own name (daemon.machine_name in config.yaml, or its hostname) and restart the daemon", self)
			log.Print("host: " + reason)
			return reason, false
		}
	case hostid.ReplaceMachine:
	default:
		log.Printf("host: the setup request asks for %q, which is neither %s nor %s; ignored", mode, hostid.NewMachine, hostid.ReplaceMachine)
		return "", false
	}
	sealed, err := hostid.Seal(id)
	if err != nil {
		log.Printf("host: record this machine: %v", err)
		return "", false
	}
	applied, err := store.AdoptHost(ctx, request, sealed, mode == hostid.NewMachine)
	if err != nil {
		log.Printf("host: apply setup --%s: %v", mode, err)
		return "", false
	}
	if applied {
		log.Printf("host: setup --%s applied: this machine is recorded%s", mode, map[bool]string{true: ", as an install of its own", false: ", taking over the install"}[mode == hostid.NewMachine])
	}
	return "", true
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
