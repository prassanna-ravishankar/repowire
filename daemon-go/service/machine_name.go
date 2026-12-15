package service

import (
	"context"
	"log"
	"slices"
)

// MachineNameStore is where a machine's name is recorded (state.Store).
type MachineNameStore interface {
	MachineNames(ctx context.Context) (recorded string, unfinished []string, err error)
	BeginMachineRename(ctx context.Context, from []string, to string) error
	FinishMachineRename(ctx context.Context, from []string, to string) error
}

// MachineRecords are the local records that name this machine (the pane
// ownership store).
type MachineRecords interface {
	RenameMachine(from []string, to string) (int, error)
}

// SettleMachineName makes self this machine's recorded name before the
// daemon serves (#1403). When the machine ran under another name (its
// hostname, before daemon.machine_name existed, or an earlier
// machine_name), the records that name it move to self: pane ownership
// first, then the session bindings with the recorded name in one
// transaction. The old names are noted before anything moves, so a start
// that stops partway is finished by the next one. The relays follow on their
// own: a rename keeps its install id, and home follows the install.
func SettleMachineName(ctx context.Context, names MachineNameStore, records MachineRecords, self, hostname string) error {
	recorded, unfinished, err := names.MachineNames(ctx)
	if err != nil {
		return err
	}
	prior := recorded
	if prior == "" {
		prior = hostname // daemons before #1403 ran as their hostname
	}
	var from []string
	for _, name := range append(unfinished, prior) {
		if name != "" && name != self && !slices.Contains(from, name) {
			from = append(from, name)
		}
	}
	if len(from) == 0 {
		if recorded == self {
			return nil
		}
		return names.FinishMachineRename(ctx, nil, self)
	}
	if err := names.BeginMachineRename(ctx, from, self); err != nil {
		return err
	}
	moved, err := records.RenameMachine(from, self)
	if err != nil {
		return err
	}
	if err := names.FinishMachineRename(ctx, from, self); err != nil {
		return err
	}
	log.Printf("machine name: this machine was %v and is now %q; %d pane ownership records and its session bindings moved with it", from, self, moved)
	return nil
}
