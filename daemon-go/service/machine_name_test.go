package service

import (
	"context"
	"errors"
	"github.com/repowire/repowire/daemon-go/proto"
	"path/filepath"
	"testing"

	"github.com/repowire/repowire/daemon-go/state"
)

// renameRig is a real store and a real ownership file, each holding one
// record per machine name in names, and the store's binding for machine m
// under session "s-"+m.
type renameRig struct {
	store *state.Store
	own   *fileOwnership
}

func newRenameRig(t *testing.T, names ...string) renameRig {
	t.Helper()
	t.Setenv("REPOWIRE_CONFIG_DIR", t.TempDir())
	store, err := state.NewStore(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	own := NewFileOwnership("unused", func(place proto.Pane) (*PlaceEvidence, error) { return nil, nil })
	records := map[string]OwnershipRecord{}
	for i, name := range names {
		id := "%" + string(rune('1'+i))
		records[id] = OwnershipRecord{PaneID: id, Machine: name, Path: "/w/" + name}
		peer, path := "p-"+name, "/w/"+name
		if _, err := store.UpsertObservation(context.Background(), state.Observation{PeerID: &peer, Backend: "claude-code", ProjectPath: &path,
			Status: state.BindingActive, Metadata: map[string]any{"machine": name, "command": "c"}}); err != nil {
			t.Fatal(err)
		}
	}
	own.mu.Lock()
	if err := own.writeLocked(records); err != nil {
		t.Fatal(err)
	}
	own.mu.Unlock()
	return renameRig{store: store, own: own}
}

// machines is each record's machine, by its path: ownership and bindings.
func (r renameRig) machines(t *testing.T) (ownership, bindings map[string]string) {
	t.Helper()
	ownership, bindings = map[string]string{}, map[string]string{}
	r.own.mu.Lock()
	for _, rec := range r.own.loadLocked() {
		ownership[rec.Path] = rec.Machine
	}
	r.own.mu.Unlock()
	for _, peer := range []string{"p-host", "p-blue", "p-green", "p-other"} {
		list, err := r.store.ListBindingsByPeer(context.Background(), peer)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range list {
			machine, _ := b.Metadata["machine"].(string)
			bindings[b.ProjectPath] = machine
		}
	}
	return ownership, bindings
}

func (r renameRig) recorded(t *testing.T) (string, []string) {
	t.Helper()
	name, unfinished, err := r.store.MachineNames(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return name, unfinished
}

// A daemon upgraded to #1403 records the name it runs as; with no
// machine_name that is its hostname, and nothing moves.
func TestAFirstStartRecordsTheHostname(t *testing.T) {
	r := newRenameRig(t, "host", "other")
	if err := SettleMachineName(context.Background(), r.store, r.own, "host", "host"); err != nil {
		t.Fatal(err)
	}
	if name, unfinished := r.recorded(t); name != "host" || unfinished != nil {
		t.Fatalf("recorded %q, unfinished %v", name, unfinished)
	}
	own, bindings := r.machines(t)
	if own["/w/host"] != "host" || bindings["/w/host"] != "host" || own["/w/other"] != "other" {
		t.Fatalf("records moved: ownership %v, bindings %v", own, bindings)
	}
}

// Setting machine_name on a live machine moves its records from the
// hostname (the first start) or the earlier name (later), and only its own:
// another machine's records stay. Kill and restart proof and ACP adoption
// keep working under the new name.
func TestARenameMovesOnlyThisMachinesRecords(t *testing.T) {
	r := newRenameRig(t, "host", "other")
	if err := SettleMachineName(context.Background(), r.store, r.own, "blue", "host"); err != nil {
		t.Fatal(err)
	}
	own, bindings := r.machines(t)
	if own["/w/host"] != "blue" || bindings["/w/host"] != "blue" || own["/w/other"] != "other" || bindings["/w/other"] != "other" {
		t.Fatalf("after host -> blue: ownership %v, bindings %v", own, bindings)
	}
	if err := SettleMachineName(context.Background(), r.store, r.own, "green", "host"); err != nil {
		t.Fatal(err)
	}
	own, bindings = r.machines(t)
	if own["/w/host"] != "green" || bindings["/w/host"] != "green" {
		t.Fatalf("after blue -> green: ownership %v, bindings %v", own, bindings)
	}
	if name, unfinished := r.recorded(t); name != "green" || unfinished != nil {
		t.Fatalf("recorded %q, unfinished %v", name, unfinished)
	}
}

// failingNames fails FinishMachineRename once: a crash after the ownership
// rewrite, before the bindings and the recorded name.
type failingNames struct {
	*state.Store
	failFinish bool
}

func (f *failingNames) FinishMachineRename(ctx context.Context, from []string, to string) error {
	if f.failFinish {
		f.failFinish = false
		return errors.New("crash")
	}
	return f.Store.FinishMachineRename(ctx, from, to)
}

type failingRecords struct{}

func (failingRecords) RenameMachine([]string, string) (int, error) { return 0, errors.New("crash") }

// A start that stops partway is finished by the next (D's review): the old
// names are noted before anything moves, and the name is recorded only with
// the bindings, after the ownership file. Both orders: stopped after the
// ownership rewrite, and before it. A second rename on top of an unfinished
// one moves the records of both.
func TestAnUnfinishedRenameIsFinishedByTheNextStart(t *testing.T) {
	ctx := context.Background()

	r := newRenameRig(t, "host")
	if err := SettleMachineName(ctx, &failingNames{Store: r.store, failFinish: true}, r.own, "blue", "host"); err == nil {
		t.Fatal("the crash was not reported")
	}
	own, bindings := r.machines(t)
	if name, unfinished := r.recorded(t); own["/w/host"] != "blue" || bindings["/w/host"] != "host" || name != "" || len(unfinished) != 2 {
		t.Fatalf("after a crash before finishing: ownership %v, bindings %v, recorded %q %v", own, bindings, name, unfinished)
	}
	if err := SettleMachineName(ctx, r.store, r.own, "blue", "host"); err != nil {
		t.Fatal(err)
	}
	own, bindings = r.machines(t)
	if name, unfinished := r.recorded(t); own["/w/host"] != "blue" || bindings["/w/host"] != "blue" || name != "blue" || unfinished != nil {
		t.Fatalf("the next start did not finish: ownership %v, bindings %v, recorded %q %v", own, bindings, name, unfinished)
	}

	r = newRenameRig(t, "host")
	if err := SettleMachineName(ctx, r.store, failingRecords{}, "blue", "host"); err == nil {
		t.Fatal("the crash was not reported")
	}
	if name, _ := r.recorded(t); name != "" {
		t.Fatalf("the name was recorded before its records moved: %q", name)
	}
	if err := SettleMachineName(ctx, r.store, r.own, "blue", "host"); err != nil {
		t.Fatal(err)
	}
	if own, bindings := r.machines(t); own["/w/host"] != "blue" || bindings["/w/host"] != "blue" {
		t.Fatalf("the next start did not finish: ownership %v, bindings %v", own, bindings)
	}

	r = newRenameRig(t, "host")
	if err := SettleMachineName(ctx, &failingNames{Store: r.store, failFinish: true}, r.own, "blue", "host"); err == nil {
		t.Fatal("the crash was not reported")
	}
	if err := SettleMachineName(ctx, r.store, r.own, "green", "host"); err != nil {
		t.Fatal(err)
	}
	if own, bindings := r.machines(t); own["/w/host"] != "green" || bindings["/w/host"] != "green" {
		t.Fatalf("a rename on an unfinished one left records behind: ownership %v, bindings %v", own, bindings)
	}
}
